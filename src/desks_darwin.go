//go:build darwin

package main

import (
	"bytes"
	"context"
	"encoding/binary"

	"golang.org/x/sys/unix"
)

func deskProcArgs2(pid int) ([]byte, bool) {
	buf, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil || len(buf) < 4 {
		return nil, false
	}
	return buf, true
}

func deskParseProcArgs2(buf []byte) (string, []string, bool) {
	if len(buf) < 4 {
		return "", nil, false
	}
	argc := int(binary.LittleEndian.Uint32(buf))
	rest := buf[4:]
	end := bytes.IndexByte(rest, 0)
	if end < 0 || argc < 0 {
		return "", nil, false
	}
	exe := string(rest[:end])
	rest = bytes.TrimLeft(rest[end:], "\x00")
	argv := make([]string, 0, min(argc, 4096))
	for len(argv) < argc {
		end = bytes.IndexByte(rest, 0)
		if end < 0 {
			return exe, nil, false
		}
		argv = append(argv, string(rest[:end]))
		rest = rest[end+1:]
	}
	return exe, argv, true
}

func deskProcInfo(ctx context.Context, pid int) (string, []string, bool) {
	buf, ok := deskProcArgs2(pid)
	if !ok {
		return "", nil, false
	}
	return deskParseProcArgs2(buf)
}

func deskProcStartTicks(pid int) string { return "" }
