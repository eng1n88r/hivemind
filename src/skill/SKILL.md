---
name: hivemind
description: >
  Operate the user's hivemind LAN command center: see which of their machines
  are online and how loaded they are, run commands or headless Claude Code
  tasks on other machines (macbooks, linux servers, raspberry pis, windows
  boxes), collect the results, and onboard new machines as workers. Use this
  skill whenever the user mentions hivemind, "the hive", their command center,
  their other machines / boxes / servers / pis, running or checking something
  "on the pi / on the server / on the other laptop", delegating or fanning work
  out across machines, or the health and status of their machines — even if
  they never say the word hivemind.
---

# hivemind — LAN command center

The user's machines each run a `hivemind agent` daemon that registers with a
central server and executes work it claims. You drive all of it through the
`hivemind` CLI (installed next to this skill). Tasks run under one of two
runners: **shell** (the prompt is a plain shell command) or **claude** (the
prompt goes to headless Claude Code on that machine). Machines advertise which
runners they support, and the server only routes tasks a machine can run.

## Pick the cheapest thing that answers the question

This is the decision that matters most, because the three levels differ by
orders of magnitude in cost and blast radius. Work down this list and stop at
the first one that answers the user:

**1. The registry already knows it — no execution anywhere.**
`hivemind agents -json` returns live host stats for every machine:
`stats.os_version`, `stats.mem_total`, `stats.mem_free`, `stats.disks[]`
(mount/total/free), refreshed about once a minute, plus `online`, `ip`,
`hostname`, `os`, `arch`, `tags`, `runners`. Free RAM, disk space, OS version,
and up/down all come from this one call. Dispatching tasks to collect them is
slower and pointlessly runs code on the user's machines.

**2. A shell command answers it — `-r shell`, and nothing else runs.**
The agent executes the command directly on the target host and streams the
output back. Nothing is spawned beyond that one process. Use this for
`systemctl status`, `docker ps`, a build, a script, `git pull`, a specific
path's usage, live load — anything a terminal could tell you.

**3. It genuinely needs an agent's judgment — the claude runner (default).**
This starts a **full headless Claude Code session on the remote machine**: its
own context, its own tool loop, its own token spend, with permission to edit
files there. Reserve it for work that requires reasoning, code changes, or
multi-step tool use.

The failure mode to avoid: if the user asks how much free RAM a machine has,
the answer is step 1 — and if the snapshot were somehow unavailable, step 2
(`-r shell -t <machine> "free -h"`). It is never correct to spawn a remote
Claude session to run one command. That machine already has a worker daemon
capable of executing it; the claude runner would boot an entire agent to type
one line of shell, costing tokens and time and handing it edit permissions for
no reason. Same rule when the target is the machine you're on: route through
the hive by name if the user is asking about it as a hive member, but never
escalate a data-gathering question into a remote agent session.

## Connecting

The CLI reads `HIVEMIND_URL` and `HIVEMIND_TOKEN` from the environment or
`~/.config/hivemind/config` (KEY=VALUE lines). `hivemind agents` doubles as a
connectivity check. If it reports "server not configured", ask the user for the
server URL and token rather than guessing.

## Dispatching work

```sh
# a command on one machine, streamed live; exit code mirrors the task outcome
hivemind submit -r shell -t rpi4 -w "systemctl status nginx"

# a claude task on any machine carrying ALL these tags
hivemind submit -T linux,gpu -w "run the test suite in ~/proj and summarize failures"

# a labeled claude task — a machine guarded for `work` accepts only these
hivemind submit -A work -w "review the migration plan in ~/src/api"

# fire-and-forget: prints the task id, collect the result whenever
hivemind submit -t macbook -d ~/code/app "refactor the auth module per TODO.md"

# a long prompt from stdin
cat plan.md | hivemind submit -t builder -
```

Note the `-r shell` in the first example: **the runner flag is what decides
whether a remote Claude session gets spawned**, and claude is the default, so a
`submit` without `-r shell` starts an agent on the far side. Pass it whenever a
command is all you need.

Keeping machines current: agents pull the server's binary on their own (at
startup, then every 15 minutes), deferring while a task runs. `hivemind agents`
has a VERSION column for spotting stale machines, `hivemind update -a` makes
every online machine check now, and `hivemind update` updates this one. If a
machine stays on an old build, its binary is somewhere the agent cannot write —
say so rather than retrying.

`hivemind reinstall <machine>` re-runs the installer there and restarts —
needed when the service definition, launcher, or skill changed, not just the
binary. It keeps the machine's identity; re-running the raw install command by
hand does not, and can drop tags and account guards. Either way the installer
looks for `claude`, `herdr` and `git` again and keeps every other setting in
the machine's config (workdir, parallelism, tool paths that still exist).

When a machine reports it cannot replace its own binary, its `/usr/local/bin`
needs root. `hivemind update` in a **terminal on that machine** prompts for the
sudo password and restarts the local agent. You cannot do this for the user
over the hive: dispatched as a shell task there is no terminal, so the command
declines instead of prompting. Say what they need to run and where.

`hivemind reinstall -print <machine>` prints that machine's install command
with its name, tags and account already filled in — for boxes that cannot
reinstall themselves (an old build, or sudo needing a password). Never hand a
machine an install command with blank fields: the installer sets the name,
account, account guard, tags and modules from them and would drop its tags and
account guard.

`hivemind restart <machine>` bounces a machine's daemon (`-a` for all online,
`-f` to skip waiting for tasks in flight). It re-executes the agent, so it
works the same on every OS and is the way to pick up a binary replaced by hand.
It does not reload `~/.config/hivemind/config` — that needs a service restart.

Shell prompts run under `sh -c`, or as a batch script under `cmd /C` on
Windows. Quotes and multi-line scripts work on every platform; on Windows the
prompt follows batch rules, so a literal percent is `%%` and `for` variables
are `%%i`.

Later, once: `hivemind submit -at 2h ...` (also `-at 09:00`, `-at "tue 09:00"`).
It becomes a task with status `scheduled`, visible in `hivemind tasks`, and is
released when its time comes.

Machine config: `hivemind config pull` checks out the user's dotfiles on a
machine, cloning on first run — the one command for setting up a new box.
`-a` does the whole hive, `-n` shows what would change. It never touches
`~/.ssh/config.d/`, which holds that machine's credentials.

Recurring work: `hivemind schedule add -n <name> -s <when> [same flags as submit] <prompt>`.
`-s @wake` fires the first time a machine comes online each day — use it for
laptops, which are asleep at whatever hour a clock schedule would pick. Clock
specs (`@daily`, `@every 30m`, `07:30`, `mon 09:00`) suit the always-on boxes.
A scheduled task aimed at a sleeping machine waits in the queue and runs when
it wakes; `-max-delay` drops it instead if that would be too late to matter.

Targeting: `-t name` pins one machine (the task queues if it is offline);
`-T tag1,tag2` means any machine having all those tags; `-A account` labels
the task so guarded machines will accept it; nothing means the first idle
capable machine. Constraints compose — a task runs only where all of them
hold. Other flags: `-d` workdir, `-m` model, `-P` permission-mode, `-timeout`
seconds, `-json`, `-w` to wait.

**Account labels and guarded machines.** Some machines are guarded: their
`accepts` policy (the ACCEPTS column in `hivemind agents`) means they run
only tasks labeled with a matching `-A` — a machine that accepts `work` runs
only `-A work` tasks. Unlabeled tasks never reach a guarded machine. Label a
task with the account it belongs to (`-A work`); leave other tasks unlabeled.
Open machines (`accepts *`) run anything, including labeled tasks, so pin with
`-t` when something must run on the guarded box specifically.

Claude tasks default to the `acceptEdits` permission mode. `bypassPermissions`
works only on agents started with `HIVEMIND_ALLOW_DANGEROUS=1` and otherwise
fails the task outright, so use it only when the user has asked for it.

## Collecting results

```sh
hivemind watch <id>       # live output; exits non-zero unless the task succeeded
hivemind result <id>      # just the final answer/output; exit code mirrors outcome
hivemind status <id>      # the full task record
hivemind tasks -s running # list; filters: -s status, -a agent, -n limit (rows are
                          # summaries: prompt excerpt, no result — use status/result)
hivemind cancel <id>      # queued → cancelled at once; running → the agent kills it
```

Ids work as unique prefixes, like git. Prefer `-json` when you need to parse:
useful fields are `status` (`queued|claimed|running|succeeded|failed|timeout|
cancelled`), `result_text`, `exit_code`, and `error`.

For several machines at once, don't serialize on `-w` — that makes the user
wait for the sum of every task. Submit them all first, then collect:

```sh
for m in pi4 server nas; do
  hivemind submit -r shell -t $m -json "uptime" | jq -r .id
done > /tmp/ids
while read id; do hivemind result "$id"; done < /tmp/ids
```

A task that failed shows up in the exit code and in `status`/`error`, so check
outcomes instead of assuming success — and report failures to the user plainly
rather than papering over them.

## Onboarding a machine

The easy path is the server's own installer — one command does everything:
binary, `~/.config/hivemind/config`, a service that survives reboots
(launchd / systemd / Scheduled Task), this skill, and a registration check:

```sh
curl -fsSL "$HIVEMIND_URL/install.sh?token=$HIVEMIND_TOKEN&name=<unique-name>&tags=<tags>" | sh
# windows: irm "$HIVEMIND_URL/install.ps1?token=...&name=..." | iex
# optional params: account=work, accept=work (guard this machine), modules=desks (enable modules)
```

The installer finds `claude`, `herdr` and `git` on the machine (PATH, then the
usual per-user and package-manager directories) and writes their locations to
the config, so the service finds them despite its short PATH; its summary says
what was found. Re-running the installer is safe (it replaces the existing
install and keeps settings it does not manage). On
windows, an **administrator** PowerShell gets a boot-time service (runs before
login); a normal one gets an at-logon service.

To take a machine out of the hive, the same one-liner with `uninstall=1` stops
and removes the service, deregisters it from the dashboard, and deletes the
binary/config/skill — its in-flight tasks are failed with "agent removed":

```sh
curl -fsSL "$HIVEMIND_URL/install.sh?token=$HIVEMIND_TOKEN&name=<name>&uninstall=1" | sh
# windows: irm "$HIVEMIND_URL/install.ps1?token=...&name=<name>&uninstall=1" | iex
```

Registration itself is automatic — a machine joins the moment its daemon
starts, and re-registering under the same name updates the record rather than
duplicating it. For a temporary, no-service join (a trial you'll undo):

```sh
HIVEMIND_URL=<server> HIVEMIND_TOKEN=<token> \
HIVEMIND_AGENT_NAME=<unique-name> \
nohup hivemind agent > /tmp/hivemind-agent.log 2>&1 &
echo $! > /tmp/hivemind-agent.pid

hivemind agents   # confirm it came up — a nohup daemon can die with its shell
```

To stop a worker you started this way, kill that captured pid — `kill $(cat
/tmp/hivemind-agent.pid)`. Resist `pkill -f "hivemind agent"`: a machine may
legitimately run several daemons, and a pattern kill takes down every one of
them plus any task they were mid-way through.

Useful agent variables: `HIVEMIND_ACCOUNT` (plan label),
`HIVEMIND_ACCEPT_ACCOUNTS` (guard), `HIVEMIND_CLAUDE_BIN` (claude path when
not on PATH), `HIVEMIND_CLAUDE_CONFIG_DIR` (two logins on one machine),
`HIVEMIND_MAX_PARALLEL`, `HIVEMIND_WORKDIR`. A machine without the claude CLI
still joins usefully — it advertises the shell runner only.

## Privileged work on management nodes

Some nodes are set up (via `sudo hivemind setup-management`) so the hive can
manage them — restart services, install packages, run upgrades. On those, the
agent's user has passwordless sudo, so:

- **shell** tasks can escalate directly: `hivemind submit -r shell -t host "sudo systemctl restart nginx"`.
- **claude** tasks need `-P bypassPermissions` to leave the sandbox and may
  then call `sudo` themselves: `hivemind submit -t host -P bypassPermissions "…"`.

If a privileged shell task fails with a sudo password prompt, or a claude task
reports it can't run commands / "cannot be used with root", that node isn't a
management node (or the agent runs as root, which breaks the claude runner).
Tell the user to run `sudo hivemind setup-management` on it once. Don't try to
pipe a sudo password through a task — it would be stored in the clear.

Prefer the shell runner for straightforward privileged commands (a restart, an
apt install); reserve claude+bypassPermissions for work that needs judgment
(diagnose then fix, conditional upgrades).

## When something looks wrong

- `failed` with "agent lost" — the worker went offline mid-task. Tasks are
  never auto-retried, because a prompt may have already changed things on that
  machine; check `hivemind agents` and resubmit deliberately.
- A task sits `queued` — no online machine matches its target, account, tags,
  and runner (a claude task with only shell-only machines online, say). Say so
  rather than waiting indefinitely.
- "agent X only runs tasks labeled …" / "does not accept … tasks" — the named
  machine is guarded and the task's label doesn't qualify. Add the right `-A`
  if the work genuinely belongs there; otherwise target an open machine.
- "target agent not found" — that exact `-t` name isn't registered; list agents
  to find the real one.
- Targeted at an offline machine — the task waits for its return. Tell the user
  instead of silently leaving it queued.
- `[hivemind: output truncated]` — the task exceeded the output cap (10 MB by
  default) and the tail was dropped.
