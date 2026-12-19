//go:build windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// ps runs a PowerShell snippet and returns its trimmed output.
func ps(t *testing.T, script string) string {
	t.Helper()
	out, err := exec.Command("powershell", "-NoProfile", "-ExecutionPolicy", "Bypass",
		"-Command", script).CombinedOutput()
	if err != nil {
		t.Fatalf("powershell failed: %v\n%s", err, out)
	}
	return strings.TrimSpace(string(out))
}

// runRepair writes the repair script for task name and runs it, as the agent does.
func runRepair(t *testing.T, name, exe string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "repair.ps1")
	if err := os.WriteFile(path, []byte(repairScript(name, exe, filepath.Dir(exe))), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("powershell", "-NoProfile", "-ExecutionPolicy", "Bypass", "-File", path).CombinedOutput()
	if err != nil {
		t.Fatalf("repair script failed: %v\n%s", err, out)
	}
	return strings.TrimSpace(string(out))
}

// registerTask registers a throwaway task whose trigger is a year out, so it
// never fires, but repeats, so only the console form is at issue. Skips when
// Task Scheduler is not usable here.
func registerTask(t *testing.T, name, execute, args, dir string) {
	t.Helper()
	reg := fmt.Sprintf(`$a = New-ScheduledTaskAction -Execute '%s' -Argument '%s' -WorkingDirectory '%s'
$tr = New-ScheduledTaskTrigger -Once -At (Get-Date).AddYears(1) -RepetitionInterval (New-TimeSpan -Minutes 1) -RepetitionDuration (New-TimeSpan -Days 1)
Register-ScheduledTask -TaskName '%s' -Action $a -Trigger $tr -Force | Out-Null`, execute, args, dir, name)
	if out, err := exec.Command("powershell", "-NoProfile", "-Command", reg).CombinedOutput(); err != nil {
		t.Skipf("cannot register a scheduled task here: %v\n%s", err, out)
	}
	t.Cleanup(func() {
		_ = exec.Command("powershell", "-NoProfile", "-Command",
			"Unregister-ScheduledTask -TaskName '"+name+"' -Confirm:$false").Run()
	})
}

// The installer used to start the .exe directly, and the old repair wrote the
// path back with doubled backslashes. Both forms are ours, and both move to
// conhost --headless with quoted paths. A second run then finds nothing to do.
func TestRepairScriptMigratesDirectExeTask(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "hivemind.exe")
	if err := os.WriteFile(exe, []byte("stub"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ label, execute string }{
		{"plain path", exe},
		{"doubled backslashes", strings.ReplaceAll(exe, `\`, `\\`)},
	} {
		t.Run(tc.label, func(t *testing.T) {
			name := fmt.Sprintf("hivemind-agent-test-%d-%s", os.Getpid(), strings.Fields(tc.label)[0])
			registerTask(t, name, tc.execute, "agent -hide-console", filepath.Dir(exe))

			if got := runRepair(t, name, exe); !strings.Contains(got, "console not headless") {
				t.Fatalf("first run = %q, want it to migrate the direct-exe form", got)
			}
			action := ps(t, `$a = (Get-ScheduledTask -TaskName '`+name+`').Actions[0]; $a.Execute + "|" + $a.Arguments`)
			wantExec := `"` + filepath.Join(os.Getenv("SystemRoot"), "System32", "conhost.exe") + `"`
			wantArgs := `--headless "` + exe + `" agent -hide-console`
			if !strings.EqualFold(action, wantExec+"|"+wantArgs) {
				t.Errorf("action after repair = %q\nwant %q", action, wantExec+"|"+wantArgs)
			}
			if strings.Contains(action, `\\`) {
				t.Errorf("repair wrote doubled backslashes again: %q", action)
			}
			if got := runRepair(t, name, exe); got != "ok" {
				t.Errorf("second run = %q, want ok: the headless form must read as healthy", got)
			}
		})
	}
}

// A task the user shaped themselves is not ours to rewrite: only a path that
// has gone missing justifies touching it.
func TestRepairScriptLeavesCustomTasksAlone(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "hivemind.exe")
	if err := os.WriteFile(exe, []byte("stub"), 0o755); err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("hivemind-agent-test-custom-%d", os.Getpid())
	registerTask(t, name, exe, "agent -hide-console -foo", filepath.Dir(exe))
	if got := runRepair(t, name, exe); got != "ok" {
		t.Errorf("custom task: repair = %q, want ok", got)
	}
}

// The old regex glued arguments onto an unquoted path and tested the result
// as a file; a task whose path really is gone must still be caught.
func TestRepairScriptRepairsMissingPath(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "hivemind.exe")
	if err := os.WriteFile(exe, []byte("stub"), 0o755); err != nil {
		t.Fatal(err)
	}
	gone := filepath.Join(filepath.Dir(exe), "quarantined.exe")
	name := fmt.Sprintf("hivemind-agent-test-missing-%d", os.Getpid())
	registerTask(t, name, gone, "agent -hide-console", filepath.Dir(exe))
	got := runRepair(t, name, exe)
	if !strings.Contains(got, "action pointed at "+gone) {
		t.Errorf("repair = %q, want it to name the missing %s", got, gone)
	}
	if strings.Contains(got, "agent -hide-console") {
		t.Errorf("repair = %q: arguments were glued onto the path again", got)
	}
}
