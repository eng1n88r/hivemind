//go:build !windows && !darwin && !linux

package main

import (
	"context"
	"os/exec"
	"strconv"
	"strings"
)

func deskProcInfo(ctx context.Context, pid int) (string, []string, bool) {
	out, err := exec.CommandContext(ctx, "ps", "-o", "comm=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return "", nil, false
	}
	return strings.TrimSpace(string(out)), nil, false
}

func deskProcStartTicks(pid int) string { return "" }
