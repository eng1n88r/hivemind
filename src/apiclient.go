package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"
)

// Client is the thin HTTP client for the hivemind API, shared by the worker
// daemon (agent.go) and the CLI (cli.go). Auth is a Bearer token.
type Client struct {
	base  string // e.g. http://server:7833
	token string
	hc    *http.Client // JSON calls (bounded timeout)
	sse   *http.Client // event stream (no timeout)
}

func newClient(base, token string) *Client {
	return &Client{
		base:  strings.TrimRight(base, "/"),
		token: token,
		hc:    &http.Client{Timeout: 30 * time.Second},
		sse:   &http.Client{},
	}
}

// apiError carries the HTTP status so callers can react (404 → re-register).
type apiError struct {
	Status int
	Msg    string
}

func (e *apiError) Error() string { return fmt.Sprintf("%s (http %d)", e.Msg, e.Status) }

// do performs a JSON request. in/out may be nil. A 204 leaves out untouched
// and returns errNoContent.
var errNoContent = fmt.Errorf("no content")

func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNoContent {
		return errNoContent
	}
	if resp.StatusCode >= 400 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return &apiError{Status: resp.StatusCode, Msg: strings.TrimSpace(string(msg))}
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}

// --- typed calls -----------------------------------------------------------

func (c *Client) Register(ctx context.Context, a Agent) (Agent, error) {
	var out Agent
	err := c.do(ctx, "POST", "/api/agents", a, &out)
	return out, err
}

// heartbeatReply is what the server sends back on every beat. It is the
// reliable control channel: SSE is the fast path, but a heartbeat gets through
// whenever the agent is alive at all.
type heartbeatReply struct {
	Cancel  []string       `json:"cancel"`
	Restart *restartReq    `json:"restart,omitempty"`
	Watch   []string       `json:"watch,omitempty"`
	Actions []moduleAction `json:"actions,omitempty"`
	Resend  []string       `json:"resend,omitempty"`
}

// restartReq is what the server wants a machine to do with itself.
type restartReq struct {
	Force     bool `json:"force,omitempty"`     // do not wait for tasks in flight
	Reinstall bool `json:"reinstall,omitempty"` // re-run the installer first
}

// what names the operation for logs and CLI output.
func (r restartReq) what() string {
	if r.Reinstall {
		return "reinstall"
	}
	return "restart"
}

func (c *Client) Heartbeat(ctx context.Context, agentID string, running []string, stats *HostStats) (heartbeatReply, error) {
	var out heartbeatReply
	err := c.do(ctx, "PUT", "/api/agents/"+agentID+"/heartbeat",
		map[string]any{"running_task_ids": running, "stats": stats}, &out)
	return out, err
}

func (c *Client) PushModule(ctx context.Context, agentID, module string, snapshot json.RawMessage) error {
	err := c.do(ctx, "PUT", "/api/agents/"+agentID+"/modules/"+module, snapshot, nil)
	if errors.Is(err, errNoContent) {
		return nil
	}
	return err
}

func (c *Client) ModuleActionResult(ctx context.Context, agentID, module, actionID string, res ModuleResult) error {
	err := c.do(ctx, "POST", "/api/agents/"+agentID+"/modules/"+module+"/actions/"+actionID+"/result", res, nil)
	if errors.Is(err, errNoContent) {
		return nil
	}
	return err
}

// RestartAgent asks one machine (id or name) to re-execute its daemon, first
// re-running the installer if req.Reinstall.
func (c *Client) RestartAgent(ctx context.Context, idOrName string, req restartReq) (Agent, error) {
	var out Agent
	path := "/api/agents/" + idOrName + "/restart"
	if req.Reinstall {
		path = "/api/agents/" + idOrName + "/reinstall"
	}
	err := c.do(ctx, "POST", path, req, &out)
	return out, err
}

// UpdateInfo reports the binary the server bundles for one platform. A 404
// means this server carries no binary for it — not an error worth retrying.
//
// A server older than this endpoint has no route for it, so its catch-all
// serves the dashboard and the decode fails on HTML. Say that plainly instead
// of leaking a JSON syntax error into the agent log every poll.
func (c *Client) UpdateInfo(ctx context.Context, goos, goarch string) (updateInfo, error) {
	var out updateInfo
	err := c.do(ctx, "GET", "/api/update/"+goos+"/"+goarch, nil, &out)
	if err != nil {
		var syntax *json.SyntaxError
		if errors.As(err, &syntax) {
			return updateInfo{}, fmt.Errorf("server has no /api/update — upgrade the server first")
		}
		return updateInfo{}, err
	}
	if out.SHA256 == "" {
		return updateInfo{}, fmt.Errorf("server advertised no checksum for %s/%s", goos, goarch)
	}
	return out, nil
}

// BroadcastUpdate asks every online agent to check for a new binary now,
// instead of waiting for its next poll. Returns how many were online.
func (c *Client) BroadcastUpdate(ctx context.Context) (int, error) {
	var out struct {
		Notified int `json:"notified"`
	}
	err := c.do(ctx, "POST", "/api/update", nil, &out) // no body: it is a signal, not data
	return out.Notified, err
}

// Download streams a binary from the server (no JSON, no 30s cap — these are
// tens of megabytes over the LAN).
func (c *Client) Download(ctx context.Context, path string, w io.Writer) (int64, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", c.base+path, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := c.sse.Do(req) // the untimed client: a big body, not a stream
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return 0, &apiError{Status: resp.StatusCode, Msg: strings.TrimSpace(string(msg))}
	}
	return io.Copy(w, resp.Body)
}

func (c *Client) ListAgents(ctx context.Context) ([]Agent, error) {
	var out []Agent
	err := c.do(ctx, "GET", "/api/agents", nil, &out)
	return out, err
}

// Claim asks for the next matching queued task; returns nil when none.
func (c *Client) Claim(ctx context.Context, agentID string) (*Task, error) {
	var out Task
	err := c.do(ctx, "POST", "/api/claim", map[string]string{"agent_id": agentID}, &out)
	if err == errNoContent {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) StartTask(ctx context.Context, taskID, agentID string) error {
	return c.do(ctx, "POST", "/api/tasks/"+taskID+"/start",
		map[string]string{"agent_id": agentID}, nil)
}

func (c *Client) AppendOutput(ctx context.Context, taskID string, seq int64, chunk string) error {
	return c.do(ctx, "POST", "/api/tasks/"+taskID+"/output",
		map[string]any{"seq": seq, "chunk": chunk}, nil)
}

func (c *Client) CompleteTask(ctx context.Context, taskID, agentID, status string, exitCode *int, resultText, errMsg string) error {
	return c.do(ctx, "POST", "/api/tasks/"+taskID+"/complete", map[string]any{
		"agent_id": agentID, "status": status, "exit_code": exitCode,
		"result_text": resultText, "error": errMsg,
	}, nil)
}

type submitRequest struct {
	RunAt          int64    `json:"run_at,omitempty"`
	ExpiresAt      int64    `json:"expires_at,omitempty"`
	Prompt         string   `json:"prompt"`
	Runner         string   `json:"runner,omitempty"`
	TargetName     string   `json:"target_name,omitempty"`
	TargetAccount  string   `json:"target_account,omitempty"`
	TargetTags     []string `json:"target_tags,omitempty"`
	Workdir        string   `json:"workdir,omitempty"`
	Model          string   `json:"model,omitempty"`
	PermissionMode string   `json:"permission_mode,omitempty"`
	TimeoutSec     int      `json:"timeout_sec,omitempty"`
	SubmittedBy    string   `json:"submitted_by,omitempty"`
}

func (c *Client) Submit(ctx context.Context, req submitRequest) (Task, error) {
	var out Task
	err := c.do(ctx, "POST", "/api/tasks", req, &out)
	return out, err
}

func (c *Client) ListTasks(ctx context.Context, status, agent string, limit int) ([]Task, error) {
	q := fmt.Sprintf("/api/tasks?status=%s&agent=%s&limit=%d", status, agent, limit)
	var out []Task
	err := c.do(ctx, "GET", q, nil, &out)
	return out, err
}

func (c *Client) GetTask(ctx context.Context, id string) (Task, error) {
	var out Task
	err := c.do(ctx, "GET", "/api/tasks/"+id, nil, &out)
	return out, err
}

func (c *Client) GetOutput(ctx context.Context, id string, after int64) ([]OutputChunk, int64, error) {
	var out struct {
		Chunks []OutputChunk `json:"chunks"`
		Next   int64         `json:"next"`
	}
	err := c.do(ctx, "GET", fmt.Sprintf("/api/tasks/%s/output?after=%d", id, after), nil, &out)
	return out.Chunks, out.Next, err
}

func (c *Client) Cancel(ctx context.Context, id string) (Task, error) {
	var out Task
	err := c.do(ctx, "POST", "/api/tasks/"+id+"/cancel", nil, &out)
	return out, err
}

// --- SSE -------------------------------------------------------------------

// Events opens the SSE stream and invokes handler for each event until the
// stream breaks or ctx is done.
func (c *Client) Events(ctx context.Context, handler func(Event)) error {
	req, err := http.NewRequestWithContext(ctx, "GET", c.base+"/api/events", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "text/event-stream")
	resp, err := c.sse.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return &apiError{Status: resp.StatusCode, Msg: "events stream refused"}
	}

	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	for sc.Scan() {
		line := sc.Text()
		data, ok := strings.CutPrefix(line, "data: ")
		if !ok {
			continue // comments, blank separators
		}
		var ev Event
		if json.Unmarshal([]byte(data), &ev) != nil {
			continue
		}
		handler(ev)
	}
	return sc.Err()
}

// EventsLoop keeps the SSE stream connected, reconnecting with capped backoff.
func (c *Client) EventsLoop(ctx context.Context, handler func(Event)) {
	backoff := time.Second
	for {
		err := c.Events(ctx, handler)
		if ctx.Err() != nil {
			return
		}
		log.Printf("events stream lost (%v), reconnecting in %s", err, backoff)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
}

// --- schedules -------------------------------------------------------------

func (c *Client) CreateSchedule(ctx context.Context, sc Schedule) (Schedule, error) {
	var out Schedule
	err := c.do(ctx, "POST", "/api/schedules", sc, &out)
	return out, err
}

func (c *Client) ListSchedules(ctx context.Context) ([]Schedule, error) {
	var out []Schedule
	err := c.do(ctx, "GET", "/api/schedules", nil, &out)
	return out, err
}

func (c *Client) DeleteSchedule(ctx context.Context, idOrName string) error {
	err := c.do(ctx, "DELETE", "/api/schedules/"+idOrName, nil, nil)
	if errors.Is(err, errNoContent) {
		return nil
	}
	return err
}

// PatchSchedule pauses, resumes, or runs a schedule now.
func (c *Client) PatchSchedule(ctx context.Context, idOrName string, enabled *bool, runNow bool) (Schedule, error) {
	var out Schedule
	body := map[string]any{"run_now": runNow}
	if enabled != nil {
		body["enabled"] = *enabled
	}
	err := c.do(ctx, "PATCH", "/api/schedules/"+idOrName, body, &out)
	return out, err
}
