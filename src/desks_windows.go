//go:build windows

package main

import (
	"context"
	"os"
	"syscall"
	"time"
	"unsafe"
)

const (
	deskCanRestart       = false
	deskStartSupported   = false
	deskQueryLimitedInfo = 0x1000
	deskStillActive      = 259
)

var deskQueryImageName = syscall.NewLazyDLL("kernel32.dll").NewProc("QueryFullProcessImageNameW")

func deskAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	h, err := syscall.OpenProcess(deskQueryLimitedInfo, false, uint32(pid))
	if err != nil {
		return err == syscall.ERROR_ACCESS_DENIED
	}
	defer syscall.CloseHandle(h)
	var code uint32
	if err := syscall.GetExitCodeProcess(h, &code); err != nil {
		return false
	}
	return code == deskStillActive
}

func deskTerminate(pid int) error {
	if deskProtectedPid(pid) {
		return syscall.ERROR_ACCESS_DENIED
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	defer p.Release()
	return p.Kill()
}

func deskProcInfo(ctx context.Context, pid int) (string, []string, bool) {
	h, err := syscall.OpenProcess(deskQueryLimitedInfo, false, uint32(pid))
	if err != nil {
		return "", nil, false
	}
	defer syscall.CloseHandle(h)
	buf := make([]uint16, 32768)
	n := uint32(len(buf))
	r, _, _ := deskQueryImageName.Call(uintptr(h), 0, uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&n)))
	if r == 0 || int(n) > len(buf) {
		return "", nil, false
	}
	return syscall.UTF16ToString(buf[:n]), nil, false
}

func deskProcStartTime(ctx context.Context, pid int) (time.Time, bool) {
	return time.Time{}, false
}

func deskProcStartTicks(pid int) string { return "" }
