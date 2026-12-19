//go:build !windows

package main

import (
	"context"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	deskCanRestart     = true
	deskStartSupported = true
)

func deskAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || err == syscall.EPERM
}

func deskTerminate(pid int) error {
	if deskProtectedPid(pid) {
		return syscall.EPERM
	}
	return syscall.Kill(pid, syscall.SIGTERM)
}

func deskProcStartTime(ctx context.Context, pid int) (time.Time, bool) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ps", "-o", "lstart=", "-p", strconv.Itoa(pid))
	cmd.Env = append(cmd.Environ(), "TZ=UTC", "LC_ALL=C", "LANG=C")
	out, err := cmd.Output()
	if err != nil {
		return time.Time{}, false
	}
	return deskParseStart(strings.TrimSpace(string(out)))
}
