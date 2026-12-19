//go:build windows

package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// repairLauncherTimeout bounds the PowerShell call. This is best-effort
// housekeeping; it must never hold up the agent.
const repairLauncherTimeout = 60 * time.Second

// repairLauncher repoints the Windows scheduled task at this binary when what
// it currently references has gone missing.
//
// When the file a task launches is removed (by antivirus quarantine, for
// example), the task fails instantly with "file not found" and the agent
// never starts, while autoupdate keeps the binary current: updating a binary
// says nothing about whether the thing that starts it still works. Whoever
// starts the agent by hand should not then have to diagnose the launcher too.
//
// It repairs only when a path the action names no longer exists on disk. A
// task someone deliberately customised is left alone: "not what we would have
// written" is not the same as broken.
func repairLauncher() {
	exe, err := selfPath()
	if err != nil {
		return
	}
	script := repairScript("hivemind-agent", exe, filepath.Dir(exe))

	f, err := os.CreateTemp("", "hivemind-repair-*.ps1")
	if err != nil {
		return
	}
	path := f.Name()
	defer func() { _ = os.Remove(path) }()
	if _, err := f.WriteString(script); err != nil {
		f.Close()
		return
	}
	if err := f.Close(); err != nil {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), repairLauncherTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "powershell", "-NoProfile",
		"-ExecutionPolicy", "Bypass", "-File", path).CombinedOutput()
	msg := strings.TrimSpace(string(out))
	if err != nil {
		log.Printf("launcher check failed: %v: %s", err, msg)
		return
	}
	if strings.HasPrefix(msg, "repaired") {
		log.Printf("scheduled task %s", msg)
	}
}

// psQuote renders s as a PowerShell single-quoted literal. Nothing is an escape
// inside single quotes, so a Windows path comes through with its backslashes
// intact; %q would double every one of them, and the task would point at
// C:\Users\... -- which Windows tolerates, and which then fails the
// existence check on every start.
func psQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// repairScript is the PowerShell the launcher check runs, for the task named
// taskName, this binary at exe, and its directory dir. Split out so a test can
// point it at a throwaway task instead of the real one.
func repairScript(taskName, exe, dir string) string {
	return fmt.Sprintf(`$ErrorActionPreference = "Stop"
$t = Get-ScheduledTask -TaskName "%[3]s" -ErrorAction SilentlyContinue
if (-not $t) { Write-Output "no-task"; exit 0 }

$exe = %[1]s
$dir = %[2]s
$conhost = Join-Path $env:SystemRoot "System32\conhost.exe"

$why = @()
$cur = $t.Actions[0]
$all = "$($cur.Execute) $($cur.Arguments)"
# Only the executables. Each match stops at .exe, so the arguments that follow
# an unquoted path are not glued onto it and tested as part of the path, which
# would make every boot look like a broken launcher and "repair" a fine one.
$missing = [regex]::Matches($all, '[A-Za-z]:\\[^"'']+?\.exe') |
  ForEach-Object { $_.Value } | Where-Object { -not (Test-Path -LiteralPath $_) }
if ($missing) { $why += "action pointed at " + ($missing -join ", ") }

# Without a repeating trigger the agent never comes back from an update: it
# exits on purpose, and restart-on-failure does not reliably fire for that.
$repeats = $t.Triggers | Where-Object { $_.Repetition.Interval }
if (-not $repeats) { $why += "no repeating trigger to restart it after an update" }

# The form the installer used to write: the .exe started directly. That gives
# it a console window, visible until the agent hides it -- and on a machine
# whose default terminal is Windows Terminal, hiding conhost's window does not
# touch the one on screen. It is our own old form, not a customisation, so it
# moves to the headless one. Anything else unfamiliar is left alone.
$curExe = ($cur.Execute.Trim('"') -replace '\\\\', '\')
$direct = ($curExe -ieq $exe) -and ($cur.Arguments.Trim() -eq "agent -hide-console")
if ($direct) { $why += "console not headless" }

if (-not $why) { Write-Output "ok"; exit 0 }

# conhost --headless hosts the console with no window at all: nothing to hide,
# and nothing detached, so Task Scheduler keeps the process. Both paths are
# quoted; a path followed by an unquoted argument is what the old check choked on.
$action = New-ScheduledTaskAction -Execute ('"' + $conhost + '"') `+"`"+`
  -Argument ('--headless "' + $exe + '" agent -hide-console') -WorkingDirectory $dir
$repeat = New-ScheduledTaskTrigger -Once -At (Get-Date) `+"`"+`
  -RepetitionInterval (New-TimeSpan -Minutes 1) -RepetitionDuration (New-TimeSpan -Days 3650)
$triggers = @($t.Triggers | Where-Object { -not $_.Repetition.Interval }) + $repeat
$settings = $t.Settings
$settings.MultipleInstances = "IgnoreNew"
Set-ScheduledTask -TaskName "%[3]s" `+"`"+`
  -Action $action -Trigger $triggers -Settings $settings | Out-Null
Write-Output ("repaired: " + ($why -join "; "))
`, psQuote(exe), psQuote(dir), taskName)
}
