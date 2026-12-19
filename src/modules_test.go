package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeModule struct {
	mu        sync.Mutex
	data      string
	snapshots atomic.Int64
	actions   atomic.Int64
}

func (f *fakeModule) Name() string { return "fake" }

func (f *fakeModule) Snapshot(ctx context.Context) (json.RawMessage, error) {
	f.snapshots.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	return json.RawMessage(f.data), nil
}

func (f *fakeModule) Action(ctx context.Context, req json.RawMessage) ModuleResult {
	f.actions.Add(1)
	return ModuleResult{OK: true, Message: "did " + string(req)}
}

func (f *fakeModule) set(data string) {
	f.mu.Lock()
	f.data = data
	f.mu.Unlock()
}

func modReq(t *testing.T, srv *httptest.Server, method, path, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer testtoken")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, strings.TrimSpace(string(b))
}

func registerWithModules(t *testing.T, c *Client, name string, modules ...string) Agent {
	t.Helper()
	ag, err := c.Register(context.Background(), Agent{Name: name, Modules: modules})
	if err != nil {
		t.Fatalf("register %s: %v", name, err)
	}
	return ag
}

func pendingActions(app *App) int {
	app.modules.mu.Lock()
	defer app.modules.mu.Unlock()
	return len(app.modules.actions)
}

func storedSnapshots(app *App) int {
	app.modules.mu.Lock()
	defer app.modules.mu.Unlock()
	return len(app.modules.snapshots)
}

func countEvents(ch chan Event, typ string) int {
	n := 0
	for {
		select {
		case ev := <-ch:
			if ev.Type == typ {
				n++
			}
		default:
			return n
		}
	}
}

func TestModulePushAndGet(t *testing.T) {
	app, srv, c := newTestServer(t)
	ctx := context.Background()
	app.nowFn = func() int64 { return 1000 }

	zeta := registerWithModules(t, c, "zeta", "fake")
	alpha := registerWithModules(t, c, "alpha", "fake", "not-compiled-in")
	if len(alpha.Modules) != 2 || alpha.Modules[1] != "not-compiled-in" {
		t.Fatalf("modules not stored as sent: %v", alpha.Modules)
	}
	plain := registerWithModules(t, c, "plain")
	if plain.Modules == nil || len(plain.Modules) != 0 {
		t.Fatalf("modules for an agent without any: %#v, want []", plain.Modules)
	}

	if status, body := modReq(t, srv, "GET", "/api/modules/fake", ""); status != 200 || body != "[]" {
		t.Fatalf("empty list: %d %q", status, body)
	}

	events := app.hub.subscribe()
	defer app.hub.unsubscribe(events)

	if err := c.PushModule(ctx, zeta.ID, "fake", json.RawMessage(`{"n": 1}`)); err != nil {
		t.Fatalf("push zeta: %v", err)
	}
	if err := c.PushModule(ctx, alpha.ID, "fake", json.RawMessage(`{"n":2}`)); err != nil {
		t.Fatalf("push alpha: %v", err)
	}

	ev := <-events
	if ev.Type != evModuleUpdated || ev.AgentID != zeta.ID || ev.Module != "fake" || ev.Action != nil {
		t.Fatalf("event: %+v", ev)
	}

	status, body := modReq(t, srv, "GET", "/api/modules/fake", "")
	if status != 200 {
		t.Fatalf("list: %d %s", status, body)
	}
	var list []moduleSnapshotView
	if err := json.Unmarshal([]byte(body), &list); err != nil {
		t.Fatalf("list decode: %v (%s)", err, body)
	}
	if len(list) != 2 || list[0].AgentName != "alpha" || list[1].AgentName != "zeta" {
		t.Fatalf("list order: %s", body)
	}
	if list[0].AgentID != alpha.ID || list[0].At != 1000 || string(list[0].Data) != `{"n":2}` {
		t.Fatalf("list[0]: %+v", list[0])
	}

	status, body = modReq(t, srv, "GET", "/api/agents/zeta/modules/fake", "")
	if status != 200 {
		t.Fatalf("get by name: %d %s", status, body)
	}
	var one moduleSnapshotView
	if err := json.Unmarshal([]byte(body), &one); err != nil {
		t.Fatal(err)
	}
	if one.AgentID != zeta.ID || one.AgentName != "zeta" || string(one.Data) != `{"n":1}` {
		t.Fatalf("get: %+v", one)
	}
	if status, _ := modReq(t, srv, "GET", "/api/agents/"+zeta.ID+"/modules/fake", ""); status != 200 {
		t.Fatalf("get by id: %d", status)
	}
	if status, _ := modReq(t, srv, "GET", "/api/agents/plain/modules/fake", ""); status != 404 {
		t.Fatalf("get without snapshot: %d, want 404", status)
	}
	if status, _ := modReq(t, srv, "GET", "/api/agents/nobody/modules/fake", ""); status != 404 {
		t.Fatalf("get unknown agent: %d, want 404", status)
	}
}

func TestModulePushValidation(t *testing.T) {
	_, srv, c := newTestServer(t)
	ag := registerWithModules(t, c, "m1", "fake")

	if status, _ := modReq(t, srv, "PUT", "/api/agents/"+ag.ID+"/modules/fake", `{"n":`); status != 400 {
		t.Errorf("bad JSON: %d, want 400", status)
	}
	if status, _ := modReq(t, srv, "PUT", "/api/agents/"+ag.ID+"/modules/fake", ""); status != 400 {
		t.Errorf("empty body: %d, want 400", status)
	}
	if status, _ := modReq(t, srv, "PUT", "/api/agents/"+strings.Repeat("ab", 16)+"/modules/fake", `{}`); status != 404 {
		t.Errorf("unknown agent: %d, want 404", status)
	}
	big := `"` + strings.Repeat("x", moduleSnapshotMax) + `"`
	if status, _ := modReq(t, srv, "PUT", "/api/agents/"+ag.ID+"/modules/fake", big); status != 413 {
		t.Errorf("oversized: %d, want 413", status)
	}
	for _, name := range []string{"Fake", "9fake", "fa_ke", strings.Repeat("a", 33)} {
		if status, _ := modReq(t, srv, "PUT", "/api/agents/"+ag.ID+"/modules/"+name, `{}`); status != 404 {
			t.Errorf("push to module %q: %d, want 404", name, status)
		}
		if status, _ := modReq(t, srv, "GET", "/api/modules/"+name, ""); status != 404 {
			t.Errorf("list module %q: %d, want 404", name, status)
		}
		if status, _ := modReq(t, srv, "POST", "/api/modules/"+name+"/watch", ""); status != 404 {
			t.Errorf("watch module %q: %d, want 404", name, status)
		}
		if status, _ := modReq(t, srv, "POST", "/api/agents/"+ag.ID+"/modules/"+name+"/actions", `{}`); status != 404 {
			t.Errorf("action on module %q: %d, want 404", name, status)
		}
	}

	resp, err := http.Get(srv.URL + "/api/modules/fake")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("list without auth: %d, want 401", resp.StatusCode)
	}
}

func TestModuleSnapshotDropped(t *testing.T) {
	app, srv, c := newTestServer(t)
	ctx := context.Background()
	ag := registerWithModules(t, c, "m1", "fake", "other")
	for _, name := range []string{"fake", "other"} {
		if err := c.PushModule(ctx, ag.ID, name, json.RawMessage(`{}`)); err != nil {
			t.Fatal(err)
		}
	}

	registerWithModules(t, c, "m1", "fake")
	if status, _ := modReq(t, srv, "GET", "/api/agents/m1/modules/other", ""); status != 404 {
		t.Fatalf("snapshot of a module dropped at re-registration: %d, want 404", status)
	}
	if status, _ := modReq(t, srv, "GET", "/api/agents/m1/modules/fake", ""); status != 200 {
		t.Fatalf("snapshot of a kept module: %d, want 200", status)
	}

	app.sweepOnce()
	if status, _ := modReq(t, srv, "GET", "/api/agents/m1/modules/fake", ""); status != 200 {
		t.Fatalf("snapshot of an online agent after sweep: %d, want 200", status)
	}

	now := time.Now().Unix()
	app.nowFn = func() int64 { return now + offlineAfterSec + 5 }
	app.sweepOnce()
	if status, _ := modReq(t, srv, "GET", "/api/agents/m1/modules/fake", ""); status != 404 {
		t.Fatalf("snapshot of an offline agent: %d, want 404", status)
	}
	if status, body := modReq(t, srv, "GET", "/api/modules/fake", ""); status != 200 || body != "[]" {
		t.Fatalf("list after offline: %d %q", status, body)
	}

	app.nowFn = func() int64 { return time.Now().Unix() }
	if err := c.PushModule(ctx, ag.ID, "fake", json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	if status, _ := modReq(t, srv, "DELETE", "/api/agents/m1", ""); status != 204 {
		t.Fatalf("delete agent: %d", status)
	}
	if got := storedSnapshots(app); got != 0 {
		t.Fatalf("snapshots after delete: %d, want 0", got)
	}
}

func TestModuleWatch(t *testing.T) {
	app, srv, c := newTestServer(t)
	ctx := context.Background()
	now := time.Now().Unix()
	app.nowFn = func() int64 { return now }
	ag := registerWithModules(t, c, "m1", "fake")

	reply, err := c.Heartbeat(ctx, ag.ID, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(reply.Watch) != 0 {
		t.Fatalf("watch before anyone looked: %v", reply.Watch)
	}

	events := app.hub.subscribe()
	defer app.hub.unsubscribe(events)

	for i := 0; i < 3; i++ {
		if status, _ := modReq(t, srv, "POST", "/api/modules/fake/watch", ""); status != 204 {
			t.Fatalf("watch: %d, want 204", status)
		}
	}
	if n := countEvents(events, evModuleWatch); n != 1 {
		t.Fatalf("module.watch events within 5s: %d, want 1", n)
	}

	now += moduleWatchQuietSec
	modReq(t, srv, "POST", "/api/modules/fake/watch", "")
	if n := countEvents(events, evModuleWatch); n != 1 {
		t.Fatalf("module.watch events after the quiet period: %d, want 1", n)
	}

	now += moduleWatchSec
	reply, err = c.Heartbeat(ctx, ag.ID, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(reply.Watch) != 1 || reply.Watch[0] != "fake" {
		t.Fatalf("watch in heartbeat: %v, want [fake]", reply.Watch)
	}

	now++
	reply, err = c.Heartbeat(ctx, ag.ID, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(reply.Watch) != 0 {
		t.Fatalf("watch after expiry: %v", reply.Watch)
	}
}

func TestModuleActionRoundTrip(t *testing.T) {
	app, srv, c := newTestServer(t)
	ctx := context.Background()
	ag := registerWithModules(t, c, "m1", "fake")

	events := app.hub.subscribe()
	defer app.hub.unsubscribe(events)

	agentDone := make(chan error, 1)
	go func() {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			reply, err := c.Heartbeat(ctx, ag.ID, nil, nil)
			if err != nil {
				agentDone <- err
				return
			}
			if len(reply.Actions) == 0 {
				time.Sleep(10 * time.Millisecond)
				continue
			}
			a := reply.Actions[0]
			again, err := c.Heartbeat(ctx, ag.ID, nil, nil)
			if err != nil {
				agentDone <- err
				return
			}
			if len(again.Actions) != 1 || again.Actions[0].ID != a.ID {
				agentDone <- errors.New("unresolved action missing from the next heartbeat")
				return
			}
			agentDone <- c.ModuleActionResult(ctx, ag.ID, a.Module, a.ID,
				ModuleResult{OK: true, Message: a.Module + " got " + string(a.Payload)})
			return
		}
		agentDone <- errors.New("no action in any heartbeat")
	}()

	status, body := modReq(t, srv, "POST", "/api/agents/m1/modules/fake/actions", `{"do": "focus", "pane": 3}`)
	if err := <-agentDone; err != nil {
		t.Fatalf("agent side: %v", err)
	}
	if status != 200 {
		t.Fatalf("action: %d %s", status, body)
	}
	var res ModuleResult
	if err := json.Unmarshal([]byte(body), &res); err != nil {
		t.Fatal(err)
	}
	if !res.OK || res.Message != `fake got {"do":"focus","pane":3}` {
		t.Fatalf("result: %+v", res)
	}

	var ev Event
	for ev.Type != evModuleAction {
		select {
		case ev = <-events:
		default:
			t.Fatal("no module.action event")
		}
	}
	if ev.AgentID != ag.ID || ev.Module != "fake" || ev.Action == nil || !validID(ev.Action.ID) ||
		string(ev.Action.Payload) != `{"do":"focus","pane":3}` {
		t.Fatalf("event: %+v action=%+v", ev, ev.Action)
	}

	if err := c.ModuleActionResult(ctx, ag.ID, "fake", ev.Action.ID, ModuleResult{OK: true}); err == nil {
		t.Fatal("second result for a resolved action accepted")
	} else if ae, ok := err.(*apiError); !ok || ae.Status != 404 {
		t.Fatalf("second result: %v, want 404", err)
	}
	reply, err := c.Heartbeat(ctx, ag.ID, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(reply.Actions) != 0 {
		t.Fatalf("resolved action still pending: %+v", reply.Actions)
	}
}

func TestModuleActionRefused(t *testing.T) {
	app, srv, c := newTestServer(t)
	registerWithModules(t, c, "m1", "fake")

	if status, _ := modReq(t, srv, "POST", "/api/agents/nobody/modules/fake/actions", `{}`); status != 404 {
		t.Errorf("unknown agent: %d, want 404", status)
	}
	if status, _ := modReq(t, srv, "POST", "/api/agents/m1/modules/other/actions", `{}`); status != 409 {
		t.Errorf("module not advertised: %d, want 409", status)
	}
	if status, _ := modReq(t, srv, "POST", "/api/agents/m1/modules/fake/actions", `{`); status != 400 {
		t.Errorf("bad JSON: %d, want 400", status)
	}
	big := `"` + strings.Repeat("x", moduleActionMax) + `"`
	if status, _ := modReq(t, srv, "POST", "/api/agents/m1/modules/fake/actions", big); status != 413 {
		t.Errorf("oversized: %d, want 413", status)
	}

	now := time.Now().Unix()
	app.nowFn = func() int64 { return now + offlineAfterSec + 5 }
	if status, _ := modReq(t, srv, "POST", "/api/agents/m1/modules/fake/actions", `{}`); status != 409 {
		t.Errorf("offline agent: %d, want 409", status)
	}
	if got := pendingActions(app); got != 0 {
		t.Errorf("pending actions after refusals: %d, want 0", got)
	}
}

func TestModuleActionTimeout(t *testing.T) {
	app, srv, c := newTestServer(t)
	ag := registerWithModules(t, c, "m1", "fake")

	old := moduleActionWait
	moduleActionWait = 150 * time.Millisecond
	t.Cleanup(func() { moduleActionWait = old })

	events := app.hub.subscribe()
	defer app.hub.unsubscribe(events)

	status, body := modReq(t, srv, "POST", "/api/agents/m1/modules/fake/actions", `{}`)
	if status != 504 {
		t.Fatalf("action without a result: %d %s, want 504", status, body)
	}
	waitFor(t, "the timed-out action to be dropped", func() bool { return pendingActions(app) == 0 })
	ev := <-events
	if ev.Action == nil {
		t.Fatalf("event: %+v", ev)
	}
	err := c.ModuleActionResult(context.Background(), ag.ID, "fake", ev.Action.ID, ModuleResult{OK: true})
	if ae, ok := err.(*apiError); !ok || ae.Status != 404 {
		t.Fatalf("late result: %v, want 404", err)
	}
}

func TestModuleActionClientGone(t *testing.T) {
	app, srv, c := newTestServer(t)
	registerWithModules(t, c, "m1", "fake")

	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "POST", srv.URL+"/api/agents/m1/modules/fake/actions", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer testtoken")
	done := make(chan struct{})
	go func() {
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			resp.Body.Close()
		}
		close(done)
	}()
	waitFor(t, "the action to be pending", func() bool { return pendingActions(app) == 1 })
	cancel()
	<-done
	waitFor(t, "the abandoned action to be dropped", func() bool { return pendingActions(app) == 0 })
}

func newModuleWorker(t *testing.T, c *Client, name string, fake *fakeModule) *worker {
	t.Helper()
	old, had := moduleFactories["fake"]
	registerModule("fake", func(AgentConfig) Module { return fake })
	oldIdle, oldWatched, oldBackoff := moduleIdleInterval, moduleWatchedInterval, moduleResultBackoff
	moduleIdleInterval, moduleWatchedInterval, moduleResultBackoff = 20*time.Millisecond, 20*time.Millisecond, 10*time.Millisecond
	t.Cleanup(func() {
		moduleIdleInterval, moduleWatchedInterval, moduleResultBackoff = oldIdle, oldWatched, oldBackoff
		if had {
			moduleFactories["fake"] = old
		} else {
			delete(moduleFactories, "fake")
		}
	})

	w := &worker{
		cfg:      AgentConfig{Name: name, Modules: []string{"fake", "no-such-module", "fake"}},
		client:   c,
		claimCh:  make(chan struct{}, 1),
		updateCh: make(chan struct{}, 1),
		running:  make(map[string]*runningTask),
	}
	w.initModules()
	if names := w.moduleNames(); len(names) != 1 || names[0] != "fake" {
		t.Fatalf("built modules: %v, want [fake]", names)
	}
	ag := registerWithModules(t, c, name, w.moduleNames()...)
	w.agentID = ag.ID
	w.regGen.Add(1)
	return w
}

func TestAgentModulePushesOnChange(t *testing.T) {
	app, srv, c := newTestServer(t)
	fake := &fakeModule{data: `{"v":1}`}
	w := newModuleWorker(t, c, "m1", fake)

	events := app.hub.subscribe()
	defer app.hub.unsubscribe(events)

	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		w.moduleLoop(ctx, "fake", fake)
		close(stopped)
	}()
	defer func() {
		cancel()
		<-stopped
	}()

	settle := func() {
		t.Helper()
		from := fake.snapshots.Load()
		waitFor(t, "more snapshot collections", func() bool { return fake.snapshots.Load() >= from+4 })
	}
	stored := func() string {
		_, body := modReq(t, srv, "GET", "/api/agents/m1/modules/fake", "")
		return body
	}

	settle()
	if n := countEvents(events, evModuleUpdated); n != 1 {
		t.Fatalf("pushes for an unchanged snapshot: %d, want 1", n)
	}
	if !strings.Contains(stored(), `"data":{"v":1}`) {
		t.Fatalf("stored snapshot: %s", stored())
	}

	fake.set(`{"v":2}`)
	settle()
	if n := countEvents(events, evModuleUpdated); n != 1 {
		t.Fatalf("pushes after one change: %d, want 1", n)
	}
	if !strings.Contains(stored(), `"data":{"v":2}`) {
		t.Fatalf("stored snapshot: %s", stored())
	}

	w.regGen.Add(1)
	settle()
	if n := countEvents(events, evModuleUpdated); n != 1 {
		t.Fatalf("pushes after re-registration: %d, want 1", n)
	}

	fake.set(`not json`)
	settle()
	if n := countEvents(events, evModuleUpdated); n != 0 {
		t.Fatalf("pushes of an invalid snapshot: %d, want 0", n)
	}
}

func TestAgentModuleReregistersOn404(t *testing.T) {
	app, srv, c := newTestServer(t)
	fake := &fakeModule{data: `{"v":1}`}
	w := newModuleWorker(t, c, "m1", fake)
	w.cfg.ClaudeBin = "/nonexistent/claude"
	w.cfg.Runners = []string{runnerShell}

	if status, _ := modReq(t, srv, "DELETE", "/api/agents/m1", ""); status != 204 {
		t.Fatalf("delete agent: %d", status)
	}
	staleID := w.id()

	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		w.moduleLoop(ctx, "fake", fake)
		close(stopped)
	}()
	defer func() {
		cancel()
		<-stopped
	}()

	waitFor(t, "the snapshot to land under the new registration", func() bool {
		id := w.id()
		if id == staleID {
			return false
		}
		_, ok := app.modules.get(id, "fake")
		return ok
	})
	if gen := w.regGen.Load(); gen != 2 {
		t.Fatalf("registrations: %d, want 2", gen)
	}
}

func TestAgentModuleActionRunsOnce(t *testing.T) {
	app, srv, c := newTestServer(t)
	fake := &fakeModule{data: `{}`}
	w := newModuleWorker(t, c, "m1", fake)
	ctx := context.Background()

	type reply struct {
		status int
		body   string
	}
	got := make(chan reply, 1)
	go func() {
		status, body := modReq(t, srv, "POST", "/api/agents/m1/modules/fake/actions", `{"do":"x"}`)
		got <- reply{status, body}
	}()

	var actions []moduleAction
	waitFor(t, "the action in a heartbeat reply", func() bool {
		hb, err := c.Heartbeat(ctx, w.id(), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		actions = hb.Actions
		return len(actions) == 1
	})
	a := actions[0]
	w.handleEvent(Event{Type: evModuleAction, AgentID: w.id(), Module: "fake", Action: &a})
	w.handleEvent(Event{Type: evModuleAction, AgentID: "someone-else", Module: "fake",
		Action: &moduleAction{ID: strings.Repeat("0", 32), Module: "fake"}})
	w.runModuleAction(a)
	w.runModuleAction(a)

	r := <-got
	if r.status != 200 || r.body != `{"ok":true,"message":"did {\"do\":\"x\"}"}` {
		t.Fatalf("action reply: %d %s", r.status, r.body)
	}
	time.Sleep(50 * time.Millisecond)
	if n := fake.actions.Load(); n != 1 {
		t.Fatalf("Action calls for one action id: %d, want 1", n)
	}

	registerWithModules(t, c, "m1", "fake", "ghost")
	go func() {
		status, body := modReq(t, srv, "POST", "/api/agents/m1/modules/ghost/actions", `{}`)
		got <- reply{status, body}
	}()
	waitFor(t, "the ghost action to be pending", func() bool { return len(app.modules.pendingFor(w.id())) == 1 })
	w.runModuleAction(app.modules.pendingFor(w.id())[0])
	r = <-got
	if r.status != 200 || r.body != `{"ok":false,"message":"module ghost is not enabled on this machine"}` {
		t.Fatalf("action for a module that is not enabled: %d %s", r.status, r.body)
	}
}

func TestRecentIDsBounded(t *testing.T) {
	var r recentIDs
	if !r.add("a", 2) || r.add("a", 2) {
		t.Fatal("first add must be fresh, second must not")
	}
	r.add("b", 2)
	r.add("c", 2)
	if len(r.seen) != 2 || len(r.order) != 2 {
		t.Fatalf("set size: %d/%d, want 2", len(r.seen), len(r.order))
	}
	if !r.add("a", 2) {
		t.Fatal("evicted id must be fresh again")
	}
}

func TestInstallScriptModules(t *testing.T) {
	_, srv, _ := newTestServer(t)

	code, body := get(t, srv.URL+"/install.sh?token=testtoken&name=rpi4&modules=desks,other-one", nil)
	if code != 200 {
		t.Fatalf("install.sh with modules: %d", code)
	}
	for _, want := range []string{`MODULES="desks,other-one"`, `echo "HIVEMIND_MODULES=$MODULES"`} {
		if !strings.Contains(body, want) {
			t.Errorf("install.sh missing %q", want)
		}
	}
	code, body = get(t, srv.URL+"/install.ps1?token=testtoken&name=win-box&modules=desks", nil)
	if code != 200 {
		t.Fatalf("install.ps1 with modules: %d", code)
	}
	for _, want := range []string{`$Modules = "desks"`, `"HIVEMIND_MODULES=$Modules"`} {
		if !strings.Contains(body, want) {
			t.Errorf("install.ps1 missing %q", want)
		}
	}

	for _, script := range []string{"/install.sh", "/install.ps1"} {
		code, body = get(t, srv.URL+script+"?token=testtoken&name=box", nil)
		if code != 200 {
			t.Fatalf("%s without modules: %d", script, code)
		}
		if strings.Contains(body, "__MODULES__") {
			t.Errorf("%s has an unreplaced __MODULES__ marker", script)
		}
	}
	_, body = get(t, srv.URL+"/install.sh?token=testtoken&name=box", nil)
	if !strings.Contains(body, `MODULES=""`) {
		t.Error("install.sh without modules must leave MODULES empty")
	}
	_, body = get(t, srv.URL+"/install.ps1?token=testtoken&name=box", nil)
	if !strings.Contains(body, `$Modules = ""`) {
		t.Error("install.ps1 without modules must leave $Modules empty")
	}

	for _, bad := range []string{"Desks", "9desks", "desks,", ",desks", "desks,,x", "de_sks", "desks%22%3Brm", strings.Repeat("a", 33)} {
		for _, script := range []string{"/install.sh", "/install.ps1"} {
			if code, body := get(t, srv.URL+script+"?token=testtoken&name=box&modules="+bad, nil); code != 400 || strings.Contains(body, "testtoken") {
				t.Errorf("%s modules=%q: %d, want 400 without the token", script, bad, code)
			}
		}
	}
}

func TestInstallShWritesModulesToConfig(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs sh")
	}
	_, srv, _ := newTestServer(t)
	for _, tc := range []struct {
		query string
		want  string
	}{
		{"&modules=desks", "HIVEMIND_MODULES=desks"},
		{"", ""},
	} {
		_, body := get(t, srv.URL+"/install.sh?token=testtoken&name=box&tags=linux"+tc.query, nil)
		start := strings.Index(body, "{\n  echo \"HIVEMIND_URL=")
		end := strings.Index(body, "} > \"$HOME/.config/hivemind/config\"")
		if start < 0 || end < start {
			t.Fatal("config block not found in install.sh")
		}
		vars := body[:strings.Index(body, "\nUNINSTALL=")]
		vars = vars[strings.Index(vars, "URL="):]
		out, err := exec.Command("sh", "-c", vars+"\nDOTFILES_REPO=\n"+body[start:end]+"}\n").Output()
		if err != nil {
			t.Fatalf("run config block: %v", err)
		}
		cfg := string(out)
		if !strings.Contains(cfg, "HIVEMIND_TAGS=linux\n") {
			t.Fatalf("config block output: %q", cfg)
		}
		if got := strings.Contains(cfg, "HIVEMIND_MODULES"); got != (tc.want != "") {
			t.Errorf("query %q: HIVEMIND_MODULES present = %v; config: %q", tc.query, got, cfg)
		}
		if tc.want != "" && !strings.Contains(cfg, tc.want+"\n") {
			t.Errorf("query %q: config missing %q: %q", tc.query, tc.want, cfg)
		}
	}
}

func TestReinstallKeepsModules(t *testing.T) {
	var gotQuery url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.Query()
		_, _ = w.Write([]byte("#!/bin/sh\necho installed\n"))
	}))
	t.Cleanup(srv.Close)

	cfg := AgentConfig{Name: "mini", Tags: []string{"mac"}, Modules: []string{"desks", "other"}}
	path, err := installerScript(context.Background(), newClient(srv.URL, "tok"), cfg)
	if err != nil {
		t.Fatalf("installerScript: %v", err)
	}
	os.Remove(path)
	if got := gotQuery.Get("modules"); got != "desks,other" {
		t.Errorf("modules = %q, want desks,other", got)
	}

	cfg.Modules = nil
	path, err = installerScript(context.Background(), newClient(srv.URL, "tok"), cfg)
	if err != nil {
		t.Fatalf("installerScript: %v", err)
	}
	os.Remove(path)
	if _, ok := gotQuery["modules"]; ok {
		t.Errorf("modules sent for a machine without any: %q", gotQuery.Get("modules"))
	}

	q := installParams("mini", "personal", nil, nil, []string{"desks"})
	if q.Get("modules") != "desks" {
		t.Errorf("installParams modules = %q", q.Get("modules"))
	}
}

func TestHeartbeatAsksForASnapshotTheServerLost(t *testing.T) {
	app, _, c := newTestServer(t)
	ctx := context.Background()
	ag, err := c.Register(ctx, Agent{Name: "box", Modules: []string{"desks"}})
	if err != nil {
		t.Fatal(err)
	}
	reply, err := c.Heartbeat(ctx, ag.ID, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(reply.Resend) != 1 || reply.Resend[0] != "desks" {
		t.Fatalf("before any push resend = %v, want [desks]", reply.Resend)
	}
	if err := c.PushModule(ctx, ag.ID, "desks", json.RawMessage(`{"n":1}`)); err != nil {
		t.Fatal(err)
	}
	if reply, _ = c.Heartbeat(ctx, ag.ID, nil, nil); len(reply.Resend) != 0 {
		t.Fatalf("with a stored snapshot resend = %v, want none", reply.Resend)
	}
	app.modules.dropAgent(ag.ID)
	if reply, _ = c.Heartbeat(ctx, ag.ID, nil, nil); len(reply.Resend) != 1 {
		t.Fatalf("after the server lost it resend = %v, want [desks]", reply.Resend)
	}
}

func TestResendForcesAnUnchangedSnapshotOut(t *testing.T) {
	w := &worker{modWake: map[string]chan struct{}{"desks": make(chan struct{}, 1)}}
	if w.takeResend("desks") {
		t.Fatal("no resend was requested")
	}
	w.requestResend("desks")
	select {
	case <-w.modWake["desks"]:
	default:
		t.Fatal("a resend request should wake the module loop")
	}
	if !w.takeResend("desks") || w.takeResend("desks") {
		t.Fatal("a resend request is taken exactly once")
	}
	w.requestResend("other")
	if w.takeResend("other") {
		t.Fatal("a module that is not enabled takes no resend")
	}
}
