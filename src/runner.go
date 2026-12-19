package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	outputFlushInterval = 2 * time.Second
	outputFlushBytes    = 64 << 10
	scanBufMax          = 4 << 20 // stream-json lines can carry large tool results
	shellResultTail     = 4 << 10 // shell tasks: keep this much output as result_text
)

// runOutcome is what an executor reports back to the server.
type runOutcome struct {
	Status     string // succeeded|failed|timeout|cancelled
	ExitCode   *int
	ResultText string
	ErrMsg     string
}

// streamMessage is the subset of claude's --output-format stream-json we parse:
// the final "result" message carrying the answer and error flag.
type streamMessage struct {
	Type    string `json:"type"`
	Subtype string `json:"subtype"`
	IsError bool   `json:"is_error"`
	Result  string `json:"result"`
}

// executeTask runs one claimed task with the executor its runner field names.
// ctx is the agent's control context (shutdown or cancel request ends the
// child); cancelled tells a user cancel apart from an agent shutdown.
func executeTask(ctx context.Context, cancelled *atomic.Bool, cfg AgentConfig, t Task, post func(seq int64, chunk string) error) runOutcome {
	switch t.Runner {
	case runnerShell:
		return executeShell(ctx, cancelled, cfg, t, post)
	default:
		return executeClaude(ctx, cancelled, cfg, t, post)
	}
}

func failOutcome(msg string) runOutcome { return runOutcome{Status: statusFailed, ErrMsg: msg} }

// resolveWorkdir picks the task's dir, the agent default, then $HOME.
func resolveWorkdir(cfg AgentConfig, t Task) (string, error) {
	workdir := t.Workdir
	if workdir == "" {
		workdir = cfg.Workdir
	}
	if workdir == "" {
		workdir, _ = os.UserHomeDir()
	}
	if st, err := os.Stat(workdir); err != nil || !st.IsDir() {
		return "", fmt.Errorf("workdir does not exist: %s", workdir)
	}
	return workdir, nil
}

// classify translates how the process ended into a task status. Precedence:
// user cancel > timeout > agent shutdown > the executor's own verdict.
func classify(ctx, runCtx context.Context, cancelled *atomic.Bool, timeout time.Duration, verdict runOutcome) runOutcome {
	switch {
	case cancelled.Load():
		verdict.Status = statusCancelled
		verdict.ErrMsg = "cancelled by user"
	case runCtx.Err() == context.DeadlineExceeded && ctx.Err() == nil:
		verdict.Status = statusTimeout
		verdict.ErrMsg = fmt.Sprintf("timed out after %s", timeout)
	case ctx.Err() != nil:
		verdict.Status = statusFailed
		verdict.ErrMsg = "agent shutting down"
	}
	return verdict
}

// streamProcess starts cmd and pumps stdout lines through onStdout and into
// sink, stderr lines into sink prefixed "stderr: ", flushing periodically.
// Returns cmd.Wait's error (nil on exit 0); the caller reads the exit code.
func streamProcess(cmd *exec.Cmd, sink *outputSink, onStdout func(line string)) error {
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("stdout pipe: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return fmt.Errorf("stderr pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start: %w", err)
	}

	stopFlush := make(chan struct{})
	var flushWG sync.WaitGroup
	flushWG.Add(1)
	go func() {
		defer flushWG.Done()
		ticker := time.NewTicker(outputFlushInterval)
		defer ticker.Stop()
		for {
			select {
			case <-stopFlush:
				return
			case <-ticker.C:
				sink.flush()
			}
		}
	}()

	var pipeWG sync.WaitGroup
	pipeWG.Add(2)
	go func() {
		defer pipeWG.Done()
		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 64<<10), scanBufMax)
		for sc.Scan() {
			line := sc.Text()
			sink.write(line + "\n")
			if onStdout != nil {
				onStdout(line)
			}
		}
	}()
	go func() {
		defer pipeWG.Done()
		sc := bufio.NewScanner(stderr)
		sc.Buffer(make([]byte, 64<<10), scanBufMax)
		for sc.Scan() {
			sink.write("stderr: " + sc.Text() + "\n")
		}
	}()

	pipeWG.Wait()
	waitErr := cmd.Wait()
	close(stopFlush)
	flushWG.Wait()
	sink.flush()
	return waitErr
}

// --- claude executor --------------------------------------------------------

// findClaude resolves the claude CLI to an absolute path, or "" when absent:
// HIVEMIND_CLAUDE_BIN if set (no fallback — a configured path that is missing
// is an error, not a reason to guess), then PATH, then the standard install
// locations. The fallback list matters because service managers (systemd,
// launchd, Scheduled Tasks) start the daemon with a minimal PATH that misses
// ~/.local/bin — where claude's installer puts it.
func findClaude(cfg AgentConfig) string {
	if cfg.ClaudeBin != "" {
		if p, err := exec.LookPath(cfg.ClaudeBin); err == nil {
			return p
		}
		return ""
	}
	if p, err := exec.LookPath("claude"); err == nil {
		return p
	}
	home, _ := os.UserHomeDir()
	for _, c := range []string{
		filepath.Join(home, ".local", "bin", "claude"),
		filepath.Join(home, ".claude", "local", "claude"),
		"/usr/local/bin/claude",
		"/opt/homebrew/bin/claude",
	} {
		if p, err := exec.LookPath(c); err == nil {
			return p
		}
	}
	return ""
}

func executeClaude(ctx context.Context, cancelled *atomic.Bool, cfg AgentConfig, t Task, post func(seq int64, chunk string) error) runOutcome {
	path := findClaude(cfg)
	if path == "" {
		return failOutcome("claude binary not found: set HIVEMIND_CLAUDE_BIN")
	}
	workdir, err := resolveWorkdir(cfg, t)
	if err != nil {
		return failOutcome(err.Error())
	}

	args := []string{"-p", "--output-format", "stream-json", "--verbose"}
	if t.Model != "" {
		args = append(args, "--model", t.Model)
	}
	switch t.PermissionMode {
	case "bypassPermissions":
		if !cfg.AllowDangerous {
			return failOutcome("task wants bypassPermissions but this agent runs without HIVEMIND_ALLOW_DANGEROUS=1")
		}
		args = append(args, "--dangerously-skip-permissions")
	case "":
		args = append(args, "--permission-mode", "acceptEdits")
	default:
		args = append(args, "--permission-mode", t.PermissionMode)
	}

	timeout := time.Duration(t.TimeoutSec) * time.Second
	runCtx, cancelTimeout := context.WithTimeout(ctx, timeout)
	defer cancelTimeout()

	cmd := exec.CommandContext(runCtx, path, args...)
	cmd.Dir = workdir
	// The prompt goes over stdin: no ARG_MAX limits, no shell quoting issues.
	cmd.Stdin = strings.NewReader(t.Prompt)
	cmd.Env = os.Environ()
	if cfg.ConfigDir != "" {
		cmd.Env = append(cmd.Env, "CLAUDE_CONFIG_DIR="+cfg.ConfigDir)
	}
	cmd.WaitDelay = 10 * time.Second // after kill, give pipes a moment to drain

	var mu sync.Mutex
	var result *streamMessage
	waitErr := streamProcess(cmd, newOutputSink(post), func(line string) {
		var msg streamMessage
		if json.Unmarshal([]byte(line), &msg) == nil && msg.Type == "result" {
			mu.Lock()
			m := msg
			result = &m
			mu.Unlock()
		}
	})
	if cmd.ProcessState == nil {
		return failOutcome("claude: " + waitErr.Error()) // never started
	}

	exit := cmd.ProcessState.ExitCode()
	out := runOutcome{ExitCode: &exit}
	switch {
	case waitErr == nil && result != nil && !result.IsError:
		out.Status = statusSucceeded
		out.ResultText = result.Result
	default:
		out.Status = statusFailed
		if result != nil {
			out.ResultText = result.Result
			out.ErrMsg = "claude reported an error (" + result.Subtype + ")"
		} else if waitErr != nil {
			out.ErrMsg = "claude exited: " + waitErr.Error()
		} else {
			out.ErrMsg = "claude produced no result message"
		}
	}
	return classify(ctx, runCtx, cancelled, timeout, out)
}

// --- shell executor ---------------------------------------------------------

// executeShell runs the prompt as a plain shell command — the hive without
// claude. result_text is the tail of stdout; success is exit 0.
func executeShell(ctx context.Context, cancelled *atomic.Bool, cfg AgentConfig, t Task, post func(seq int64, chunk string) error) runOutcome {
	workdir, err := resolveWorkdir(cfg, t)
	if err != nil {
		return failOutcome(err.Error())
	}

	timeout := time.Duration(t.TimeoutSec) * time.Second
	runCtx, cancelTimeout := context.WithTimeout(ctx, timeout)
	defer cancelTimeout()

	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		script, cleanup, err := writeBatchScript(t.Prompt)
		if err != nil {
			return failOutcome(err.Error())
		}
		defer cleanup()
		cmd = exec.CommandContext(runCtx, "cmd", "/C", script)
	} else {
		cmd = exec.CommandContext(runCtx, "sh", "-c", t.Prompt)
	}
	cmd.Dir = workdir
	cmd.Env = os.Environ()
	cmd.WaitDelay = 10 * time.Second

	var mu sync.Mutex
	var tail strings.Builder
	waitErr := streamProcess(cmd, newOutputSink(post), func(line string) {
		mu.Lock()
		tail.WriteString(line + "\n")
		if tail.Len() > 2*shellResultTail {
			s := tail.String()
			tail.Reset()
			tail.WriteString(s[len(s)-shellResultTail:])
		}
		mu.Unlock()
	})
	if cmd.ProcessState == nil {
		return failOutcome("shell: " + waitErr.Error())
	}

	exit := cmd.ProcessState.ExitCode()
	result := tail.String()
	if len(result) > shellResultTail {
		result = "…" + result[len(result)-shellResultTail:]
	}
	out := runOutcome{ExitCode: &exit, ResultText: strings.TrimRight(result, "\n")}
	if waitErr == nil {
		out.Status = statusSucceeded
	} else {
		out.Status = statusFailed
		out.ErrMsg = "command exited: " + waitErr.Error()
	}
	return classify(ctx, runCtx, cancelled, timeout, out)
}

// writeBatchScript stages the prompt as a temp .cmd file, the Windows
// equivalent of what `sh -c` gets: the prompt verbatim. On a `cmd /C` command
// line it would arrive mangled — Go escapes quotes as \" and cmd passes that
// through, and everything after the first newline is dropped. Batch needs
// @echo off (or it echoes each command into the output) and CRLF.
func writeBatchScript(prompt string) (string, func(), error) {
	f, err := os.CreateTemp("", "hivemind-*.cmd")
	if err != nil {
		return "", nil, fmt.Errorf("shell: create script: %w", err)
	}
	cleanup := func() { _ = os.Remove(f.Name()) }
	body := strings.ReplaceAll(strings.ReplaceAll(prompt, "\r\n", "\n"), "\n", "\r\n")
	if _, err := f.WriteString("@echo off\r\n" + body + "\r\n"); err != nil {
		_ = f.Close()
		cleanup()
		return "", nil, fmt.Errorf("shell: write script: %w", err)
	}
	if err := f.Close(); err != nil {
		cleanup()
		return "", nil, fmt.Errorf("shell: write script: %w", err)
	}
	return f.Name(), cleanup, nil
}

// outputSink batches output lines and posts them as sequenced chunks. A failed
// post keeps the buffer so the same seq is retried with more data on the next
// flush — the server's INSERT OR IGNORE makes duplicate delivery harmless.
type outputSink struct {
	mu   sync.Mutex
	buf  strings.Builder
	seq  int64
	post func(seq int64, chunk string) error
}

func newOutputSink(post func(seq int64, chunk string) error) *outputSink {
	return &outputSink{post: post}
}

func (o *outputSink) write(s string) {
	o.mu.Lock()
	o.buf.WriteString(s)
	full := o.buf.Len() >= outputFlushBytes
	o.mu.Unlock()
	if full {
		o.flush()
	}
}

func (o *outputSink) flush() {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.buf.Len() == 0 {
		return
	}
	if err := o.post(o.seq+1, o.buf.String()); err != nil {
		return // keep buffer; retried on the next flush
	}
	o.seq++
	o.buf.Reset()
}

// probeClaudeVersion best-effort reads `claude --version` for agent metadata.
// path is a resolved binary (findClaude); "" reports no version.
func probeClaudeVersion(path string) string {
	if path == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, "--version").Output()
	if err != nil {
		return ""
	}
	// First line only, bounded — this lands in agent metadata shown on cards.
	v, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	if len(v) > 80 {
		v = v[:80]
	}
	return v
}

// prettyStreamLine renders one output line for humans: claude stream-json
// assistant text and results stand out, tool chatter is summarized, and
// anything that isn't stream-json (e.g. shell-runner output) passes through
// raw. Used by `hivemind watch`.
func prettyStreamLine(line string) (string, bool) {
	line = strings.TrimSpace(line)
	if line == "" {
		return "", false
	}
	if strings.HasPrefix(line, "stderr: ") {
		return line, true
	}
	var msg struct {
		Type    string `json:"type"`
		Subtype string `json:"subtype"`
		IsError bool   `json:"is_error"`
		Result  string `json:"result"`
		Message struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
				Name string `json:"name"`
			} `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal([]byte(line), &msg) != nil {
		return line, true
	}
	switch msg.Type {
	case "system":
		return "", false
	case "assistant":
		var parts []string
		for _, c := range msg.Message.Content {
			switch c.Type {
			case "text":
				if strings.TrimSpace(c.Text) != "" {
					parts = append(parts, c.Text)
				}
			case "tool_use":
				parts = append(parts, "[tool: "+c.Name+"]")
			}
		}
		if len(parts) == 0 {
			return "", false
		}
		return strings.Join(parts, "\n"), true
	case "user":
		return "", false // tool results echoed back — noise for a live tail
	case "result":
		status := "result"
		if msg.IsError {
			status = "error (" + msg.Subtype + ")"
		}
		return fmt.Sprintf("── %s ──\n%s", status, msg.Result), true
	}
	return line, true
}
