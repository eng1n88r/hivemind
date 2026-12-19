package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// newTestServer spins the full real stack — store in a temp dir, real routes
// and middleware — behind httptest, mirroring how stash tests itself.
func newTestServer(t *testing.T) (*App, *httptest.Server, *Client) {
	t.Helper()
	cfg := ServerConfig{DataDir: t.TempDir(), Token: "testtoken", MaxTaskAgeDays: 30, MaxOutputMB: 10}
	store, err := NewStore(cfg)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	app := newApp(cfg, store)
	srv := httptest.NewServer(app.routes())
	t.Cleanup(func() { srv.Close(); store.Close() })
	return app, srv, newClient(srv.URL, "testtoken")
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestAuthRequired(t *testing.T) {
	_, srv, _ := newTestServer(t)

	for _, path := range []string{"/api/agents", "/api/tasks", "/api/events"} {
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s without auth: %d, want 401", path, resp.StatusCode)
		}
	}

	// Health stays open for container probes.
	resp, _ := http.Get(srv.URL + "/api/health")
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("/api/health: %d, want 200", resp.StatusCode)
	}

	// Wrong bearer token.
	bad := newClient(srv.URL, "wrong")
	if _, err := bad.ListAgents(context.Background()); err == nil {
		t.Error("wrong token accepted")
	}
}

func TestLoginCookieFlow(t *testing.T) {
	_, srv, _ := newTestServer(t)

	resp, err := http.Post(srv.URL+"/api/login", "application/json",
		strings.NewReader(`{"token":"testtoken"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login: %d", resp.StatusCode)
	}
	cookies := resp.Cookies()
	if len(cookies) != 1 {
		t.Fatalf("expected session cookie, got %+v", cookies)
	}

	req, _ := http.NewRequest("GET", srv.URL+"/api/agents", nil)
	req.AddCookie(cookies[0])
	resp2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Errorf("cookie-authed API call: %d", resp2.StatusCode)
	}

	// Bad login is rejected.
	resp3, _ := http.Post(srv.URL+"/api/login", "application/json",
		strings.NewReader(`{"token":"nope"}`))
	resp3.Body.Close()
	if resp3.StatusCode != http.StatusUnauthorized {
		t.Errorf("bad login: %d, want 401", resp3.StatusCode)
	}
}

func TestFullLifecycleOverHTTP(t *testing.T) {
	_, _, c := newTestServer(t)
	ctx := context.Background()

	// Collect SSE events from the start.
	var mu sync.Mutex
	var events []Event
	seen := func(typ string) func() bool {
		return func() bool {
			mu.Lock()
			defer mu.Unlock()
			for _, ev := range events {
				if ev.Type == typ {
					return true
				}
			}
			return false
		}
	}
	sseCtx, stopSSE := context.WithCancel(ctx)
	defer stopSSE()
	go c.Events(sseCtx, func(ev Event) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	})
	time.Sleep(50 * time.Millisecond) // let the stream open

	ag, err := c.Register(ctx, Agent{Name: "worker", Hostname: "w.local", OS: "linux", Arch: "arm64", Tags: []string{"pi"}, Runners: []string{"shell", "claude"}})
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	if ag.ID == "" || !ag.Online {
		t.Fatalf("unexpected agent: %+v", ag)
	}

	task, err := c.Submit(ctx, submitRequest{Prompt: "uptime please", TargetName: "worker", SubmittedBy: "test"})
	if err != nil {
		t.Fatalf("submit: %v", err)
	}

	got, err := c.Claim(ctx, ag.ID)
	if err != nil || got == nil || got.ID != task.ID {
		t.Fatalf("claim: %+v err=%v", got, err)
	}
	if again, _ := c.Claim(ctx, ag.ID); again != nil {
		t.Fatalf("second claim should 204, got %+v", again)
	}

	if err := c.StartTask(ctx, task.ID, ag.ID); err != nil {
		t.Fatalf("start: %v", err)
	}
	if err := c.AppendOutput(ctx, task.ID, 1, "line one\n"); err != nil {
		t.Fatalf("append: %v", err)
	}
	exit := 0
	if err := c.CompleteTask(ctx, task.ID, ag.ID, statusSucceeded, &exit, "up 3 days", ""); err != nil {
		t.Fatalf("complete: %v", err)
	}

	final, err := c.GetTask(ctx, task.ID[:8]) // prefix lookup over HTTP
	if err != nil || final.Status != statusSucceeded || final.ResultText != "up 3 days" {
		t.Fatalf("final task: %+v err=%v", final, err)
	}
	chunks, next, err := c.GetOutput(ctx, task.ID, 0)
	if err != nil || len(chunks) != 1 || next != 1 {
		t.Fatalf("output: %+v next=%d err=%v", chunks, next, err)
	}

	for _, typ := range []string{evAgentRegistered, evTaskQueued, evTaskClaimed, evTaskRunning, evTaskOutput, evTaskDone} {
		waitFor(t, "SSE event "+typ, seen(typ))
	}

	// Heartbeat keeps working and reports nothing to cancel.
	beat, err := c.Heartbeat(ctx, ag.ID, nil, nil)
	if err != nil || len(beat.Cancel) != 0 || beat.Restart != nil {
		t.Fatalf("heartbeat: %+v %v", beat, err)
	}
	// Unknown agent heartbeats get 404 so the daemon re-registers.
	_, err = c.Heartbeat(ctx, strings.Repeat("f", 32), nil, nil)
	if ae, ok := err.(*apiError); !ok || ae.Status != 404 {
		t.Fatalf("unknown-agent heartbeat: %v", err)
	}
}

func TestTargetedRoutingOverHTTP(t *testing.T) {
	_, _, c := newTestServer(t)
	ctx := context.Background()

	a, _ := c.Register(ctx, Agent{Name: "agent-a", Runners: []string{"shell", "claude"}})
	b, _ := c.Register(ctx, Agent{Name: "agent-b", Runners: []string{"shell", "claude"}})

	task, err := c.Submit(ctx, submitRequest{Prompt: "for b only", TargetName: "agent-b"})
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	if got, _ := c.Claim(ctx, a.ID); got != nil {
		t.Fatalf("agent-a claimed a task targeted at agent-b")
	}
	got, err := c.Claim(ctx, b.ID)
	if err != nil || got == nil || got.ID != task.ID {
		t.Fatalf("agent-b claim: %+v err=%v", got, err)
	}

	// Submitting to a nonexistent agent 404s.
	_, err = c.Submit(ctx, submitRequest{Prompt: "x", TargetName: "ghost"})
	if ae, ok := err.(*apiError); !ok || ae.Status != 404 {
		t.Fatalf("submit to ghost: %v", err)
	}
}

func TestCancelDeliveredViaHeartbeat(t *testing.T) {
	_, _, c := newTestServer(t)
	ctx := context.Background()

	ag, _ := c.Register(ctx, Agent{Name: "worker", Runners: []string{"shell", "claude"}})
	task, _ := c.Submit(ctx, submitRequest{Prompt: "long job"})
	claimed, _ := c.Claim(ctx, ag.ID)
	_ = c.StartTask(ctx, claimed.ID, ag.ID)

	if _, err := c.Cancel(ctx, task.ID); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	beat, err := c.Heartbeat(ctx, ag.ID, []string{task.ID}, nil)
	if err != nil || len(beat.Cancel) != 1 || beat.Cancel[0] != task.ID {
		t.Fatalf("heartbeat cancel delivery: %+v err=%v", beat, err)
	}

	// The agent acknowledges by completing as cancelled.
	if err := c.CompleteTask(ctx, task.ID, ag.ID, statusCancelled, nil, "", "cancelled by user"); err != nil {
		t.Fatalf("complete cancelled: %v", err)
	}
	final, _ := c.GetTask(ctx, task.ID)
	if final.Status != statusCancelled {
		t.Errorf("final status: %s", final.Status)
	}
}

func TestSweepFailsLostAgentTasks(t *testing.T) {
	app, _, c := newTestServer(t)
	ctx := context.Background()

	ag, _ := c.Register(ctx, Agent{Name: "doomed", Runners: []string{"shell", "claude"}})
	_, _ = c.Submit(ctx, submitRequest{Prompt: "never finishes"})
	claimed, _ := c.Claim(ctx, ag.ID)
	_ = c.StartTask(ctx, claimed.ID, ag.ID)

	// Fast-forward: pretend offlineAfterSec+ passed with no heartbeat.
	app.nowFn = func() int64 { return time.Now().Unix() + offlineAfterSec + 10 }
	app.sweepOnce()

	final, _ := c.GetTask(ctx, claimed.ID)
	if final.Status != statusFailed || final.Error != "agent lost" {
		t.Fatalf("lost task: %+v", final)
	}
	agents, _ := c.ListAgents(ctx)
	if len(agents) != 1 || agents[0].Online {
		t.Errorf("agent should list as offline: %+v", agents)
	}

	// A claimed-but-never-started task whose agent is still alive gets
	// requeued rather than failed: freshen the heartbeat, age only the claim.
	app.nowFn = func() int64 { return time.Now().Unix() }
	_, _ = c.Submit(ctx, submitRequest{Prompt: "claimed then stalled"})
	claimed2, _ := c.Claim(ctx, ag.ID)
	if _, err := c.Heartbeat(ctx, ag.ID, nil, nil); err != nil {
		t.Fatalf("heartbeat: %v", err)
	}
	if _, err := app.store.db.Exec(`UPDATE tasks SET claimed_at = 1 WHERE id = ?`, claimed2.ID); err != nil {
		t.Fatal(err)
	}
	app.sweepOnce()
	requeued, _ := c.GetTask(ctx, claimed2.ID)
	if requeued.Status != statusQueued {
		t.Fatalf("stale claim should requeue while the agent is alive: %+v", requeued)
	}
}

// Deleting an agent (the uninstall flow) must fail its in-flight tasks —
// once the row is gone the sweep's join can't see them — and accept either
// the agent id or its name in the path.
func TestDeleteAgent(t *testing.T) {
	_, srv, c := newTestServer(t)
	ctx := context.Background()

	del := func(idOrName string) int {
		req, _ := http.NewRequest(http.MethodDelete, srv.URL+"/api/agents/"+idOrName, nil)
		req.Header.Set("Authorization", "Bearer testtoken")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}

	ag, _ := c.Register(ctx, Agent{Name: "leaving", Runners: []string{"shell", "claude"}})
	_, _ = c.Submit(ctx, submitRequest{Prompt: "in flight"})
	claimed, _ := c.Claim(ctx, ag.ID)
	_ = c.StartTask(ctx, claimed.ID, ag.ID)

	if code := del("leaving"); code != http.StatusNoContent {
		t.Fatalf("delete by name: %d, want 204", code)
	}
	agents, _ := c.ListAgents(ctx)
	if len(agents) != 0 {
		t.Fatalf("agent still listed after delete: %+v", agents)
	}
	final, _ := c.GetTask(ctx, claimed.ID)
	if final.Status != statusFailed || final.Error != "agent removed" {
		t.Fatalf("in-flight task after delete: %+v", final)
	}
	if code := del("leaving"); code != http.StatusNotFound {
		t.Fatalf("second delete: %d, want 404", code)
	}

	// By id works too.
	ag2, _ := c.Register(ctx, Agent{Name: "leaving2", Runners: []string{"shell"}})
	if code := del(ag2.ID); code != http.StatusNoContent {
		t.Fatalf("delete by id: %d, want 204", code)
	}
}

// An agent on the server's own box is observed over loopback; its
// self-reported LAN address must win, and loopback heartbeats must not
// clobber it.
func TestLoopbackIPUsesSelfReported(t *testing.T) {
	_, _, c := newTestServer(t)
	ctx := context.Background()

	ag, err := c.Register(ctx, Agent{Name: "same-box", IP: "198.51.100.9",
		Runners: []string{"shell"}})
	if err != nil {
		t.Fatal(err)
	}
	if ag.IP != "198.51.100.9" {
		t.Fatalf("registered ip = %q, want the self-reported LAN address", ag.IP)
	}

	// httptest heartbeats arrive from 127.0.0.1 — the stored address stays.
	if _, err := c.Heartbeat(ctx, ag.ID, nil, nil); err != nil {
		t.Fatal(err)
	}
	agents, _ := c.ListAgents(ctx)
	if len(agents) != 1 || agents[0].IP != "198.51.100.9" {
		t.Fatalf("after heartbeat ip = %q, want 198.51.100.9", agents[0].IP)
	}
}

func TestSubmitValidation(t *testing.T) {
	_, _, c := newTestServer(t)
	ctx := context.Background()

	cases := []submitRequest{
		{Prompt: "   "},
		{Prompt: "x", PermissionMode: "yolo"},
		{Prompt: "x", TimeoutSec: 999999},
	}
	for i, req := range cases {
		if _, err := c.Submit(ctx, req); err == nil {
			t.Errorf("case %d should be rejected: %+v", i, req)
		}
	}
}
