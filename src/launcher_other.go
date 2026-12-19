//go:build !windows

package main

// repairLauncher is a Windows concern. systemd and launchd units name the
// binary directly, so there is no separate launcher to lose.
func repairLauncher() {}
