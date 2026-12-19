//go:build windows

package main

import (
	"log"
	"os"
)

// restartProcess ends the process so the supervisor starts the new binary;
// Windows has no exec to replace the image with. The exit code is non-zero on
// purpose: the installer's scheduled task restarts on failure, which is the
// only restart trigger it has.
func restartProcess(exe string) {
	log.Printf("restarting into %s", exe)
	os.Exit(exitUpdated)
}
