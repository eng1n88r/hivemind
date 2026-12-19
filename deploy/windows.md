# Running the hivemind agent on Windows

The agent is a plain console program (`hivemind-windows-amd64.exe agent`) driven
by environment variables. Two ways to keep it running:

## Option A — Task Scheduler (no extra tools)

The `install.ps1` one-liner from the dashboard does all of this for you. By hand:

1. Copy `hivemind-windows-amd64.exe` somewhere stable, e.g.
   `%LOCALAPPDATA%\hivemind\hivemind.exe`.
2. Write `%USERPROFILE%\.config\hivemind\config` with `KEY=VALUE` lines
   (`HIVEMIND_URL`, `HIVEMIND_TOKEN`, `HIVEMIND_AGENT_NAME`, …). The agent reads
   that file itself, so no wrapper script is needed to load it.
3. Task Scheduler → Create Task…
   - Actions: Start a program → `"C:\Windows\System32\conhost.exe"`, arguments
     `--headless "C:\path\to\hivemind.exe" agent -hide-console`.
     `conhost --headless` hosts the agent's console with no window at all, so
     nothing ever appears -- not even the flash you get by starting the .exe
     directly and hiding the window afterwards. `-hide-console` is still
     passed: it sends the log to `agent.log`, and hides the window on the off
     chance there is one. It does nothing when the console is shared with a
     terminal you are using.
   - Triggers: At log on (or At startup, from an elevated shell).
   - Settings: "If the task fails, restart every 1 minute" — this is what
     brings the agent back after it restarts itself for an update.

The agent logs to `agent.log` beside the binary when started this way.

## Option B — NSSM (runs as a service, auto-restarts)

```powershell
choco install nssm
nssm install hivemind-agent C:\hivemind\hivemind.exe agent
nssm set hivemind-agent AppEnvironmentExtra ^
  HIVEMIND_URL=http://hivemind-host:7833 ^
  HIVEMIND_TOKEN=change-me ^
  HIVEMIND_AGENT_NAME=win-laptop ^
  HIVEMIND_TAGS=windows
nssm set hivemind-agent AppStdout C:\hivemind\agent.log
nssm set hivemind-agent AppStderr C:\hivemind\agent.log
nssm start hivemind-agent
```

Set `HIVEMIND_AUTOUPDATE=0` to pin the machine to its current binary; by
default the agent follows the build the server publishes and restarts itself
onto it. Both setups above restart the agent when it exits non-zero, which is
what it does after a successful update — Windows cannot replace a running
process image the way Unix can.

Set `HIVEMIND_MODULES` to a comma-separated list (e.g. `desks`) to enable
optional modules on this machine, and `HIVEMIND_HERDR_BIN` to the full path of
the `herdr` CLI when it is not on the service's `PATH`.

Earlier versions ran the agent through a hidden `.vbs` and a `.cmd` to suppress
the console window. That chain is also exactly what malware persistence looks
like, and antivirus software can quarantine the binary over it; the installer
now removes both files and starts the .exe directly.

Note: a service runs in session 0 — if `claude` is installed per-user, point
`HIVEMIND_CLAUDE_BIN` at its full path (e.g.
`C:\Users\you\AppData\Roaming\npm\claude.cmd`).
