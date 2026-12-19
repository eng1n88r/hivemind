package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	deskStartLayout    = "Mon Jan 2 15:04:05 2006"
	deskStartTolerance = 2 * time.Second
)

type deskStartCheck int

const (
	deskStartUnverified deskStartCheck = iota
	deskStartSame
	deskStartDifferent
)

func deskHasControl(s string) bool {
	if !utf8.ValidString(s) {
		return true
	}
	return strings.ContainsFunc(s, unicode.IsControl)
}

func deskStripControl(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == utf8.RuneError {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(s, " "))
}

func deskLabel(s string) string {
	s = strings.TrimLeft(deskShort(deskStripControl(s), 30), "-")
	if s == "" {
		return "claude"
	}
	return s
}

func deskPathParts(p string) []string {
	return strings.FieldsFunc(strings.ToLower(p), func(r rune) bool { return r == '/' || r == '\\' })
}

func deskClaudePath(p string) bool {
	for _, part := range deskPathParts(p) {
		switch part {
		case "claude", "claude.exe", ".claude", "claude-code":
			return true
		}
	}
	return false
}

func deskIsRuntime(exe string) bool {
	parts := deskPathParts(exe)
	if len(parts) == 0 {
		return false
	}
	switch strings.TrimSuffix(parts[len(parts)-1], ".exe") {
	case "node", "bun":
		return true
	}
	return false
}

func deskLooksLikeClaude(exe string, argv []string) bool {
	if exe == "" {
		return false
	}
	if deskIsRuntime(exe) {
		for _, a := range argv[min(1, len(argv)):] {
			if strings.HasPrefix(a, "-") {
				continue
			}
			return deskClaudePath(a)
		}
		return false
	}
	if deskClaudePath(exe) {
		return true
	}
	if real, err := filepath.EvalSymlinks(exe); err == nil && real != exe {
		return !deskIsRuntime(real) && deskClaudePath(real)
	}
	return false
}

func deskParseStart(marker string) (time.Time, bool) {
	t, err := time.Parse(deskStartLayout, strings.Join(strings.Fields(marker), " "))
	return t, err == nil
}

func deskCheckStart(ctx context.Context, reg *deskReg) deskStartCheck {
	marker := strings.TrimSpace(reg.ProcStart)
	if marker == "" {
		return deskStartUnverified
	}
	if want, ok := deskParseStart(marker); ok {
		if !deskStartSupported {
			return deskStartUnverified
		}
		got, ok := deskProcStartTime(ctx, reg.PID)
		if !ok {
			return deskStartDifferent
		}
		if d := got.Sub(want); d < -deskStartTolerance || d > deskStartTolerance {
			return deskStartDifferent
		}
		return deskStartSame
	}
	if _, err := strconv.ParseUint(marker, 10, 64); err == nil {
		ticks := deskProcStartTicks(reg.PID)
		switch {
		case ticks == "":
			return deskStartUnverified
		case ticks == marker:
			return deskStartSame
		}
		return deskStartDifferent
	}
	return deskStartUnverified
}

func deskProtectedPid(pid int) bool {
	return pid <= 1 || pid == os.Getpid() || pid == os.Getppid()
}

func deskReadReg(dir string, pid int) (*deskReg, bool) {
	data, err := os.ReadFile(filepath.Join(dir, "sessions", strconv.Itoa(pid)+".json"))
	if err != nil {
		return nil, false
	}
	var r deskReg
	if !deskDecode(data, &r) {
		return nil, false
	}
	r.configDir = dir
	return &r, true
}

func deskConfirmTarget(ctx context.Context, reg *deskReg) string {
	if deskProtectedPid(reg.PID) {
		return fmt.Sprintf("Refusing to stop pid %d", reg.PID)
	}
	now, ok := deskReadReg(reg.configDir, reg.PID)
	if !ok || now.PID != reg.PID || now.SessionID != reg.SessionID || !deskAlive(reg.PID) {
		return "Session is no longer running"
	}
	if deskCheckStart(ctx, now) == deskStartDifferent {
		return fmt.Sprintf("pid %d now belongs to another process; nothing was stopped", reg.PID)
	}
	exe, argv, _ := deskProcInfo(ctx, reg.PID)
	if !deskLooksLikeClaude(exe, argv) {
		return fmt.Sprintf("pid %d is not a Claude Code process", reg.PID)
	}
	return ""
}

func deskQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func deskTypedPath(p string) bool {
	return p != "" && filepath.IsAbs(p) && !deskHasControl(p)
}

func deskRelaunchArgs(argv []string, exact bool) ([]string, bool) {
	if !exact || len(argv) == 0 || deskIsRuntime(argv[0]) {
		return nil, false
	}
	for len(argv) > 1 && argv[len(argv)-1] == "" {
		argv = argv[:len(argv)-1]
	}
	kept := []string{}
	for i := 1; i < len(argv); i++ {
		a := argv[i]
		if deskHasControl(a) {
			return nil, false
		}
		switch {
		case a == "--resume" || a == "-r" || a == "--session-id":
			if i+1 < len(argv) && !strings.HasPrefix(argv[i+1], "-") {
				i++
			}
		case a == "--continue" || a == "-c":
		case strings.HasPrefix(a, "--resume=") || strings.HasPrefix(a, "--session-id="):
		default:
			kept = append(kept, a)
		}
	}
	return kept, true
}

func deskClaudeCommand(sessionID, configDir string, args []string) (string, string) {
	if !deskUUID.MatchString(sessionID) {
		return "", "Bad session id"
	}
	var b strings.Builder
	if configDir != "" {
		if !deskTypedPath(configDir) {
			return "", "Claude config directory cannot be typed into a terminal safely"
		}
		b.WriteString("CLAUDE_CONFIG_DIR=" + deskQuote(configDir) + " ")
	}
	b.WriteString("claude ")
	for _, a := range args {
		b.WriteString(deskQuote(a) + " ")
	}
	b.WriteString("--resume " + sessionID)
	return b.String(), ""
}

func deskRelaunchCommand(reg *deskReg, configDir string, argv []string, exact bool) (string, bool, string) {
	if !deskTypedPath(reg.Cwd) {
		return "", false, "Working directory cannot be typed into a terminal safely; nothing was restarted"
	}
	args, kept := deskRelaunchArgs(argv, exact)
	command, problem := deskClaudeCommand(reg.SessionID, configDir, args)
	if problem != "" {
		return "", false, problem
	}
	return "cd " + deskQuote(reg.Cwd) + " && " + command, kept, ""
}
