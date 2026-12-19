//go:build linux

package main

import (
	"context"
	"os"
	"strconv"
	"strings"
)

func deskProcInfo(ctx context.Context, pid int) (string, []string, bool) {
	dir := "/proc/" + strconv.Itoa(pid)
	exe, err := os.Readlink(dir + "/exe")
	if err != nil {
		return "", nil, false
	}
	exe = strings.TrimSuffix(exe, " (deleted)")
	data, err := os.ReadFile(dir + "/cmdline")
	if err != nil || len(data) == 0 {
		return exe, nil, false
	}
	return exe, strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00"), true
}

func deskProcStartTicks(pid int) string {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return ""
	}
	i := strings.LastIndexByte(string(data), ')')
	if i < 0 {
		return ""
	}
	fields := strings.Fields(string(data[i+1:]))
	if len(fields) < 20 {
		return ""
	}
	return fields[19]
}
