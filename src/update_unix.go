//go:build !windows

package main

import (
	"log"
	"os"
	"syscall"
)

// restartProcess restarts the agent onto the binary now at exe and never
// returns.
//
// Under a service manager it simply exits: systemd (Restart=always) and
// launchd (KeepAlive) start it again, and that fresh start re-reads the
// unit's EnvironmentFile — so an edit to ~/.config/hivemind/config (tags,
// an advertised address) actually takes effect. A re-exec would inherit the
// old environment and quietly ignore the edit.
//
// With no supervisor — an agent started by plain nohup — exiting would be
// the end of it, so it re-execs in place instead: same pid, old environment,
// new binary. The environment is deliberately not re-read from the config
// file there: a machine configured purely by env vars must never be
// redirected by an unrelated file left in $HOME.
func restartProcess(exe string) {
	if supervised() {
		log.Printf("exiting for the service manager to restart us on %s", exe)
		os.Exit(exitUpdated)
	}
	if err := syscall.Exec(exe, os.Args, os.Environ()); err != nil {
		log.Printf("re-exec %s failed (%v) — exiting for the service manager to restart us", exe, err)
		os.Exit(exitUpdated)
	}
}

// supervised reports whether a service manager will restart this process if
// it exits. systemd sets INVOCATION_ID for every service it starts; launchd
// sets XPC_SERVICE_NAME for its jobs.
func supervised() bool {
	return os.Getenv("INVOCATION_ID") != "" || os.Getenv("XPC_SERVICE_NAME") != ""
}
