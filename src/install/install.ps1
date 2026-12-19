# hivemind agent installer (windows).
# Served personalized by the hive server: URL, token, and identity are baked in.
# Installs the binary, writes the config, registers a hidden Scheduled Task
# (at logon; from an admin shell, at boot), installs the Claude Code skill, and
# verifies the agent came online. With uninstall=1 it removes all of that;
# with upgrade=1 it refreshes a running install without touching the task.
#   irm "http://<server>:7833/install.ps1?token=..." | iex
$ErrorActionPreference = "Stop"

$Url = "__URL__"
$Token = '__TOKEN__'
$Name = "__NAME__"
$Account = "__ACCOUNT__"
$Tags = "__TAGS__"
$Accept = "__ACCEPT__"
$Modules = "__MODULES__"
$Uninstall = "__UNINSTALL__"   # set (uninstall=1) -> remove the agent from this machine
# set (upgrade=1) -> the agent is running this and restarts itself afterwards:
# refresh everything, but never stop or start the task. Nothing here may kill
# the process executing this script.
$Upgrade = "__UPGRADE__"
# Where the dotfiles live, so `hivemind config pull` works on a new machine
# without being told. Baked in from the server's DOTFILES_REPO.
$DotfilesRepo = "__DOTFILES_REPO__"

if (-not $Name) { $Name = $env:COMPUTERNAME.ToLower() }
$Dir = Join-Path $env:LOCALAPPDATA "hivemind"

# --- uninstall (...&uninstall=1): stop the task, deregister, remove files ----
if ($Uninstall) {
  Write-Host "==> removing hivemind agent '$Name' from this machine"

  # 1. Stop and remove the scheduled task first - a live agent re-registers itself.
  Stop-ScheduledTask -TaskName "hivemind-agent" -ErrorAction SilentlyContinue
  Unregister-ScheduledTask -TaskName "hivemind-agent" -Confirm:$false -ErrorAction SilentlyContinue
  Write-Host "==> scheduled task removed"

  # 2. Deregister from the server so the dashboard forgets the machine.
  try {
    Invoke-RestMethod -Method Delete -Uri "$Url/api/agents/$Name" `
      -Headers @{ Authorization = "Bearer $Token" } | Out-Null
    Write-Host "==> deregistered '$Name' from the hive"
  } catch { Write-Warning "could not deregister '$Name' (offline? already removed?)" }

  # 3. Remove binary, launcher, logs, config, skill, PATH entry. Retry the
  # directory removal while the stopped agent releases its file handle.
  for ($i = 0; $i -lt 10; $i++) {
    try { Remove-Item -Recurse -Force $Dir -ErrorAction Stop; break }
    catch { Start-Sleep -Milliseconds 500 }
  }
  Remove-Item -Recurse -Force (Join-Path $env:USERPROFILE ".config\hivemind") -ErrorAction SilentlyContinue
  Remove-Item -Recurse -Force (Join-Path $env:USERPROFILE ".claude\skills\hivemind") -ErrorAction SilentlyContinue
  $UserPath = [Environment]::GetEnvironmentVariable("Path", "User")
  $NewPath = ($UserPath -split ";" | Where-Object { $_ -and $_ -ne $Dir }) -join ";"
  [Environment]::SetEnvironmentVariable("Path", $NewPath, "User")
  Write-Host "==> done - '$Name' removed"
  return
}

Write-Host "==> hivemind agent '$Name' (windows/amd64) <- $Url"

# --- 1. binary ---------------------------------------------------------------
New-Item -ItemType Directory -Force -Path $Dir | Out-Null

# Windows will not let the download overwrite a running hivemind.exe, but it
# will let us rename one. Outside upgrade mode we stop the agent first so it
# restarts cleanly at the end; even then the file can still be held -- by a
# process started outside the scheduled task, or one that outlived it -- and
# waiting for a lock that nobody is going to release just fails the install.
# So in both modes: move the old .exe aside and write the new one beside it.
# Whatever still holds the old file keeps running from it until it restarts,
# and the leftover is cleaned up on the next agent start.
$Exe = Join-Path $Dir "hivemind.exe"
if (-not $Upgrade) {
  Stop-ScheduledTask -TaskName "hivemind-agent" -ErrorAction SilentlyContinue
  Start-Sleep -Milliseconds 500   # give the task's process tree a moment to go
  # Anything still running would keep the old registration alive and fight the
  # agent this script is about to start -- two daemons, one name. Ending the
  # task does not always take a process that was started outside it.
  Get-Process -Name "hivemind" -ErrorAction SilentlyContinue | Stop-Process -Force -ErrorAction SilentlyContinue
}
if (Test-Path $Exe) {
  Remove-Item "$Exe.old" -Force -ErrorAction SilentlyContinue
  Rename-Item -Path $Exe -NewName "hivemind.exe.old" -ErrorAction SilentlyContinue
}
for ($i = 0; ; $i++) {
  try {
    Invoke-WebRequest -Uri "$Url/bin/hivemind-windows-amd64.exe" `
      -Headers @{ Authorization = "Bearer $Token" } -OutFile $Exe
    break
  } catch {
    if ($i -ge 10) { throw }
    Start-Sleep -Milliseconds 500
  }
}
Write-Host "==> binary: $Exe"

# Put it on the user PATH for CLI use in new shells.
$UserPath = [Environment]::GetEnvironmentVariable("Path", "User")
if ($UserPath -notlike "*$Dir*") {
  [Environment]::SetEnvironmentVariable("Path", "$UserPath;$Dir", "User")
}

# --- 2. config ---------------------------------------------------------------
$CfgDir = Join-Path $env:USERPROFILE ".config\hivemind"
New-Item -ItemType Directory -Force -Path $CfgDir | Out-Null
$Cfg = @("HIVEMIND_URL=$Url", "HIVEMIND_TOKEN=$Token", "HIVEMIND_AGENT_NAME=$Name")
if ($Account) { $Cfg += "HIVEMIND_ACCOUNT=$Account" }
if ($Tags) { $Cfg += "HIVEMIND_TAGS=$Tags" }
if ($Accept) { $Cfg += "HIVEMIND_ACCEPT_ACCOUNTS=$Accept" }
if ($Modules) { $Cfg += "HIVEMIND_MODULES=$Modules" }
if ($DotfilesRepo) { $Cfg += "HIVEMIND_DOTFILES_REPO=$DotfilesRepo" }
Set-Content -Path (Join-Path $CfgDir "config") -Value ($Cfg -join "`r`n")
Write-Host "==> config: $CfgDir\config"

# --- 3. service (Scheduled Task, restarts on failure) -------------------------
# The task starts hivemind.exe directly. A hidden .vbs that runs a .cmd that
# runs the agent, purely to suppress a console window at logon, is also
# precisely the shape of malware persistence, and antivirus software can
# quarantine the binary for it. The agent reads its own config
# file, and conhost --headless (a signed system binary, below) gives it a
# console with no window, so nothing has to be hidden behind a script host.
#
# From a normal shell the task triggers at logon (registering anything better
# needs admin). From an elevated shell it triggers at boot and runs whether
# anyone is logged on or not: an S4U principal runs the task as this user
# without storing a password.
Remove-Item (Join-Path $Dir "hivemind-agent.vbs") -Force -ErrorAction SilentlyContinue
Remove-Item (Join-Path $Dir "hivemind-agent.cmd") -Force -ErrorAction SilentlyContinue

$IsAdmin = ([Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()
  ).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
# conhost --headless hosts the agent's console with no window at all. Starting
# the .exe directly gave it one, visible until the agent hid it -- and on a
# machine whose default terminal is Windows Terminal, hiding conhost's window
# never touched the one on screen. Headless leaves the process attached to a
# console (detaching is what killed it under Task Scheduler) with nothing to
# show. Both paths are quoted so the launcher check reads each as one path.
$Conhost = Join-Path $env:SystemRoot "System32\conhost.exe"
$Action = New-ScheduledTaskAction -Execute "`"$Conhost`"" `
  -Argument "--headless `"$Exe`" agent -hide-console" -WorkingDirectory $Dir
# MultipleInstances IgnoreNew is what makes the repeating trigger below safe:
# it starts the agent when nothing is running and is ignored when something is.
$Settings = New-ScheduledTaskSettingsSet -Hidden -StartWhenAvailable `
  -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries -RestartCount 999 `
  -RestartInterval (New-TimeSpan -Minutes 1) -ExecutionTimeLimit (New-TimeSpan -Days 3650) `
  -MultipleInstances IgnoreNew

# Two triggers. The first starts the agent at boot or logon. The second is what
# actually keeps it alive: restart-on-failure does not reliably fire when a
# task's program exits non-zero, and the agent exits on purpose every time it
# updates or is asked to restart -- so relying on it can leave a machine down
# for good. A minute-by-minute trigger that is ignored while the agent is running
# restarts it after any death, whatever the cause.
$Repeat = New-ScheduledTaskTrigger -Once -At (Get-Date) `
  -RepetitionInterval (New-TimeSpan -Minutes 1) -RepetitionDuration (New-TimeSpan -Days 3650)
if ($IsAdmin) {
  $Trigger = @((New-ScheduledTaskTrigger -AtStartup), $Repeat)
  $Principal = New-ScheduledTaskPrincipal -UserId $env:USERNAME -LogonType S4U
  $StartNote = "starts at boot, no login needed"
} else {
  $Trigger = @((New-ScheduledTaskTrigger -AtLogOn -User $env:USERNAME), $Repeat)
  $Principal = New-ScheduledTaskPrincipal -UserId $env:USERNAME -LogonType Interactive
  $StartNote = "starts at logon; re-run from an admin PowerShell for boot-time start"
}
# Registering over a task that is currently running TERMINATES that run, and a
# replaced task is not a failed one, so restart-on-failure never fires and the
# machine is left with no agent until the next logon. In upgrade mode the agent
# IS the running task, so leave an existing registration alone entirely; a task
# definition that genuinely changed needs a normal (non-upgrade) install.
$Existing = Get-ScheduledTask -TaskName "hivemind-agent" -ErrorAction SilentlyContinue
if ($Upgrade -and $null -ne $Existing) {
  # Do not re-register, but do repair. Updating the binary says nothing about
  # whether the thing that starts it still works: a task pointing at a file
  # that has been removed fails instantly with "file not found", and the agent
  # never runs again while autoupdate keeps the binary dutifully current.
  # Set-ScheduledTask edits in place, so it will not terminate the running one.
  $cur = $Existing.Actions[0]
  $all = "$($cur.Execute) $($cur.Arguments)"
  $missing = [regex]::Matches($all, '[A-Za-z]:\[^"'']+') |
    ForEach-Object { $_.Value.Trim() } | Where-Object { -not (Test-Path $_) }
  if ($missing -or $cur.Execute -ne $Exe) {
    Set-ScheduledTask -TaskName "hivemind-agent" -Action $Action | Out-Null
    Write-Host "==> service: task action repaired (was: $($cur.Execute) $($cur.Arguments))"
  } else {
    Write-Host "==> service: scheduled task left running (the agent restarts itself)"
  }
} else {
  Register-ScheduledTask -TaskName "hivemind-agent" -Action $Action -Trigger $Trigger `
    -Settings $Settings -Principal $Principal -Force | Out-Null
}
if ($Upgrade) {
  Write-Host "==> service: refreshed without stopping the agent"
} else {
  Start-ScheduledTask -TaskName "hivemind-agent"
  Write-Host "==> service: scheduled task 'hivemind-agent' ($StartNote; log: $Dir\agent.log)"
}

# --- 4. Claude Code skill (best-effort) --------------------------------------
try {
  & (Join-Path $Dir "hivemind.exe") skill install | Out-Null
  Write-Host "==> claude skill: ~\.claude\skills\hivemind\"
} catch {}

# --- 5. verify ---------------------------------------------------------------
if ($Upgrade) {
  Write-Host "==> OK: refreshed - the agent restarts itself now"
  return
}
for ($i = 0; $i -lt 15; $i++) {
  Start-Sleep -Seconds 1
  try {
    $agents = Invoke-RestMethod -Uri "$Url/api/agents" -Headers @{ Authorization = "Bearer $Token" }
    if ($agents | Where-Object { $_.name -eq $Name }) {
      Write-Host "==> OK: '$Name' is registered - check the dashboard"
      return
    }
  } catch {}
}
Write-Warning "installed, but '$Name' not visible yet - check $Dir\agent.log"
