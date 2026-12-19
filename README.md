![hivemind — LAN command center for agent tasks](docs/banner.svg)

**Dispatch shell commands and headless Claude Code tasks to every machine on your LAN.**

Run the server on one always-on machine. Run a worker daemon on every other
machine. Submit tasks from any machine or from a Claude Code session, and read
the results from anywhere.

- One static Go binary. No runtime dependencies. Runs on macOS, Linux,
  Raspberry Pi, and Windows.
- Two runners: `shell` runs a plain command, `claude` runs a headless Claude
  Code session. Machines without the claude CLI join as shell-only workers.
- Route tasks by machine name, by capability tags, or by account label.
- The dashboard and `hivemind watch` stream task output live over SSE.
- `hivemind skill install` teaches Claude Code on a machine to drive the hive.

## Dashboard

The floor shows every machine as a room and, for machines with the `desks`
module, every live Claude Code session as a desk: status, current activity,
context use, cost, uncommitted changes, and running subagents. Clicking a
machine opens its desks with a detail panel and the machine's health; the Tasks
tab submits tasks and streams their output. Session cards have two layouts,
Compact (default) and Scene, switched in the filter bar.

![Floor, compact cards: machine rooms with one card per Claude Code session](docs/screenshots/floor.png)

![Floor, scene cards: each session drawn as a pixel-art desk](docs/screenshots/floor-scene.png)

![Machine view: machine health, session cards, and the detail panel of one session with its subagents and repo changes](docs/screenshots/machine.png)

![Tasks: the task table with the detail drawer open on a running task and its live output](docs/screenshots/tasks.png)

## Quick start

### 1. Server

On the always-on machine, with Docker:

```sh
cp .env.example .env    # set HIVEMIND_TOKEN (openssl rand -base64 24), BIND_ADDR=0.0.0.0
docker compose up --build -d
```

Open the dashboard at `http://<server-ip>:7833` and log in with the token.

To run the server without Docker (for example so a worker on the same box can
execute tasks natively), build the binaries with `make release` and install the
systemd unit. See the comments in
[`deploy/hivemind-server.service`](deploy/hivemind-server.service). Set `BIN_DIR`
to the directory holding the cross-compiled binaries so the installer can serve
them.

### 2. Workers

Run one command on each machine:

```sh
# macOS / Linux
curl -fsSL "http://<server-ip>:7833/install.sh?token=<token>&name=rpi4" | sh

# Windows (PowerShell)
irm "http://<server-ip>:7833/install.ps1?token=<token>&name=win-laptop" | iex
```

This downloads the binary from the server, writes the config, installs a service
that restarts on reboot (launchd, systemd, or a Scheduled Task), installs the
Claude Code skill, and confirms the machine registered. The machine appears on
the dashboard within seconds. Re-running the command is safe; it replaces the
existing install.

On Windows, run the command from an **administrator** PowerShell to make the
agent start at boot, before anyone logs in. From a normal PowerShell it starts
at logon instead.

The **Add machine** button on the dashboard's Machines tab generates this command with the URL and
token filled in.

Optional query parameters: `tags=linux,gpu`, `account=work`, `accept=work` (see
[Management nodes](#management-nodes) and
[Account labels](#account-labels)), `modules=desks` (see
[Modules](#modules)). Manual service files are in
[`deploy/`](deploy/).

#### What the installer writes

The installer runs unattended and can be run again at any time with the same
result. It ends with a summary: binary and version, service, each tool with its
path or "not found", modules, the names of the settings it kept, and whether
the machine registered.

| Step | Behaviour |
| --- | --- |
| Find tools | Looks for `claude`, `herdr` and `git` on `PATH`, then in the per-user and package-manager directories below. A tool that is missing is reported, not an error |
| Tool paths | Writes `HIVEMIND_CLAUDE_BIN` and `HIVEMIND_HERDR_BIN` when found, and the directories of all found tools to `HIVEMIND_PATH` (also put on the systemd unit's and launchd job's `PATH`) |
| Existing tool path | A `HIVEMIND_CLAUDE_BIN` or `HIVEMIND_HERDR_BIN` already in the config is kept while it still points at an executable; otherwise it is replaced by what was found, or removed |
| Settings from the URL | `HIVEMIND_URL`, `HIVEMIND_TOKEN`, `HIVEMIND_AGENT_NAME`, `HIVEMIND_ACCOUNT`, `HIVEMIND_TAGS`, `HIVEMIND_ACCEPT_ACCOUNTS`, `HIVEMIND_MODULES` are written from the install command every time; one that the command leaves out is removed |
| Dotfiles repo | `HIVEMIND_DOTFILES_REPO` is the server's `DOTFILES_REPO` when it has one; otherwise the existing line is kept |
| Everything else | Every other line already in the config (`HIVEMIND_WORKDIR`, `HIVEMIND_MAX_PARALLEL`, `HIVEMIND_IP`, …, comments, other variables) is kept unchanged, in its original order, after the lines above |

| Platform | Directories searched after `PATH`, in order |
| --- | --- |
| macOS, Linux | `~/.local/bin`, `~/bin`, `~/.cargo/bin`, `~/.npm-global/bin`, `~/.claude/local`, `~/.nix-profile/bin`, the npm global prefix's `bin` (when `npm` exists), `/opt/homebrew/bin`, `/usr/local/bin`, `/snap/bin`, then the directories already in `HIVEMIND_PATH` |
| Windows | `%USERPROFILE%\.local\bin`, `%USERPROFILE%\.cargo\bin`, `%APPDATA%\npm`, `%USERPROFILE%\scoop\shims`, `%LOCALAPPDATA%\Microsoft\WinGet\Links`, `%LOCALAPPDATA%\Programs\Git\cmd`, `%ProgramFiles%\Git\cmd`, each folder in `%LOCALAPPDATA%\Programs` (and its `bin` and `cmd`), the npm global prefix (when `npm` exists), then the directories already in `HIVEMIND_PATH` |

On macOS and Linux a tool found at a path containing spaces or shell
metacharacters is reported but not written; set the variable by hand.

### 3. CLI

The installer configures worker machines automatically. On any other machine,
write the config:

```sh
mkdir -p ~/.config/hivemind
cat > ~/.config/hivemind/config <<'EOF'
HIVEMIND_URL=http://<server-ip>:7833
HIVEMIND_TOKEN=<token>
EOF
```

## Usage

```sh
hivemind agents                                     # list machines and live host stats
hivemind submit -r shell -t rpi4 -w "df -h /"       # run a command on one machine, stream output
hivemind submit -T linux "summarize today's syslog" # run a claude task on any linux machine
hivemind tasks -s running                           # list running tasks
hivemind result 4bf20d2e                            # print a task's result (ids work as prefixes)
hivemind cancel 4bf20d2e                            # cancel a task
hivemind restart rpi4                               # bounce a machine's agent daemon
hivemind reinstall rpi4                             # re-run the installer there, then restart
```

Flags: `-t` machine name, `-A` account, `-T` tags, `-r` runner, `-d` workdir,
`-w` wait and stream output, `-json` output for scripting.

## Runners

A task's runner decides how the prompt runs on the target machine.

`shell` runs the prompt as a shell command and returns the output:

```sh
hivemind submit -r shell -t rpi4 "systemctl status nginx"
```

`claude` (the default) sends the prompt to a headless Claude Code session, which
can read files, run tools, and edit code:

```sh
hivemind submit -t devbox -d ~/src/api "fix the failing migration test"
```

On Windows the prompt is written to a temporary `.cmd` file and run with
`cmd /C` — passing it on a command line would mangle quotes and drop everything
after the first line. That means Windows shell prompts follow **batch-file**
rules: a literal percent sign is `%%`, and `for` loop variables are `%%i`.

Use `shell` for anything that is just a command. The `claude` runner uses
subscription quota and can modify the machine, so reserve it for work that needs
reasoning. For machine info (RAM, disk, OS, online state), run no task at all —
`hivemind agents -json` returns host stats the agents already report.

## Account labels

Each machine has an account label (`HIVEMIND_ACCOUNT`, default `personal`) that
names the Claude plan it uses. A task can carry a label too (`-A`). A machine
with an accept policy (`HIVEMIND_ACCEPT_ACCOUNTS`) is guarded: it runs only
tasks labeled for it.

Guard a machine:

```sh
HIVEMIND_ACCOUNT=work HIVEMIND_ACCEPT_ACCOUNTS=work hivemind agent
```

Label tasks with `-A`:

```sh
hivemind submit -A work "review the Q3 migration plan"  # runs on the guarded machine or any open machine
hivemind submit "summarize today's syslog"              # never runs on the guarded machine
```

| Task | Guarded machine (`accept=work`) | Open machine (no policy) |
| --- | --- | --- |
| `-A work` | runs | runs |
| `-A personal` | refused | runs |
| unlabeled | refused | runs |

Pin a labeled task with `-t` to force it onto the guarded machine. Submitting
to a guarded machine with a label it doesn't accept fails immediately instead
of queuing forever.

Labels are free-form (`client-a`, `client-b`), and compose with tags and
runners. If one machine holds two Claude logins, run two daemons and set
`HIVEMIND_CLAUDE_CONFIG_DIR` on one.

## Machine config

`hivemind config pull` checks out a dotfiles repo on a machine. The checkout is
a bare git repo at `~/.dotfiles.git` whose work tree is `$HOME`; nothing is
symlinked.

```sh
hivemind config pull              # bring this machine's dotfiles up to date
hivemind config pull -n           # show what would change, change nothing
hivemind config pull -profile server
hivemind config pull -a           # every online machine
hivemind config pull -t rpi4
```

Acting on the local machine needs no server. `-a` and `-t` submit the command
as a shell task.

### Setup

1. Push your dotfiles to a git remote, with paths relative to `$HOME`.
2. Set `DOTFILES_REPO` on the server. Every installer writes it to the machine
   as `HIVEMIND_DOTFILES_REPO`. To set or override it on one machine, put
   `HIVEMIND_DOTFILES_REPO` in `~/.config/hivemind/config`.
3. Optional: add `.config/dotfiles/profiles.conf` and the template directories
   below to the repo.
4. Run `hivemind config pull` on each machine. The first run clones.

Private keys are not part of this. A machine needs its own access to a private
remote before the first pull.

### Files hivemind reads in the repo

| Path | Purpose |
|---|---|
| `.config/dotfiles/profiles.conf` | Profiles, profile selection rules, machine-file mappings |
| `.config/dotfiles/identity/<profile>.conf` | Template for `~/.ssh/config.d/00-identity.conf` |
| `.config/dotfiles/local/` | Templates for machine files |

All three are optional. With no `profiles.conf`, every machine checks out the
whole repo.

### `profiles.conf`

```ini
# A profile: git sparse-checkout patterns (non-cone) for one kind of machine.
[workstation]
/.bashrc
/.config/

[headless]
/.bashrc
/.config/dotfiles/

# tag = profile. First rule, in file order, whose tag the machine has.
[profile-for-tags]
os:darwin = workstation
desktop = workstation
server = headless

# condition = profile. Used when no tag rule matched.
[profile-detect]
file:.config/app/*.sock = workstation
env:WAYLAND_DISPLAY = workstation
default = headless

# template path in the repo = destination relative to $HOME.
[machine-files]
.config/dotfiles/local/app-machine.conf = .config/app/machine.conf
```

| Section | Line format | When the section is absent |
|---|---|---|
| `[<profile>]` | One sparse-checkout pattern per line | — |
| `[profile-for-tags]` | `tag = profile` | No tag rules; detection decides |
| `[profile-detect]` | `condition = profile` | Built-in rules (below) |
| `[machine-files]` | `template = destination` | Naming convention (below) |

### Which profile a machine gets

The first source that gives a profile wins.

| Order | Source |
|---|---|
| 1 | `-profile <name>` |
| 2 | `HIVEMIND_DOTFILES_PROFILE` (config file or environment) |
| 3 | `[profile-for-tags]`, matched against `os:<linux\|darwin\|windows>` and then the machine's `HIVEMIND_TAGS` |
| 4 | `[profile-detect]` |

`[profile-detect]` conditions:

| Condition | True when |
|---|---|
| `os:<name>` | The operating system is `linux`, `darwin` or `windows` |
| `file:<glob>` | A path relative to `$HOME` matches |
| `env:<NAME>` | The environment variable is set and not empty |
| `default` | Always |

A declared `[profile-detect]` section replaces the built-in rules. If none of
its rules match, the pull stops with an error. The built-in rules are:

```ini
os:darwin = mac
os:windows = windows
file:.*-ssh-agent.sock = laptop
env:WAYLAND_DISPLAY = laptop
env:DISPLAY = laptop
default = server
```

When `profiles.conf` exists, selecting a profile it does not declare is an error.

### Files that stay per machine

These are written once from a template and never overwritten.

| File | Template | Written when |
|---|---|---|
| `~/.ssh/config.d/00-identity.conf` | `.config/dotfiles/identity/<profile>.conf` | The file is missing |
| Each `[machine-files]` destination | The mapped template; `<template>.<profile>` is used instead when it exists | The file is missing and its directory exists |

With no `[machine-files]` section, each file `<app>-<name>` in
`.config/dotfiles/local/` is a template for `~/.config/<app>/<name>`. Example:
`app-machine.conf` scaffolds `~/.config/app/machine.conf`, and
`app-machine.conf.headless` is its variant for the `headless` profile.

Do not track `~/.ssh/config.d/` or any machine-file destination in the repo.

### What a pull changes

| Case | Result |
|---|---|
| `-n` | Prints what would change. Nothing is written. |
| First checkout over existing files | Each file about to be replaced is copied to `~/.dotfiles-backup/<timestamp>/` first |
| Changing to a profile with fewer files | Each file the new profile excludes is listed, copied to `~/.dotfiles-backup/<timestamp>/`, then removed |
| Tracked file edited locally, changed upstream | The local copy goes to `~/.dotfiles-backup/<timestamp>/`; the upstream version replaces it |
| Tracked file edited locally, unchanged upstream | Kept and listed |
| `~/.gitconfig` exists and the profile checks out `.config/git/config` | `~/.gitconfig` is moved to `~/.dotfiles-backup/<timestamp>/`, because git lets it override the tracked file |
| Local commits | Kept. The branch only fast-forwards. |

## Scheduled tasks

Once, later:

```sh
hivemind submit -r shell -at 2h -t rpi4 "docker system prune -f"
hivemind submit -at "tue 09:00" "write the weekly summary"
```

Or on a repeat:

```sh
hivemind schedule add -n nightly -s @daily -t rpi4 -r shell "docker system prune -f"
hivemind schedule add -n briefing -s @wake -t macbook -max-delay 4h "summarize my calendar"
hivemind schedule ls
hivemind schedule pause|resume|run|rm <name>
```

Anything waiting to run is a task with status **`scheduled`**, so it shows up in
`hivemind tasks` and in the dashboard next to everything else — including a
schedule's next run, which is written down as soon as the schedule exists. You
can see what is coming tonight, not only what already happened.

A schedule is the repeating rule; each run is its own task with its own result.
It all lives on the server — agents know nothing about any of it, and none of
this needed a change on their side.

**When:** `@wake`, `@hourly`, `@daily`, `@weekly`, `@every 30m`, `07:30`, or
`mon 09:00`. Add `-tz Europe/Berlin` to pin a zone; a daily time holds its
wall-clock hour across a DST change. `submit -at` takes the same times, plus a
plain duration (`2h`).

### Laptops

Wall-clock scheduling assumes the machine is awake at the hour you picked,
which for a laptop it usually is not. Two things handle that.

A task queues at its scheduled time and **waits** — a machine claims work only
when it polls, so a task aimed at a sleeping laptop is simply picked up when it
wakes. Nothing is lost by being asleep.

`@wake` inverts the question: it fires the first time that machine comes online
on a given day, which is the one thing a laptop reliably does. It needs a
target machine, since there is no "online" moment for *any machine with these
tags*.

### What a schedule will not do

- **Pile up.** A machine asleep for five nights produces one run, not five: the
  next run is computed from now, not from the slot that was missed.
- **Run stale.** `-max-delay 4h` drops a run nobody claimed in time (it works
  on `submit` too). Without
  it, a task waits indefinitely — fine for a backup, wrong for a morning
  briefing. An expired task is *cancelled*, not failed: nothing ran and nothing
  broke, so it should not read as an execution failure.
- **Overlap itself.** A schedule whose previous run is still going skips its
  turn rather than starting a second one. These are prompts and commands with
  side effects.

Pausing and resuming is not a backlog: resuming recomputes the next run from
now, so a schedule paused over a holiday does not come back owing a week.

## Management nodes

A management node is a machine the hive is allowed to administer — restart
services, install packages, upgrade the server itself. On a normal worker,
tasks run as a regular user and cannot change the system: `sudo` in a shell
task fails at the password prompt, and claude tasks run sandboxed.

To turn a machine into a management node, run this once on it:

```sh
sudo hivemind setup-management
```

This gives the agent's user passwordless sudo and allows `bypassPermissions`
claude tasks. The settings are files under `/etc`, so they survive reboots.

After that, privileged tasks work:

```sh
hivemind submit -r shell -t host "sudo systemctl restart caddy"
hivemind submit -t host -P bypassPermissions "apply pending package updates"
```

Security: on a management node, the hive token equals root on that machine —
anyone who can submit tasks can run any command as root. Keep the token safe
and use a private transport (see [HTTPS](#https)). To limit what sudo allows,
pass `--sudo-commands "/usr/bin/systemctl, /usr/bin/apt-get"`.

To revoke it, [remove the machine](#removing-a-machine) (which deletes the
sudo grant), or delete `/etc/sudoers.d/hivemind-agent` and
`/etc/systemd/system/hivemind-agent.service.d/10-management.conf` to demote it
back to a normal worker.

## How it works

- Submit queues a task. A task runs only on machines that match every
  constraint it carries: the named target, all tags, runner support, and the
  machine's account guard.
- Agents receive `task.queued` over SSE (with a 20-second poll as backup) and
  claim it. The server hands each task to exactly one agent.
- The agent executes: `shell` runs `sh -c` (on Windows, the prompt is staged
  as a temp `.cmd` batch file and run with `cmd /C`), `claude` runs
  `claude -p` with the prompt on stdin. Output streams back in chunks.
- The agent reports `succeeded`, `failed`, `timeout`, or `cancelled` with the
  exit code and final text. `watch` follows the output live and exits with the
  task's outcome.

Cancellation: queued tasks cancel immediately; running tasks are flagged and the
agent kills the process.

Lost agents: if a worker goes silent for 45 seconds, its in-flight tasks are
marked `agent lost`. They are not auto-retried, because a prompt may have already
changed something on that machine.

## Configuration

All configuration is through environment variables.

### `hivemind serve`

| Variable | Default | Purpose |
| --- | --- | --- |
| `HIVEMIND_TOKEN` | required | Shared secret for agents, CLI, and dashboard login |
| `PORT` | `7833` | Listen port |
| `BIND_ADDR` | all interfaces | Address the server listens on, e.g. `127.0.0.1` when only a reverse proxy on the same host should reach it. With Docker Compose the same variable in `.env` sets the published host address instead (default `127.0.0.1`) |
| `TRUSTED_PROXIES` | loopback only | Comma-separated IPs or CIDRs of reverse proxies whose `X-Forwarded-For` / `X-Forwarded-Proto` are honoured. A proxy on the server's own host needs no entry |
| `ALLOWED_HOSTS` | any | Comma-separated host names (no port) the server answers to. Other names get `421`; IP addresses and `localhost` are always accepted |
| `DATA_DIR` | `/data` | SQLite location |
| `BIN_DIR` | `bin` (bundled in Docker) | Binaries served to the installer |
| `TLS_CERT` / `TLS_KEY` | — | Certificate and key files; set both to serve HTTPS |
| `MAX_TASK_AGE_DAYS` | `30` | Delete finished tasks after this many days (`0` keeps them) |
| `MAX_OUTPUT_MB` | `10` | Per-task output cap |
| `DOTFILES_REPO` | — | Baked into every installer, so `hivemind config pull` works on a new machine |

### `hivemind agent`

| Variable | Default | Purpose |
| --- | --- | --- |
| `HIVEMIND_URL` | required | Server base URL |
| `HIVEMIND_TOKEN` | required | Shared secret |
| `HIVEMIND_AGENT_NAME` | short hostname | Unique name; used for routing |
| `HIVEMIND_TAGS` | — | Comma-separated tags: a role (`laptop`/`desktop`/`server`/`pi`) plus capabilities (`linux`, `gpu`, …) |
| `HIVEMIND_ACCOUNT` | `personal` | This machine's account label |
| `HIVEMIND_ACCEPT_ACCOUNTS` | any task | Guard: run only tasks with one of these labels |
| `HIVEMIND_RUNNERS` | auto | Override advertised runners (claude is auto-detected) |
| `HIVEMIND_WORKDIR` | `$HOME` | Default workdir for tasks that don't set one |
| `HIVEMIND_MAX_PARALLEL` | `1` | Concurrent tasks on this machine |
| `HIVEMIND_CLAUDE_BIN` | `claude` on PATH | Claude CLI location. The installer writes it when it finds `claude` |
| `HIVEMIND_CLAUDE_CONFIG_DIR` | — | Credentials dir; only for two logins on one machine |
| `HIVEMIND_ALLOW_DANGEROUS` | `0` | Set `1` to allow `bypassPermissions` tasks |
| `HIVEMIND_AUTOUPDATE` | `1` | Set `0` to pin this machine to its current binary |
| `HIVEMIND_IP` | observed | The address others should use, when that is not where this machine's packets leave from |
| `HIVEMIND_MODULES` | — | Comma-separated modules to enable on this machine, e.g. `desks` (see [Modules](#modules)) |
| `HIVEMIND_HERDR_BIN` | `herdr` | Path of the `herdr` terminal multiplexer CLI used by the `desks` module. The installer writes it when it finds `herdr` |
| `HIVEMIND_PATH` | — | Directories the agent appends to its `PATH` at start (`:`-separated; `;` on Windows). The installer writes the directories of the tools it found, so tools called by name, such as `git`, are found from a service |

The agent reads these from the environment, falling back to
`~/.config/hivemind/config` for anything unset — the same file the CLI uses, so
a service definition does not need to load it. The environment wins, so a
machine configured by env vars is never redirected by a stale file.

The CLI reads `HIVEMIND_URL` and `HIVEMIND_TOKEN` from the environment or
`~/.config/hivemind/config`.

Claude tasks default to the `acceptEdits` permission mode. `plan` and `default`
pass through. `bypassPermissions` maps to `--dangerously-skip-permissions` and
only works on agents started with `HIVEMIND_ALLOW_DANGEROUS=1`.

## HTTPS

Plain HTTP works on a trusted LAN. Use HTTPS when you want the token encrypted in
transit or need a secure origin for the browser. Three options:

**Reverse proxy with your own domain.** Point a DNS record at the server's LAN IP
(public DNS, or your router's local DNS). Have Caddy fetch a certificate with a
DNS-01 challenge, so no port is exposed to the internet:

```caddyfile
hive.example.com {
  tls { dns cloudflare {env.CF_API_TOKEN} }
  reverse_proxy 127.0.0.1:7833
}
```

Set `BIND_ADDR=127.0.0.1` or firewall port 7833 so only the proxy reaches the
server. Caddy sends `X-Forwarded-Proto`, which the server uses for secure cookies
and `https://` install commands. The proxy must pass the `Host` header through
unchanged (Caddy does). A proxy on another host must be listed in
`TRUSTED_PROXIES`.

**Tailscale.** Serve the port over your tailnet with an automatic certificate and
no domain of your own:

```sh
tailscale serve --bg --https=443 http://127.0.0.1:7833
```

The URL is `https://<machine>.<tailnet>.ts.net`. This also makes the hive
reachable off-LAN.

**Native TLS.** Give the server a certificate directly:

```sh
TLS_CERT=/etc/hivemind/cert.pem TLS_KEY=/etc/hivemind/key.pem hivemind serve
```

Renew with a DNS-01 client (lego, certbot), or use `mkcert` for a private CA.
With a private CA, every machine that talks to the server — browsers, the agent's
Go client, and curl in the installer — must trust the CA.

After enabling HTTPS, set `HIVEMIND_URL` to the `https://` URL on agents and in
`~/.config/hivemind/config`, and re-copy the install commands from the dashboard.

## Security

- One shared token, compared in constant time. Agents and the CLI send it as
  `Authorization: Bearer`. The dashboard exchanges it for a signed cookie at
  `/login`.
- The server refuses to start with an empty token or the `change-me`
  placeholder, and warns about a token shorter than 16 characters.

| Protection | Behaviour |
| --- | --- |
| Token guessing | Per client address (IPv6: per /64): 20 failed token checks in 5 minutes lock that address for 1 minute. While locked, every request that carries a token (Bearer, `?token=` on the installer, `/api/login`) gets `429` with `Retry-After`, before the token is compared. Session cookies and other addresses are not affected. Successful checks are not counted |
| Client address | `X-Forwarded-For` and `X-Forwarded-Proto` are read only when the connection comes from loopback or `TRUSTED_PROXIES`; the right-most address that is not a trusted proxy is used. Otherwise the connection's own address is used |
| Cross-site requests | A `POST`/`PUT`/`PATCH`/`DELETE` authenticated by the session cookie must carry an `Origin` equal to the request's own host and port (or, without `Origin`, `Sec-Fetch-Site: same-origin` or `none`); otherwise `403`. Bearer requests are exempt. The cookie is `SameSite=Strict`, so a link to the dashboard from another site opens the login page |
| DNS rebinding | Set `ALLOWED_HOSTS` to the names you use for the server; requests for any other name get `421` |
| Version disclosure | `GET /api/health` returns `{"ok":true}` to everyone and adds `version` only for an authenticated caller or a caller on the server's own loopback |

- Do not expose the port to the internet. For remote access use a VPN or an
  authenticated reverse proxy.
- Anyone with the token can run tasks on every registered machine. Treat it like
  an SSH key. On a [management node](#management-nodes), it is equivalent to root
  on that machine.
- Agents run the binary the server publishes ([self-update](#workers-update-themselves)).
  Whoever controls the server's `BIN_DIR` controls what every machine runs —
  which is the same reach the token already grants, so it adds no trust, but it
  does mean the server host deserves the same care as the token.

## API

JSON under `/api`. **B** means Bearer token or session cookie.

| Method / Path | Auth | Notes |
| --- | --- | --- |
| `POST /api/login` | – | `{token}` → session cookie |
| `GET /api/health` | – | Liveness probe; `version` only when authenticated or called from the server's loopback |
| `GET /api/info` | B | Server host stats and hive totals |
| `GET /api/install-token` | B | The shared token, for the dashboard's installer one-liners |
| `POST /api/agents` | B | Register or update by name |
| `DELETE /api/agents/{id}` | B | Remove a machine (id or name); fails its in-flight tasks |
| `PUT /api/agents/{id}/heartbeat` | B | `{running_task_ids}` → `{cancel:[ids], watch:[modules], actions:[{id, module, payload}]}` |
| `GET /api/agents` | B | Machines, with computed `online` |
| `POST /api/schedules` | B | Create a schedule → `201` |
| `GET /api/schedules` | B | List schedules |
| `PATCH /api/schedules/{id}` | B | `{enabled}` pauses/resumes; `{run_now}` fires one now |
| `DELETE /api/schedules/{id}` | B | Remove a schedule (id or name) |
| `POST /api/tasks` | B | Submit → `201` |
| `GET /api/tasks` | B | List summaries (200-char prompt excerpt, no result); filters `status`, `agent`, `limit` |
| `GET /api/tasks/{id}` | B | Full id or unique prefix |
| `GET /api/tasks/{id}/output` | B | Incremental chunks via `after=seq` |
| `POST /api/claim` | B | `{agent_id}` → `200` task or `204` |
| `POST /api/tasks/{id}/start` | B | claimed → running |
| `POST /api/tasks/{id}/output` | B | `{seq, chunk}`, idempotent |
| `POST /api/tasks/{id}/complete` | B | Terminal status and result |
| `POST /api/tasks/{id}/cancel` | B | Cancel or flag for the agent |
| `GET /api/update/{os}/{arch}` | B | The bundled binary's `version`, `sha256`, `size`, `path` |
| `POST /api/update` | B | Tell every online agent to check for a new binary now |
| `POST /api/agents/{id}/restart` | B | Restart one machine's daemon (id or name); `{force}` skips the drain |
| `POST /api/agents/{id}/reinstall` | B | Re-run the installer there, then restart |
| `GET /api/events` | B | SSE stream of `agent.*` and `task.*` |

## Modules

A module is an optional collector compiled into the agent daemon. It is off
unless the machine lists it in `HIVEMIND_MODULES`. An enabled module reports a
JSON snapshot of the machine to the server and runs actions sent from the
dashboard. The server stores and forwards both without reading them.

| Module | Reports | Needs |
| --- | --- | --- |
| `desks` | Live Claude Code sessions on the machine | `herdr` (`HIVEMIND_HERDR_BIN`) |

### `desks` requirements

| Requirement | Needed for | Without it |
| --- | --- | --- |
| Claude Code installed, and the agent running as the user who owns the Claude config directory (`~/.claude`, `CLAUDE_CONFIG_DIR`, or `HIVEMIND_CLAUDE_CONFIG_DIR`) | Everything | The machine reports no sessions |
| `git` on the agent's `PATH` | Branch, uncommitted files, unpushed commits | Sessions show as "no repo" |
| The `herdr` terminal multiplexer on the agent's `PATH`, or its full path in `HIVEMIND_HERDR_BIN` | Recap, Compact, Clear, Restart, Resurrect | Sessions are still listed; these actions are refused. Close still works |
| The session running inside a `herdr` pane | Recap, Compact, Clear, Restart for that session | The dashboard says the session is not in a herdr pane |
| The session being idle | Recap, Compact, Clear, Restart | The action is refused until the session is idle |
| macOS or Linux | Restart | Windows returns "Restart is not supported on Windows" |

`herdr` types the command into the session's terminal, so the agent needs no
access to the session itself. A service started by systemd, launchd, or a
scheduled task has a short `PATH`: the installer finds `herdr` and writes its
full path to `HIVEMIND_HERDR_BIN`; set it by hand if `herdr` is installed
somewhere the installer does not look.

| Behaviour | Detail |
| --- | --- |
| Enable | `HIVEMIND_MODULES=desks` on the agent, then restart it; the installer writes it from `modules=desks`. An unknown name is logged and skipped |
| Advertise | `GET /api/agents` lists each machine's enabled modules in `modules` |
| Collect | Every 15 s; every 3 s while a dashboard watched the module in the last 45 s |
| Push | Only when the snapshot changed, and once after every registration |
| Storage | Latest snapshot per machine and module, in server memory. Dropped when the machine goes offline, is removed, or re-registers without the module |
| Snapshot size | 2 MiB |
| Action size | 16 KiB request, 16 KiB result |
| Action delivery | SSE `module.action` first, the next heartbeat reply as fallback. The agent runs each action id once, with a 60 s limit |
| Action wait | The dashboard request returns the result, or `504` after 45 s |

| Method / Path | Caller | Notes |
| --- | --- | --- |
| `GET /api/modules/{name}` | dashboard | `[{agent_id, agent_name, at, data}]`, one entry per machine with a snapshot, sorted by machine name |
| `GET /api/agents/{id}/modules/{name}` | dashboard | One such object; `404` when the machine has no snapshot |
| `POST /api/modules/{name}/watch` | dashboard | Says a dashboard is looking; agents collect faster for 45 s. `204` |
| `POST /api/agents/{id}/modules/{name}/actions` | dashboard | Body is the action JSON → `{ok, message}`. `409` when the machine is offline or does not run the module, `504` when no result arrives |
| `PUT /api/agents/{id}/modules/{name}` | agent | Body is the snapshot JSON. `204` |
| `POST /api/agents/{id}/modules/{name}/actions/{aid}/result` | agent | `{ok, message}`. `204`; `404` when the action is unknown or already resolved |

All routes need the Bearer token or session cookie. `{id}` is a machine id or
name. `{name}` is lowercase letters, digits and `-`, starting with a letter, at
most 32 characters.

| SSE event | Fields | Meaning |
| --- | --- | --- |
| `module.updated` | `agent_id`, `module` | A new snapshot is stored; fetch it |
| `module.watch` | `module` | A dashboard is looking; sent at most once per 5 s per module |
| `module.action` | `agent_id`, `module`, `action: {id, module, payload}` | An action for one machine |

## Removing a machine

Run the install command with `uninstall=1` added:

```sh
# macOS / Linux
curl -fsSL "http://<server-ip>:7833/install.sh?token=<token>&name=rpi4&uninstall=1" | sh

# Windows (PowerShell)
irm "http://<server-ip>:7833/install.ps1?token=<token>&name=win-laptop&uninstall=1" | iex
```

This stops and removes the service, deregisters the machine from the dashboard,
and deletes the binary, config, skill, and logs. Any task the machine was
running is marked failed with `agent removed`. On a management node it also
removes the sudoers grant.

## Upgrading

Upgrade the server, and the machines follow on their own.

```sh
make upgrade    # pull, build, install, restart the service, verify
```

It prints the running build when the server comes back. `/api/health` reports the
build to loopback and authenticated callers, and the dashboard shows it next to
the uptime. Docker installs upgrade with
`docker compose up --build -d`.

Restarts are safe. Tasks persist and agents reconnect on their own. Browser
sessions require a fresh login after a server restart.

### Workers update themselves

Every agent compares its own binary against the one the server bundles for its
platform and pulls the new one when they differ. The comparison is by sha256,
not version string, so it converges in one hop and cannot loop.

```sh
hivemind agents            # VERSION column — spot machines still on an old build
hivemind update -a         # skip the wait: every online machine checks now
hivemind update            # update the binary on this machine
hivemind update -check     # report what an update would do, change nothing
```

Agents check at startup and every 15 minutes. Restarting an agent is therefore
also a way to force a check. What the update will not do:

- **Interrupt a task.** A machine with work in flight defers until it is idle —
  prompts have side effects and there is no safe point to resume one from.
- **Install a binary it cannot run.** The download must match the advertised
  sha256 and then survive running its own `version`. A staged binary that fails
  either check is discarded and the machine keeps the one it has.

Unix agents re-exec in place, so the pid never changes and an agent started
without a service manager comes back too. Windows cannot exec, so the agent
exits and its scheduled task starts it again within a minute — from a
repeating trigger that is ignored while the agent is running, not from
restart-on-failure, which does not reliably fire when a task's program exits
on purpose.

Updating a binary says nothing about whether the thing that *starts* it still
works, and a machine whose launcher is broken will update forever without ever
running. So a Windows agent checks its own scheduled task at startup and
repoints it at itself if what the task names has gone missing — a task someone
deliberately customised is left alone.

Pin a machine with `HIVEMIND_AUTOUPDATE=0` — useful when you are testing a local
build on it.

A machine whose binary it cannot write updates no further: the installer puts
it in a root-owned `/usr/local/bin` while the agent runs as you, and nothing
unattended can answer a sudo password prompt. It logs that once and keeps
running the build it has. Fix it from a terminal on that machine:

```sh
hivemind update    # sudo asks for your password, then the local agent restarts
```

`sudo hivemind update` works too — it reads the config from the home of the
user who invoked it, not root's. Either way root is used for one file write; it
does not make the machine a [management node](#management-nodes), which would
give every task on the hive root there.

It has to be a terminal. Run over the hive's own shell runner, from cron, or
under a service manager, the same command declines rather than prompts — there
would be nobody to answer, and a blocked `sudo` would hang the update forever.
The agent never prompts at all.

The server does not update itself. It is the source everyone else pulls from,
so it goes first — and its `BIN_DIR` is published with it (`make release`
bundles the binaries into the docker image at build time).

### Restarting a machine

```sh
hivemind restart rpi4          # one machine, by name
hivemind restart -a            # every online machine
hivemind restart -f rpi4       # now, losing whatever is in flight
```

The agent re-executes itself, so this works the same whether the machine runs
systemd, launchd, or a scheduled task — you do not have to remember which. It
is also how a binary replaced by hand gets picked up: replace it however you
like, then restart.

Like an update, a restart waits for tasks in flight unless you pass `-f`. A
forced restart loses them; they are reported failed rather than left hanging,
because a re-registration tells the server the process that owned them is gone.

Under systemd or launchd the agent exits and the service manager starts it
again, which re-reads the unit's `EnvironmentFile` — so an edit to
`~/.config/hivemind/config` (tags, an advertised address) takes effect on the
next `hivemind restart`. Windows does the same through its scheduled task. Only
an agent started with plain `nohup` re-execs in place, keeping its environment,
because nothing else would bring it back.

### Reinstalling a machine

A binary swap cannot touch what sits *around* the binary — the systemd unit,
the launchd plist, the Windows launcher, the config, the Claude skill. When one
of those changes, or a machine needs repairing:

```sh
hivemind reinstall rpi4        # re-run the installer there, then restart
hivemind reinstall -a          # every online machine
```

The agent fetches the same installer the **add machine** button gives you and
runs it in **upgrade mode**, which refreshes everything but never stops or
starts the service — nothing in the script can kill the process running it.
The agent then restarts itself through the path above. If the installer fails,
nothing is stopped and the machine keeps the install it had.

Identity comes from the agent's own config, so a reinstall cannot quietly
redefine the machine — the installer sets the name, account, account guard,
tags and modules from the URL's query parameters, and any of those missing from
the URL is dropped. Every other setting in `~/.config/hivemind/config` is kept
(see [What the installer writes](#what-the-installer-writes)).

For a machine `reinstall` cannot drive itself — one still on a build without
self-update, or one whose binary needs a sudo password, since nothing can
answer a prompt — get its command already filled in:

```sh
hivemind reinstall -print rpi4      # then run that line on the machine
```

The **add machine** dialog has the same thing: pick a machine already in the
hive and the name, tags, and account fill in from what it reports. Starting
from an empty form does not upgrade a machine, it redefines it.

## Development

```sh
make run      # server on :7833 with HIVEMIND_TOKEN=test
make test     # unit and integration tests (full HTTP stack, fake claude runner)
make check    # fmt, vet, staticcheck, tidy, tests
make audit    # govulncheck, gosec
```

Pure-Go SQLite (no cgo), Go 1.22+ `ServeMux` routing, an embedded no-build
vanilla-JS frontend, and a strict CSP.

`make sec` runs gosec with the settings in [`.gosec.json`](.gosec.json) and
these rules excluded:

| Rule | Flags | Why it does not apply |
| --- | --- | --- |
| G124 | A cookie without a constant `Secure: true` | The server runs over plain HTTP on a LAN by default; the session cookie sets `Secure` when the request arrived over HTTPS, and is always `HttpOnly` and `SameSite=Strict` |
| G202 | SQL built by string concatenation | Queries are joined from fixed column and clause fragments in `src/store.go`; every value is bound with a `?` placeholder |
| G204, G702 | A subprocess started with non-constant arguments | Running the submitted command, `claude`, `git`, and the installer is what an agent does; anyone who can submit a task already holds the token |
| G304, G703 | A file path that is not a constant | Paths come from the machine's own configuration and home directory (config file, Claude session files, dotfiles, system unit files) |
| G704 | An HTTP request to a non-constant URL | The client only calls the server named in `HIVEMIND_URL` |
| G705 | Request data written to an HTTP response | The installer script is the only such response; it is served as `text/plain` with `nosniff`, and every parameter is checked against an allow-list pattern first |

`.gosec.json` sets the permission limits to `0755` for directories (G301) and
`0644` for files (G306): the systemd drop-in and the installed skill file are
world-readable, and the sudoers drop-in is `0440`.

## License

MIT. See [`LICENSE`](LICENSE).
