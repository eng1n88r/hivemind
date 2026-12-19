# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## What this is

`hivemind` is a LAN command center for distributed task execution — built for
Claude Code agents but executor-agnostic underneath. One static Go binary that
is the server (`hivemind serve` — task queue + agent registry + embedded
dashboard; knows nothing about claude), the worker daemon (`hivemind agent` —
claims tasks and executes them with a pluggable runner: `claude` = headless
`claude -p`, `shell` = plain shell command), and the CLI client
(`submit/agents/tasks/status/result/watch/cancel`). State is SQLite; live
updates are SSE. Agents advertise their runners (shell always; claude
auto-detected) and `ClaimNext` only routes tasks to agents supporting the
task's runner — machines without claude are full hive members.

LAN-only by design — plain HTTP, one shared Bearer token (`HIVEMIND_TOKEN`).
Never add features that assume internet exposure without the explicit VPN/
reverse-proxy caveat. Anyone with the token can run prompts on every
registered machine: treat token handling code as security-critical
(constant-time compares, no logging of the token).

## Commands

```bash
# Run the server locally (HIVEMIND_TOKEN required or it refuses to start)
HIVEMIND_TOKEN=test DATA_DIR=./data go run ./src serve   # → http://localhost:7833

# Run a worker against it (HIVEMIND_CLAUDE_BIN can point at a fake for testing)
HIVEMIND_URL=http://localhost:7833 HIVEMIND_TOKEN=test go run ./src agent

go build -o bin/hivemind ./src   # compile (NOT `go build ./...` — bin name collides with src/)
go vet ./...
go test ./...                    # unit + integration; integration_test.go runs the full HTTP stack
make check                       # fmt-check, vet, staticcheck, tidy-check, test
make release                     # cross-compile darwin/arm64 linux/amd64 linux/arm64 windows/amd64
```

Built with `CGO_ENABLED=0` (pure-Go `modernc.org/sqlite`) — mandatory; don't
introduce cgo dependencies.

## Architecture

All Go code lives in `src/` as `package main`. The server side is wired
through the `App` struct (`src/serve.go`); the client side (daemon + CLI)
shares `Client` (`src/apiclient.go`).

- **`src/store.go` — `Store`**: SQLite, three tables: `agents` (upserted by
  unique `name` — re-registration keeps the id), `tasks` (lifecycle
  queued→claimed→running→succeeded|failed|timeout|cancelled, guarded UPDATEs
  return `errConflict` → handlers map to 409), `task_output` (append-only
  chunks, `INSERT OR IGNORE` on `(task_id, seq)` makes retries idempotent,
  capped at `MAX_OUTPUT_MB` with a truncation marker). `db.SetMaxOpenConns(1)`
  serializes access. `ClaimNext` picks the oldest queued task the agent
  satisfies on **every** axis — name target, account guard, tag subset, runner
  support — with a status-guarded UPDATE. The account guard (`acceptsAccount`)
  is deliberately asymmetric: a machine with an `accept_accounts` policy runs
  only tasks whose account label is in that policy (unlabeled tasks are
  refused), while a machine without a policy runs anything, labeled or not.
  Treat the guard as a correctness invariant, not a convenience.
- **`src/serve.go`**: `App` bundling cfg/store/auth/hub/loginLimiter, routes
  (Go 1.22+ method patterns), the sweep loop (15s: offline detection at 45s,
  fail in-flight tasks of lost agents with "agent lost" — never auto-requeue,
  prompts have side effects; requeue claimed-but-never-started after 60s), and
  the hourly prune loop. `app.nowFn` is swappable so tests drive `sweepOnce`.
- **`src/auth.go` — `Auth`**: one shared token. Machines send `Authorization:
  Bearer`; the dashboard exchanges it for an HMAC-signed cookie at
  `/api/login` (rate-limited via `src/ratelimit.go`). The cookie-signing
  secret is per-process — restart invalidates dashboard sessions
  (intentional); Bearer auth is unaffected.
- **`src/events.go` — `Hub`**: SSE pub/sub. `Broadcast` never blocks (drops
  for slow consumers). Every store mutation in `src/handlers.go` broadcasts:
  `agent.registered/online/offline`, `task.queued/claimed/running/output/
  cancel/done`. Both dashboards and worker daemons consume `/api/events`.
- **`src/agent.go` — `worker`**: register (retry loop) → heartbeat every 15s
  (the response carries cancel requests — the reliable fallback channel; SSE
  `task.cancel` is the fast path) → claim on SSE nudge/20s poll/slot-free →
  `launch` goroutine per task. A 404 from heartbeat/claim means the server
  lost the registration → re-register.
- **`src/runner.go` — `executeTask`**: spawns `claude -p --output-format
  stream-json --verbose`, prompt over **stdin** (no ARG_MAX/quoting issues),
  workdir per task, `CLAUDE_CONFIG_DIR` for account selection,
  `context.WithTimeout` + `cmd.WaitDelay`. Output batches through
  `outputSink` (2s/64KB flush; a failed post keeps the buffer and retries
  under the same seq). `bypassPermissions` requires the agent-side
  `HIVEMIND_ALLOW_DANGEROUS=1` gate and maps to
  `--dangerously-skip-permissions`.
- **`src/stats.go` — `HostStats`**: best-effort machine health (OS version,
  RAM total/free, real-device disks) collected by shelling out per platform
  (`vm_stat`/`sysctl`, `/proc/meminfo`, `df -Pk`, powershell CIM). Agents send
  it at register + every 4th heartbeat; the server caches its own for
  `GET /api/info` (dashboard top panel). Fields are omitted when a platform
  can't provide them — never fail registration over stats.
- **`src/cli.go`**: stdlib `flag` subcommands; `-json` everywhere for
  scripting; task ids accepted as unique prefixes; `watch` subscribes to SSE
  first, then backfills `?after=`, dedupes by seq, and mirrors the task
  outcome in its exit code.

The frontend (`src/web/`) is embedded via `//go:embed web` (`src/serve.go`) —
embed paths are relative to the source file, so `web/` **must** stay inside
`src/`. No-build vanilla JS; strict CSP means no inline scripts, no inline
styles and no `style=` attributes ever (bars are `<progress>`, sprite timing
and sizes are classes). `app.js` holds state, the hash router (`#/floor`,
`#/machine/<name>`, `#/ledger`, `#/tasks[/<id>]`, `#/machines[/add]`,
`#/graveyard`), the views and the API/SSE wiring; it renders HTML strings
through a morphing `patch()`, so every value from agents, tasks and module
snapshots goes through a `norm*` function at ingest and `esc()` at output.
`desk.js` draws the isometric desk sprite, `sprites.js` the pixel icons,
`hive.css` is the whole design system (palette, fonts and sprites). Desks data comes from `/api/modules/desks` plus `module.updated`
nudges; the browser prices token usage itself (`PRICES` in `app.js`). Card
layout (`hm_card`), theme (`hm_theme`) and ledger grouping (`hm_group`) are
per-browser settings in localStorage.

The Claude Code agent skill lives at `src/skill/SKILL.md`, embedded into the
binary (`src/skillcmd.go`); `hivemind skill install` writes it to
`~/.claude/skills/hivemind/`. When CLI flags/behavior change, update the skill
too — it documents the CLI for Claude sessions on every machine.

## Conventions

- Config comes only from environment variables (`loadServerConfig`,
  `loadAgentConfig`, `cliConfig`). To add an option: extend the struct, add an
  `env`/`envInt` line, document it in README's config table and (for the
  agent) in `deploy/` service files.
- Handlers are thin: validate → store call → `hub.Broadcast` → `writeJSON`.
  Errors are plain-text `http.Error` with precise codes (400/401/404/409/…).
  Every body-accepting endpoint caps input with `http.MaxBytesReader`.
- Tests use the full real stack: `newTestServer(t)` (integration_test.go)
  spins httptest + real store and drives it through the same `Client` the
  daemon uses. Runner tests use a fake `claude` shell script via
  `HIVEMIND_CLAUDE_BIN` — never a real Claude call in tests.

## Publishing

Work happens in the private repository (`origin`). The public repository
(`public`) receives the same changes as separate commits, without the private
history.

| Rule | Detail |
|---|---|
| When | After every push to `main` on `origin` |
| What | Every fix and every change, one public commit per change |
| Never published | Anything custom, machine-specific or private to the owner's environment: real host names, addresses, user names, home paths, tokens, account details, screenshots or logs with real data |
| Where private material goes | Outside the tracked tree. A tracked file must be safe to publish |
| Direction | `origin` to `public` only. Never push a branch from `origin` to `public`, and never pull `public` into `origin` |
| Deploys | Servers pull from `origin` |

Steps:

1. Run `make ci`. Stop on any failure.
2. Scan the tree for private material. Stop on any hit and fix it on `origin` first.

   ```sh
   git grep -n -i -E '192\.168\.|/Users/[a-z]|/home/[a-z]|C:\\Users\\[a-z]' -- . ':!go.sum' \
     | grep -v -E '/(you|u)([/\\. ]|$)'
   ```

   Also check new images and example values by eye, and search for the
   owner's own host, user and domain names.
3. Read each commit message that will be published. Rewrite any that names a
   real machine, person, address or incident.
4. Publish each new commit on `main` as its own commit on `public`:

   ```sh
   git fetch origin && git fetch public
   base=$(git rev-parse 'public/main^{tree}')
   last=$(git rev-list --first-parent origin/main | while read -r c; do
     [ "$(git rev-parse "$c^{tree}")" = "$base" ] && echo "$c" && break; done)
   test -n "$last" || { echo "no published commit found on origin/main" >&2; exit 1; }
   parent=$(git rev-parse public/main)
   for c in $(git rev-list --reverse --first-parent "$last..origin/main"); do
     parent=$(git log -1 --format=%B "$c" | git commit-tree -S "$c^{tree}" -p "$parent")
   done
   git push public "${parent}:refs/heads/main"
   ```

5. Confirm `git diff origin/main public/main` is empty.
