//go:build !windows

package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeClaude writes an executable shell script standing in for the claude CLI.
func fakeClaude(t *testing.T, script string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

type postCollector struct {
	mu     sync.Mutex
	chunks []string
}

func (p *postCollector) post(seq int64, chunk string) error {
	p.mu.Lock()
	p.chunks = append(p.chunks, chunk)
	p.mu.Unlock()
	return nil
}

func (p *postCollector) all() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return strings.Join(p.chunks, "")
}

func runFake(t *testing.T, script string, task Task, cfg AgentConfig) (runOutcome, *postCollector) {
	t.Helper()
	cfg.ClaudeBin = fakeClaude(t, script)
	if cfg.Workdir == "" {
		cfg.Workdir = t.TempDir()
	}
	if task.TimeoutSec == 0 {
		task.TimeoutSec = 30
	}
	var cancelled atomic.Bool
	pc := &postCollector{}
	out := executeTask(context.Background(), &cancelled, cfg, task, pc.post)
	return out, pc
}

func TestRunnerSuccess(t *testing.T) {
	script := `prompt=$(cat)
echo "{\"type\":\"system\",\"subtype\":\"init\"}"
echo "{\"type\":\"assistant\",\"message\":{\"content\":[{\"type\":\"text\",\"text\":\"thinking\"}]}}"
echo "{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":false,\"result\":\"echo: $prompt\"}"
`
	out, pc := runFake(t, script, Task{Prompt: "hello world"}, AgentConfig{})
	if out.Status != statusSucceeded {
		t.Fatalf("status=%s err=%q", out.Status, out.ErrMsg)
	}
	if out.ResultText != "echo: hello world" {
		t.Errorf("result text: %q (prompt should arrive via stdin)", out.ResultText)
	}
	if out.ExitCode == nil || *out.ExitCode != 0 {
		t.Errorf("exit code: %v", out.ExitCode)
	}
	if !strings.Contains(pc.all(), `"thinking"`) {
		t.Errorf("streamed output missing assistant line: %q", pc.all())
	}
}

func TestRunnerClaudeError(t *testing.T) {
	script := `cat > /dev/null
echo "{\"type\":\"result\",\"subtype\":\"error_during_execution\",\"is_error\":true,\"result\":\"it broke\"}"
`
	out, _ := runFake(t, script, Task{Prompt: "x"}, AgentConfig{})
	if out.Status != statusFailed {
		t.Fatalf("status=%s, want failed", out.Status)
	}
	if !strings.Contains(out.ErrMsg, "error_during_execution") {
		t.Errorf("error message: %q", out.ErrMsg)
	}
	if out.ResultText != "it broke" {
		t.Errorf("result text: %q", out.ResultText)
	}
}

func TestRunnerNonZeroExit(t *testing.T) {
	script := `cat > /dev/null
echo garbage-not-json
exit 3
`
	out, _ := runFake(t, script, Task{Prompt: "x"}, AgentConfig{})
	if out.Status != statusFailed {
		t.Fatalf("status=%s, want failed", out.Status)
	}
	if out.ExitCode == nil || *out.ExitCode != 3 {
		t.Errorf("exit code: %v, want 3", out.ExitCode)
	}
}

func TestRunnerTimeout(t *testing.T) {
	script := `cat > /dev/null
exec sleep 30
`
	start := time.Now()
	out, _ := runFake(t, script, Task{Prompt: "x", TimeoutSec: 1}, AgentConfig{})
	if out.Status != statusTimeout {
		t.Fatalf("status=%s, want timeout", out.Status)
	}
	if elapsed := time.Since(start); elapsed > 15*time.Second {
		t.Errorf("timeout took %s", elapsed)
	}
}

func TestRunnerCancelled(t *testing.T) {
	script := `cat > /dev/null
exec sleep 30
`
	cfg := AgentConfig{ClaudeBin: fakeClaude(t, script), Workdir: t.TempDir()}
	var cancelled atomic.Bool
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(300 * time.Millisecond)
		cancelled.Store(true)
		cancel()
	}()
	out := executeTask(ctx, &cancelled, cfg, Task{Prompt: "x", TimeoutSec: 30},
		func(int64, string) error { return nil })
	if out.Status != statusCancelled {
		t.Fatalf("status=%s, want cancelled", out.Status)
	}
}

func TestRunnerStderrCaptured(t *testing.T) {
	script := `cat > /dev/null
echo "boom" >&2
echo "{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":false,\"result\":\"ok\"}"
`
	out, pc := runFake(t, script, Task{Prompt: "x"}, AgentConfig{})
	if out.Status != statusSucceeded {
		t.Fatalf("status=%s", out.Status)
	}
	if !strings.Contains(pc.all(), "stderr: boom") {
		t.Errorf("stderr not folded into output: %q", pc.all())
	}
}

func TestRunnerDangerousGate(t *testing.T) {
	out, _ := runFake(t, "cat > /dev/null\n", Task{Prompt: "x", PermissionMode: "bypassPermissions"}, AgentConfig{})
	if out.Status != statusFailed || !strings.Contains(out.ErrMsg, "HIVEMIND_ALLOW_DANGEROUS") {
		t.Fatalf("bypassPermissions without the gate: %+v", out)
	}

	// With the gate open the flag is passed through.
	script := `cat > /dev/null
case "$*" in
  *--dangerously-skip-permissions*) echo "{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":false,\"result\":\"dangerous\"}";;
  *) echo "{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":true,\"result\":\"flag missing\"}";;
esac
`
	out, _ = runFake(t, script, Task{Prompt: "x", PermissionMode: "bypassPermissions"}, AgentConfig{AllowDangerous: true})
	if out.Status != statusSucceeded || out.ResultText != "dangerous" {
		t.Fatalf("bypassPermissions with the gate: %+v", out)
	}
}

func TestRunnerMissingWorkdir(t *testing.T) {
	out, _ := runFake(t, "true\n", Task{Prompt: "x", Workdir: "/does/not/exist"}, AgentConfig{})
	if out.Status != statusFailed || !strings.Contains(out.ErrMsg, "workdir") {
		t.Fatalf("missing workdir: %+v", out)
	}
}

func TestRunnerConfigDirEnv(t *testing.T) {
	script := `cat > /dev/null
echo "{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":false,\"result\":\"cfg=$CLAUDE_CONFIG_DIR\"}"
`
	out, _ := runFake(t, script, Task{Prompt: "x"}, AgentConfig{ConfigDir: "/tmp/claude-work"})
	if out.ResultText != "cfg=/tmp/claude-work" {
		t.Errorf("CLAUDE_CONFIG_DIR not passed: %q", out.ResultText)
	}
}

func TestOutputSinkRetryKeepsSeq(t *testing.T) {
	failNext := true
	var got []struct {
		seq   int64
		chunk string
	}
	sink := newOutputSink(func(seq int64, chunk string) error {
		if failNext {
			failNext = false
			return context.DeadlineExceeded
		}
		got = append(got, struct {
			seq   int64
			chunk string
		}{seq, chunk})
		return nil
	})
	sink.write("a\n")
	sink.flush() // fails — buffer kept
	sink.write("b\n")
	sink.flush() // succeeds with both lines under seq 1
	sink.write("c\n")
	sink.flush()
	if len(got) != 2 || got[0].seq != 1 || got[0].chunk != "a\nb\n" || got[1].seq != 2 || got[1].chunk != "c\n" {
		t.Fatalf("unexpected posts: %+v", got)
	}
}

func TestShellRunnerSuccess(t *testing.T) {
	var cancelled atomic.Bool
	pc := &postCollector{}
	out := executeTask(context.Background(), &cancelled, AgentConfig{Workdir: t.TempDir()},
		Task{Prompt: "echo hello from the shell; echo oops >&2", Runner: "shell", TimeoutSec: 30}, pc.post)
	if out.Status != statusSucceeded {
		t.Fatalf("status=%s err=%q", out.Status, out.ErrMsg)
	}
	if out.ResultText != "hello from the shell" {
		t.Errorf("result: %q", out.ResultText)
	}
	if !strings.Contains(pc.all(), "stderr: oops") {
		t.Errorf("stderr not captured: %q", pc.all())
	}
}

func TestShellRunnerFailure(t *testing.T) {
	var cancelled atomic.Bool
	out := executeTask(context.Background(), &cancelled, AgentConfig{Workdir: t.TempDir()},
		Task{Prompt: "exit 7", Runner: "shell", TimeoutSec: 30},
		func(int64, string) error { return nil })
	if out.Status != statusFailed || out.ExitCode == nil || *out.ExitCode != 7 {
		t.Fatalf("shell failure: %+v", out)
	}
}

func TestShellRunnerTimeout(t *testing.T) {
	var cancelled atomic.Bool
	out := executeTask(context.Background(), &cancelled, AgentConfig{Workdir: t.TempDir()},
		Task{Prompt: "exec sleep 30", Runner: "shell", TimeoutSec: 1},
		func(int64, string) error { return nil })
	if out.Status != statusTimeout {
		t.Fatalf("status=%s, want timeout", out.Status)
	}
}

func TestDetectRunners(t *testing.T) {
	// A bogus claude bin → shell only.
	got := detectRunners(AgentConfig{ClaudeBin: "/no/such/claude"})
	if len(got) != 1 || got[0] != runnerShell {
		t.Errorf("without claude: %v", got)
	}
	// A resolvable bin → shell + claude.
	got = detectRunners(AgentConfig{ClaudeBin: fakeClaude(t, "true\n")})
	if len(got) != 2 || got[1] != runnerClaude {
		t.Errorf("with claude: %v", got)
	}
	// Explicit override wins.
	got = detectRunners(AgentConfig{Runners: []string{"shell"}, ClaudeBin: fakeClaude(t, "true\n")})
	if len(got) != 1 || got[0] != runnerShell {
		t.Errorf("override: %v", got)
	}
}

func TestPrettyStreamLine(t *testing.T) {
	if _, ok := prettyStreamLine(`{"type":"system","subtype":"init"}`); ok {
		t.Error("system lines should be hidden")
	}
	line, ok := prettyStreamLine(`{"type":"assistant","message":{"content":[{"type":"text","text":"hi"},{"type":"tool_use","name":"Bash"}]}}`)
	if !ok || line != "hi\n[tool: Bash]" {
		t.Errorf("assistant line: %q ok=%v", line, ok)
	}
	line, ok = prettyStreamLine(`{"type":"result","subtype":"success","is_error":false,"result":"done"}`)
	if !ok || !strings.Contains(line, "done") {
		t.Errorf("result line: %q", line)
	}
	if line, ok := prettyStreamLine("not json at all"); !ok || line != "not json at all" {
		t.Errorf("raw passthrough: %q ok=%v", line, ok)
	}
}
