package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// runManage turns this machine into a hive "management node": the worker
// agent's user gets passwordless sudo, and the agent is pinned to run as that
// user (non-root — Claude Code refuses --dangerously-skip-permissions under
// root) with HIVEMIND_ALLOW_DANGEROUS=1. After this, tasks submitted through
// the hive can run privileged commands via sudo on both runners: shell tasks
// call `sudo …` directly, claude tasks do the same under -P bypassPermissions.
//
// Must run as root; the two changes it makes (a sudoers drop-in and a systemd
// override) are files under /etc, so they survive reboots.
func runManage(args []string) int {
	fs := flag.NewFlagSet("setup-management", flag.ExitOnError)
	unit := fs.String("unit", "hivemind-agent", "systemd unit of the worker agent")
	user := fs.String("user", "", "agent user (default: detected from the unit, then $SUDO_USER)")
	sudoCmds := fs.String("sudo-commands", "ALL", "commands to grant passwordless (sudoers spec)")
	_ = fs.Parse(args)

	if os.Geteuid() != 0 {
		fmt.Fprintln(os.Stderr, "setup-management must run as root:  sudo hivemind setup-management")
		return 1
	}

	target := *user
	if target == "" {
		target = strings.TrimSpace(runOut("systemctl", "show", *unit, "-p", "User", "--value"))
	}
	if target == "" || target == "root" {
		target = os.Getenv("SUDO_USER")
	}
	if target == "" || target == "root" {
		fmt.Fprintln(os.Stderr,
			"could not determine a non-root agent user — pass --user (the agent must not run as root)")
		return 1
	}

	// 1. Passwordless sudoers, validated on a temp file before it goes live so
	// a syntax error can never lock the box out of sudo.
	sudoers := fmt.Sprintf(
		"# hivemind management node — passwordless sudo for the agent user so tasks\n"+
			"# submitted through the hive can run privileged commands without a TTY.\n"+
			"# SECURITY: anyone with the hive token can run these as root on this host.\n"+
			"%s ALL=(ALL) NOPASSWD: %s\n", target, *sudoCmds)
	tmp, err := writeTempSudoers(sudoers)
	if err != nil {
		fmt.Fprintln(os.Stderr, "write sudoers:", err)
		return 1
	}
	defer os.Remove(tmp)
	if out, err := exec.Command("visudo", "-cf", tmp).CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "sudoers validation failed: %s\n", out)
		return 1
	}
	dest := "/etc/sudoers.d/hivemind-agent"
	if err := os.WriteFile(dest, []byte(sudoers), 0o440); err != nil {
		fmt.Fprintln(os.Stderr, "install sudoers:", err)
		return 1
	}
	fmt.Printf("==> %s\n    %s NOPASSWD: %s\n", dest, target, *sudoCmds)

	// 2. systemd override: pin the agent to the user and allow bypassPermissions.
	dropDir := "/etc/systemd/system/" + *unit + ".service.d"
	if err := os.MkdirAll(dropDir, 0o755); err != nil {
		fmt.Fprintln(os.Stderr, "mkdir override dir:", err)
		return 1
	}
	override := fmt.Sprintf("[Service]\nUser=%s\nEnvironment=HIVEMIND_ALLOW_DANGEROUS=1\n", target)
	if err := os.WriteFile(dropDir+"/10-management.conf", []byte(override), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, "write override:", err)
		return 1
	}
	fmt.Printf("==> %s/10-management.conf\n    User=%s, HIVEMIND_ALLOW_DANGEROUS=1\n", dropDir, target)

	// 3. Reload + restart so it takes effect now.
	if out, err := exec.Command("systemctl", "daemon-reload").CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "daemon-reload: %s\n", out)
		return 1
	}
	if out, err := exec.Command("systemctl", "restart", *unit).CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "restart %s: %s\n", *unit, out)
		return 1
	}
	fmt.Printf("==> restarted %s as %s\n", *unit, target)

	fmt.Println("\nManagement node ready. Hive tasks can now run privileged commands via sudo —")
	fmt.Println("shell tasks directly, claude tasks under -P bypassPermissions.")
	fmt.Println("SECURITY: the hive token is now effectively root on this machine.")
	return 0
}

func writeTempSudoers(content string) (string, error) {
	f, err := os.CreateTemp("", "hivemind-sudoers-*")
	if err != nil {
		return "", err
	}
	path := f.Name()
	_, err = f.WriteString(content)
	if err == nil {
		err = f.Chmod(0o440)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(path)
		return "", err
	}
	return path, nil
}
