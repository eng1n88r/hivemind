package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const (
	deskTestSID  = "11111111-2222-3333-4444-555555555555"
	deskTestSID2 = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
)

func deskTestModule(t *testing.T, herdrBin string) (*desksModule, string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	if herdrBin == "" {
		herdrBin = filepath.Join(dir, "no-such-herdr")
	}
	m := newDesksModule(AgentConfig{HerdrBin: herdrBin})
	if len(m.dirs) != 1 || m.dirs[0] != filepath.Clean(dir) {
		t.Fatalf("dirs = %v, want [%s]", m.dirs, dir)
	}
	return m, dir
}

func deskAssistantLine(id, model string, in, out int, extra string) string {
	return fmt.Sprintf(`{"parentUuid":"p","type":"assistant","timestamp":"2026-12-01T10:00:00.000Z","gitBranch":"main","effort":"high","requestedModel":"%s[1m]","message":{"id":"%s","model":"%s","usage":{"input_tokens":%d,"output_tokens":%d,"cache_read_input_tokens":7,"cache_creation_input_tokens":30,"cache_creation":{"ephemeral_1h_input_tokens":10},"output_tokens_details":{"thinking_tokens":3}},"content":[%s]}}`,
		model, id, model, in, out, extra) + "\n"
}

func deskUserLine(text string) string {
	b, _ := json.Marshal(text)
	return `{"parentUuid":"p","type":"user","cwd":"/work/x","timestamp":"2026-12-01T10:00:05.000Z","message":{"content":` + string(b) + `}}` + "\n"
}

func deskAppend(t *testing.T, file, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(data); err != nil {
		t.Fatal(err)
	}
}

func deskWriteReg(t *testing.T, dir string, pid int, sid, cwd, name, status string) {
	t.Helper()
	body := fmt.Sprintf(`{"pid":%d,"sessionId":%q,"cwd":%q,"name":%q,"status":%q,"kind":"interactive","entrypoint":"cli","version":"2.1.327","startedAt":1000,"updatedAt":2000,"statusUpdatedAt":3000}`,
		pid, sid, cwd, name, status)
	p := filepath.Join(dir, "sessions", fmt.Sprintf("%d.json", pid))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func deskDeadPid(t *testing.T) int {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	return cmd.Process.Pid
}

func deskAct(m *desksModule, session, action string) ModuleResult {
	req, _ := json.Marshal(map[string]string{"session": session, "action": action})
	return m.Action(context.Background(), req)
}

func TestDesksTranscriptIncremental(t *testing.T) {
	file := filepath.Join(t.TempDir(), "t.jsonl")
	edit := `{"type":"tool_use","id":"tu1","name":"Edit","input":{"file_path":"/work/x/src/a.go"}},{"type":"tool_use","id":"tu2","name":"Agent","input":{"description":"scan repo"}}`
	second := deskAssistantLine("m1", "claude-opus-5-5", 100, 50, edit)
	cut := len(second) / 2
	deskAppend(t, file, `{"type":"ai-title","aiTitle":"Fix the bug"}`+"\n"+
		`{"type":"file-history-snapshot","aiTitle":"ignored"}`+"\n"+
		deskUserLine("first prompt")+second[:cut])

	st := newDeskStats()
	st.read(file, false)
	if st.title != "Fix the bug" || st.prompts != 1 || st.cwd != "/work/x" {
		t.Fatalf("after first read: title=%q prompts=%d cwd=%q", st.title, st.prompts, st.cwd)
	}
	if len(st.totals) != 0 || len(st.rest) != cut {
		t.Fatalf("partial line was parsed early: totals=%d rest=%d want rest=%d", len(st.totals), len(st.rest), cut)
	}

	deskAppend(t, file, second[cut:])
	st.read(file, false)
	u := st.totals["claude-opus-5-5"]
	if u == nil || u.In != 100 || u.Out != 50 || u.Thinking != 3 || u.CacheRead != 7 || u.CacheWrite5m != 20 || u.CacheWrite1h != 10 {
		t.Fatalf("usage = %+v", u)
	}
	if st.ctx != 187 || st.model != "claude-opus-5-5" || st.requested != "claude-opus-5-5[1m]" || st.effort != "high" || st.branch != "main" {
		t.Fatalf("ctx=%d model=%q requested=%q effort=%q branch=%q", st.ctx, st.model, st.requested, st.effort, st.branch)
	}
	if len(st.pending) != 2 || st.pending[0].desc != "src/a.go" || st.pending[1].desc != "scan repo" || st.agentsTotal != 1 {
		t.Fatalf("pending = %+v agents=%d", st.pending, st.agentsTotal)
	}
	if len(st.touched) != 1 || st.touched[0] != "/work/x/src/a.go" || st.tools["Edit"] != 1 {
		t.Fatalf("touched = %v tools = %v", st.touched, st.tools)
	}
	if st.lastTs != time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC).UnixMilli() {
		t.Fatalf("lastTs = %d", st.lastTs)
	}

	deskAppend(t, file, `{"parentUuid":"p","type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"tu1"}]}}`+"\n"+
		`{"parentUuid":"p","type":"system","subtype":"away_summary","timestamp":"2026-12-01T10:01:00Z","content":"<local-command-stdout>All done</local-command-stdout>"}`+"\n"+
		`{"parentUuid":"p","type":"user","isMeta":true,"message":{"content":"meta"}}`+"\n"+
		`{"parentUuid":"p","type":"user","message":{"content":"<command-name>x</command-name>"}}`+"\n"+
		`{"type":"last-prompt","lastPrompt":"second   prompt"}`+"\n"+
		`{"type":"permission-mode","permissionMode":"plan"}`+"\n")
	st.read(file, false)
	if len(st.pending) != 1 || st.pending[0].id != "tu2" || st.prompts != 1 {
		t.Fatalf("pending = %+v prompts = %d", st.pending, st.prompts)
	}
	if st.recap == nil || st.recap.Text != "All done" || st.recap.Stale || st.lastPrompt != "second prompt" || st.permMode != "plan" {
		t.Fatalf("recap=%+v lastPrompt=%q permMode=%q", st.recap, st.lastPrompt, st.permMode)
	}
	deskAppend(t, file, deskUserLine("another"))
	st.read(file, false)
	if st.prompts != 2 || !st.recap.Stale {
		t.Fatalf("prompts=%d stale=%v", st.prompts, st.recap.Stale)
	}

	if err := os.WriteFile(file, []byte(deskUserLine("fresh")), 0o644); err != nil {
		t.Fatal(err)
	}
	st.read(file, false)
	if st.prompts != 1 || st.title != "" || len(st.totals) != 0 {
		t.Fatalf("truncated file did not reset: prompts=%d title=%q", st.prompts, st.title)
	}
}

func TestDesksSubagentTranscriptOnlyCountsUsage(t *testing.T) {
	file := filepath.Join(t.TempDir(), "sub.jsonl")
	deskAppend(t, file, deskUserLine("ignored")+deskAssistantLine("s1", "claude-haiku-5-5", 5, 6, `{"type":"tool_use","id":"x","name":"Bash","input":{"command":"ls"}}`))
	st := newDeskStats()
	st.read(file, true)
	if st.prompts != 0 || st.cwd != "" || len(st.tools) != 0 || st.model != "" {
		t.Fatalf("subagent transcript leaked state: %+v", st)
	}
	if u := st.totals["claude-haiku-5-5"]; u == nil || u.In != 5 || u.Out != 6 {
		t.Fatalf("usage = %+v", u)
	}
}

func TestDesksUsageDedupe(t *testing.T) {
	file := filepath.Join(t.TempDir(), "t.jsonl")
	deskAppend(t, file, deskAssistantLine("m1", "claude-opus-5-5", 100, 10, "")+
		deskAssistantLine("m1", "claude-opus-5-5", 100, 40, "")+
		deskAssistantLine("m1", "claude-opus-5-5", 100, 25, "")+
		`{"parentUuid":"p","type":"assistant","message":{"id":"syn","model":"<synthetic>","usage":{"input_tokens":999}}}`+"\n")
	st := newDeskStats()
	st.read(file, false)
	u := st.totals["claude-opus-5-5"]
	if len(st.totals) != 1 || u.In != 100 || u.Out != 40 || u.Thinking != 3 || u.CacheRead != 7 {
		t.Fatalf("repeated message id double counted: %+v", u)
	}

	var b strings.Builder
	for i := 0; i < 300; i++ {
		b.WriteString(deskAssistantLine(fmt.Sprintf("n%d", i), "claude-sonnet-5-5", 1, 2, ""))
	}
	deskAppend(t, file, b.String())
	st.read(file, false)
	if len(st.recent) != deskRecentIDs {
		t.Fatalf("recent table holds %d ids, want %d", len(st.recent), deskRecentIDs)
	}
	if s := st.totals["claude-sonnet-5-5"]; s.In != 300 || s.Out != 600 {
		t.Fatalf("totals lost evicted ids: %+v", s)
	}
	deskAppend(t, file, deskAssistantLine("n299", "claude-sonnet-5-5", 1, 9, ""))
	st.read(file, false)
	if s := st.totals["claude-sonnet-5-5"]; s.In != 300 || s.Out != 607 {
		t.Fatalf("recent id not replaced: %+v", s)
	}
}

func TestDesksRegistryLivePid(t *testing.T) {
	m, dir := deskTestModule(t, "")
	dead := deskDeadPid(t)
	deskWriteReg(t, dir, os.Getpid(), deskTestSID, "/work/x", "live", "idle")
	deskWriteReg(t, dir, dead, deskTestSID2, "/work/y", "dead", "idle")
	if err := os.WriteFile(filepath.Join(dir, "sessions", "notes.json"), []byte(`{"pid":1}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sessions", "77.json"), []byte(`{"pid":`), 0o644); err != nil {
		t.Fatal(err)
	}
	regs := m.readRegistry()
	if len(regs) != 1 || regs[0].SessionID != deskTestSID || regs[0].configDir != m.dirs[0] {
		t.Fatalf("registry = %+v", regs)
	}
}

func TestDesksStatusMapping(t *testing.T) {
	cases := []struct {
		raw     string
		blocked bool
		want    string
	}{
		{"busy", false, "working"},
		{"idle", false, "idle"},
		{"waiting", false, "waiting"},
		{"", false, "idle"},
		{"shell", false, "idle"},
		{"something-new", false, "idle"},
		{"busy", true, "waiting"},
		{"idle", true, "waiting"},
	}
	for _, c := range cases {
		if got := deskStatus(c.raw, c.blocked); got != c.want {
			t.Errorf("deskStatus(%q, %v) = %q, want %q", c.raw, c.blocked, got, c.want)
		}
	}
	m, _ := deskTestModule(t, "")
	st := newDeskStats()
	reg := &deskReg{PID: 5, SessionID: deskTestSID, Cwd: "/work/x", Status: "busy"}
	if s := m.finish(reg, "", st, []deskUsage{}, 0, nil, nil); s.Activity != "Thinking" || s.Name != deskTestSID[:8] {
		t.Fatalf("activity=%q name=%q", s.Activity, s.Name)
	}
	st.lastTool = &deskTool{name: "Bash", desc: "run tests"}
	if s := m.finish(reg, "", st, []deskUsage{}, 0, nil, nil); s.Activity != "Bash: run tests" {
		t.Fatalf("activity=%q", s.Activity)
	}
	s := m.finish(reg, "", st, []deskUsage{}, 0, nil, &deskPane{status: "blocked"})
	if s.Status != "waiting" || s.Activity != "Waiting for you (busy)" || !s.Control {
		t.Fatalf("blocked pane: status=%q activity=%q control=%v", s.Status, s.Activity, s.Control)
	}
}

func deskGitTest(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func TestDesksSnapshotDeterministic(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	m, dir := deskTestModule(t, "")
	repo, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	deskGitTest(t, repo, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "a.go"), []byte("package a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	deskGitTest(t, repo, "add", "a.go")
	deskGitTest(t, repo, "commit", "-q", "-m", "first commit")
	if err := os.WriteFile(filepath.Join(repo, "a.go"), []byte("package a\n\nvar x = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "new file.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	plain := t.TempDir()

	deskWriteReg(t, dir, os.Getpid(), deskTestSID, repo, "desk one", "busy")
	transcript := filepath.Join(dir, "projects", "-work-x", deskTestSID+".jsonl")
	tools := fmt.Sprintf(`{"type":"tool_use","id":"tu1","name":"Edit","input":{"file_path":%q}},{"type":"tool_use","id":"tu2","name":"Write","input":{"file_path":"/elsewhere/b.go"}},{"type":"tool_use","id":"tu3","name":"Bash","input":{"command":"go test"}}`,
		filepath.Join(repo, "a.go"))
	deskAppend(t, transcript, deskUserLine("do the thing")+
		deskAssistantLine("m1", "claude-opus-5-5", 100, 50, tools)+
		deskAssistantLine("m2", "claude-haiku-5-5", 1, 2, ""))
	deskAppend(t, filepath.Join(dir, "projects", "-work-x", deskTestSID, "subagents", "agent-a1.jsonl"),
		deskAssistantLine("s1", "claude-haiku-5-5", 10, 20, ""))

	ended := filepath.Join(dir, "projects", "-work-y", deskTestSID2+".jsonl")
	long := strings.Repeat("word ", 100)
	deskAppend(t, ended, `{"parentUuid":"p","type":"user","cwd":`+fmt.Sprintf("%q", plain)+`,"timestamp":"2026-12-02T10:00:00Z","message":{"content":"hello"}}`+"\n"+
		`{"type":"last-prompt","lastPrompt":"`+long+`"}`+"\n"+
		deskAssistantLine("g1", "claude-sonnet-5-5", 4, 5, ""))
	deskAppend(t, filepath.Join(dir, "projects", "-work-y", "cccccccc-bbbb-cccc-dddd-eeeeeeeeeeee.jsonl"), `{"type":"ai-title","aiTitle":"no prompts"}`+"\n")

	ctx := context.Background()
	first, err := m.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	second, err := m.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, second) {
		t.Fatalf("snapshots of unchanged state differ:\n%s\n%s", first, second)
	}
	fresh := newDesksModule(AgentConfig{HerdrBin: m.herdrBin})
	third, err := fresh.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, third) {
		t.Fatalf("a fresh module produced a different snapshot:\n%s\n%s", first, third)
	}

	var snap deskSnapshot
	if err := json.Unmarshal(first, &snap); err != nil {
		t.Fatal(err)
	}
	if snap.Herdr || len(snap.Sessions) != 1 || len(snap.Repos) != 1 || len(snap.Grave) != 1 {
		t.Fatalf("herdr=%v sessions=%d repos=%d grave=%d", snap.Herdr, len(snap.Sessions), len(snap.Repos), len(snap.Grave))
	}
	s := snap.Sessions[0]
	if s.ID != deskTestSID || s.PID != os.Getpid() || s.Status != "working" || s.RawStatus != "busy" || s.RepoKey != repo || s.Branch != "main" {
		t.Fatalf("session = %+v", s)
	}
	if s.StartedAt != 1000 || s.StatusSince != 3000 || s.Transcript != transcript || s.Control || s.Recap != nil {
		t.Fatalf("session = %+v", s)
	}
	if s.Model != "claude-haiku-5-5" || s.Ctx.Limit != 1000000 || s.Task != "" || s.Prompts != 1 || s.Activity != "Bash: go test" {
		t.Fatalf("session = %+v", s)
	}
	if len(s.Usage) != 2 || s.Usage[0].Model != "claude-haiku-5-5" || s.Usage[0].In != 11 || s.Usage[0].Out != 22 || s.Usage[1].In != 100 {
		t.Fatalf("usage = %+v", s.Usage)
	}
	if len(s.Touched) != 1 || s.Touched[0] != "a.go" || s.TouchedCount != 2 || s.TouchedDirty != 1 || s.Agents.Total != 1 {
		t.Fatalf("touched=%v count=%d dirty=%d agents=%+v", s.Touched, s.TouchedCount, s.TouchedDirty, s.Agents)
	}
	r := snap.Repos[0]
	if !r.IsRepo || r.Key != repo || r.Branch != "main" || r.Dirty != 2 || r.Untracked != 1 || r.Staged != 0 || r.Add != 2 || len(r.Sessions) != 1 {
		t.Fatalf("repo = %+v", r)
	}
	if r.LastCommit == nil || r.LastCommit.Subject != "first commit" || r.LastCommit.At <= 0 || len(r.Files) != 2 {
		t.Fatalf("repo = %+v lastCommit = %+v", r, r.LastCommit)
	}
	if r.Files[0].St != "M" || r.Files[0].Path != "a.go" || r.Files[1].St != "?" || r.Files[1].Path != "new file.txt" {
		t.Fatalf("files = %+v", r.Files)
	}
	g := snap.Grave[0]
	if g.ID != deskTestSID2 || g.Gone || g.Prompts != 1 || g.Model != "claude-sonnet-5-5" || len([]rune(g.LastPrompt)) != 200 || len(g.Usage) != 1 {
		t.Fatalf("grave = %+v", g)
	}
	if g.EndedAt != time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC).UnixMilli() {
		t.Fatalf("endedAt = %d", g.EndedAt)
	}
	for _, want := range []string{`"touched":["a.go"]`, `"running":[]`, `"unpushed":[]`, `"recap":null`} {
		if !bytes.Contains(first, []byte(want)) {
			t.Errorf("snapshot is missing %s", want)
		}
	}
}

func TestDesksEmptySnapshot(t *testing.T) {
	m, _ := deskTestModule(t, "")
	got, err := m.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != `{"herdr":false,"sessions":[],"repos":[],"grave":[]}` {
		t.Fatalf("empty snapshot = %s", got)
	}
}

func TestDesksSecondConfigDir(t *testing.T) {
	primary := t.TempDir()
	other := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", primary)
	if m := newDesksModule(AgentConfig{ConfigDir: primary + string(filepath.Separator)}); len(m.dirs) != 1 {
		t.Fatalf("same dir twice was not deduped: %v", m.dirs)
	}
	m := newDesksModule(AgentConfig{ConfigDir: other, HerdrBin: filepath.Join(primary, "no-such-herdr")})
	cwd := t.TempDir()
	deskWriteReg(t, other, os.Getpid(), deskTestSID, cwd, "work desk", "idle")
	got, err := m.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var snap deskSnapshot
	if err := json.Unmarshal(got, &snap); err != nil {
		t.Fatal(err)
	}
	if len(snap.Sessions) != 1 || snap.Sessions[0].ConfigDir != m.tilde(filepath.Clean(other)) || snap.Repos[0].IsRepo {
		t.Fatalf("snapshot = %s", got)
	}
}

func TestDesksActionValidation(t *testing.T) {
	m, dir := deskTestModule(t, "")
	ctx := context.Background()
	check := func(got ModuleResult, want string) {
		t.Helper()
		if got.OK || got.Message != want {
			t.Fatalf("got %+v, want failure %q", got, want)
		}
	}
	check(m.Action(ctx, json.RawMessage(`{not json`)), "Bad request")
	check(deskAct(m, "../../etc/passwd", "recap"), "Bad session id")
	check(deskAct(m, "short", "close"), "Bad session id")
	check(deskAct(m, deskTestSID, "explode"), "Unknown action")
	check(deskAct(m, deskTestSID, ""), "Unknown action")
	for _, a := range []string{"recap", "compact", "clear", "restart", "close"} {
		check(deskAct(m, deskTestSID, a), "Session is no longer running")
	}
	check(deskAct(m, deskTestSID, "resurrect"), "Transcript not found")

	deskWriteReg(t, dir, os.Getpid(), deskTestSID, "/work/x", "desk", "busy")
	check(deskAct(m, deskTestSID, "compact"), "Session is busy; wait until it is idle")
	check(deskAct(m, deskTestSID, "resurrect"), "Session is already running")
	deskWriteReg(t, dir, os.Getpid(), deskTestSID, "/work/x", "desk", "idle")
	check(deskAct(m, deskTestSID, "compact"), "No herdr pane found for this session")
}

func deskFakeHerdr(t *testing.T, agents string) (bin, log string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake herdr is a shell script")
	}
	dir := t.TempDir()
	log = filepath.Join(dir, "calls.log")
	list := filepath.Join(dir, "agents.json")
	if err := os.WriteFile(list, []byte(agents), 0o644); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\n" +
		"if [ \"$1 $2\" = \"agent list\" ]; then cat '" + list + "'; exit 0; fi\n" +
		"for a in \"$@\"; do printf '[%s]' \"$a\" >> '" + log + "'; done\n" +
		"printf '\\n' >> '" + log + "'\n" +
		"if [ \"$1 $2\" = \"tab create\" ]; then echo '{\"result\":{\"root_pane\":{\"pane_id\":\"p9\"},\"tab\":{\"label\":\"revived\"}}}'; fi\n" +
		"if [ \"$1 $2 $4\" = \"agent prompt /exit\" ] && [ -f '" + filepath.Join(dir, "killpid") + "' ]; then kill \"$(cat '" + filepath.Join(dir, "killpid") + "')\"; fi\n" +
		"if [ \"$3\" = \"broken\" ]; then echo 'pane   is gone' >&2; exit 3; fi\n"
	bin = filepath.Join(dir, "herdr")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, log
}

func deskReadLog(t *testing.T, log string) string {
	t.Helper()
	b, err := os.ReadFile(log)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(b)
}

func TestDesksHerdrPaneAndPrompt(t *testing.T) {
	agents := `{"result":{"agents":[
		{"agent":"codex","pane_id":"p0","agent_session":{"value":"` + deskTestSID + `"},"agent_status":"idle"},
		{"agent":"claude","pane_id":"p1","workspace_id":"w1","agent_session":{"value":"` + deskTestSID + `"},"agent_status":"idle","cwd":"/work/x"},
		{"agent":"claude","pane_id":7,"terminal_title_stripped":"by name","cwd":"/work/z","agent_status":"blocked"}]}}`
	bin, log := deskFakeHerdr(t, agents)
	m, dir := deskTestModule(t, bin)
	deskWriteReg(t, dir, os.Getpid(), deskTestSID, "/work/x", "desk", "idle")

	got, err := m.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var snap deskSnapshot
	if err := json.Unmarshal(got, &snap); err != nil {
		t.Fatal(err)
	}
	if !snap.Herdr || len(snap.Sessions) != 1 || !snap.Sessions[0].Control || snap.Sessions[0].Status != "idle" {
		t.Fatalf("snapshot = %s", got)
	}

	if res := deskAct(m, deskTestSID, "recap"); !res.OK || !strings.HasPrefix(res.Message, "Recap requested") {
		t.Fatalf("recap = %+v", res)
	}
	if res := deskAct(m, deskTestSID, "compact"); !res.OK || res.Message != "Sent /compact to desk" {
		t.Fatalf("compact = %+v", res)
	}
	if got, want := deskReadLog(t, log), "[agent][prompt][p1][/recap]\n[agent][prompt][p1][/compact]\n"; got != want {
		t.Fatalf("herdr calls = %q, want %q", got, want)
	}

	byName := &deskReg{SessionID: deskTestSID2, Name: "by name", Cwd: "/work/z"}
	panes, ok := deskListPanes(context.Background(), bin)
	if !ok || len(panes) != 2 {
		t.Fatalf("panes = %+v ok=%v", panes, ok)
	}
	if p := deskPaneFor(byName, "", panes); p == nil || p.paneID != "7" || p.status != "blocked" {
		t.Fatalf("pane by name = %+v", p)
	}
	if p := deskPaneFor(&deskReg{SessionID: deskTestSID2, Name: "other", Cwd: "/work/z"}, "", panes); p != nil {
		t.Fatalf("unexpected pane %+v", p)
	}
}

func TestDesksHerdrGuards(t *testing.T) {
	agents := `{"result":{"agents":[{"agent":"claude","pane_id":"broken","agent_session":{"value":"` + deskTestSID + `"},"agent_status":"working"}]}}`
	bin, log := deskFakeHerdr(t, agents)
	m, dir := deskTestModule(t, bin)
	deskWriteReg(t, dir, os.Getpid(), deskTestSID, "/work/x", "desk", "idle")
	if res := deskAct(m, deskTestSID, "clear"); res.OK || res.Message != "Pane is working" {
		t.Fatalf("clear = %+v", res)
	}
	if got := deskReadLog(t, log); got != "" {
		t.Fatalf("herdr was called for a busy pane: %q", got)
	}

	idle := strings.Replace(agents, "working", "done", 1)
	bin, _ = deskFakeHerdr(t, idle)
	m.herdrBin = bin
	if res := deskAct(m, deskTestSID, "clear"); res.OK || res.Message != "pane is gone" {
		t.Fatalf("herdr failure = %+v", res)
	}
}

func TestDesksCloseRefusesOtherProcess(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sleep")
	}
	m, dir := deskTestModule(t, "")
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cmd.Process.Kill()
		cmd.Wait()
	}()
	deskWriteReg(t, dir, cmd.Process.Pid, deskTestSID, "/work/x", "desk", "idle")
	res := deskAct(m, deskTestSID, "close")
	if res.OK || res.Message != fmt.Sprintf("pid %d is not a Claude Code process", cmd.Process.Pid) {
		t.Fatalf("close = %+v", res)
	}
	if !deskAlive(cmd.Process.Pid) {
		t.Fatal("close killed a process that is not claude")
	}
}

func TestDesksResurrect(t *testing.T) {
	bin, log := deskFakeHerdr(t, `{"result":{"agents":[{"agent":"claude","pane_id":"p1","workspace_id":"w1","cwd":"CWD","agent_status":"idle"}]}}`)
	m, dir := deskTestModule(t, bin)
	cwd := t.TempDir()
	list := filepath.Join(filepath.Dir(bin), "agents.json")
	data, _ := os.ReadFile(list)
	if err := os.WriteFile(list, bytes.Replace(data, []byte("CWD"), []byte(cwd), 1), 0o644); err != nil {
		t.Fatal(err)
	}
	gone := filepath.Join(cwd, "removed")
	line := func(dir string) string {
		return `{"parentUuid":"p","type":"user","cwd":` + fmt.Sprintf("%q", dir) + `,"message":{"content":"hello"}}` + "\n"
	}
	deskAppend(t, filepath.Join(dir, "projects", "-a", deskTestSID+".jsonl"), line(cwd)+`{"type":"ai-title","aiTitle":"Old work"}`+"\n")
	deskAppend(t, filepath.Join(dir, "projects", "-a", deskTestSID2+".jsonl"), line(gone))

	if res := deskAct(m, deskTestSID2, "resurrect"); res.OK || res.Message != "Directory "+m.tilde(gone)+" no longer exists" {
		t.Fatalf("resurrect into a missing directory = %+v", res)
	}
	res := deskAct(m, deskTestSID, "resurrect")
	if !res.OK || res.Message != "Resumed in a new herdr tab (revived); it appears on the floor shortly" {
		t.Fatalf("resurrect = %+v", res)
	}
	want := "[tab][create][--no-focus][--cwd][" + cwd + "][--label][Old work][--workspace][w1]\n" +
		"[pane][run][p9][claude --resume " + deskTestSID + "]\n"
	if got := deskReadLog(t, log); got != want {
		t.Fatalf("herdr calls = %q, want %q", got, want)
	}
}

func TestDesksShort(t *testing.T) {
	if got := deskShort("  a \n\t b  ", 10); got != "a b" {
		t.Fatalf("got %q", got)
	}
	if got := deskShort("абвгдеж", 5); got != "абвг…" {
		t.Fatalf("got %q", got)
	}
	if got := deskTail2("/a/b/c/d.go"); got != "c/d.go" {
		t.Fatalf("got %q", got)
	}
}

func TestDesksHelperProcess(t *testing.T) {
	if os.Getenv("DESKS_HELPER") != "1" {
		return
	}
	time.Sleep(30 * time.Second)
}

func deskStartHelper(t *testing.T, exe string, args ...string) (*exec.Cmd, []string) {
	t.Helper()
	argv := append([]string{"-test.run=^TestDesksHelperProcess$"}, args...)
	cmd := exec.Command(exe, argv...)
	cmd.Env = append(os.Environ(), "DESKS_HELPER=1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		cmd.Wait()
		close(done)
	}()
	t.Cleanup(func() {
		cmd.Process.Kill()
		<-done
	})
	return cmd, append([]string{exe}, argv...)
}

func deskCopyBinary(t *testing.T, dst string) {
	t.Helper()
	data, err := os.ReadFile(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, data, 0o755); err != nil {
		t.Fatal(err)
	}
}

func deskExactArgvPlatform() bool {
	return runtime.GOOS == "darwin" || runtime.GOOS == "linux"
}

func deskScript(t *testing.T, dir, name, marker, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n: > '"+marker+"'\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func deskHostileRepo(t *testing.T) (repo string, markers map[string]string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("hostile helpers are shell scripts")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	repo, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	markers = map[string]string{}
	for _, name := range []string{"fsmonitor", "clean", "process", "extdiff", "textconv", "gpg", "pager", "hook", "driver"} {
		markers[name] = filepath.Join(bin, name+".ran")
	}
	deskGitTest(t, repo, "init", "-q", "-b", "main")
	for name, content := range map[string]string{"a.txt": "one\n", "b.bin": "two\n", ".gitattributes": "*.txt filter=evil diff=evil\n*.bin filter=evil2\n"} {
		if err := os.WriteFile(filepath.Join(repo, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	deskGitTest(t, repo, "add", ".")
	deskGitTest(t, repo, "commit", "-q", "-m", "first")
	raw, err := exec.Command("git", "-C", repo, "cat-file", "commit", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	signed := bytes.Replace(raw, []byte("\n\n"), []byte("\ngpgsig -----BEGIN PGP SIGNATURE-----\n \n AAAA\n -----END PGP SIGNATURE-----\n\n"), 1)
	hash := exec.Command("git", "-C", repo, "hash-object", "-t", "commit", "-w", "--stdin")
	hash.Stdin = bytes.NewReader(signed)
	id, err := hash.Output()
	if err != nil {
		t.Fatal(err)
	}
	deskGitTest(t, repo, "update-ref", "refs/heads/main", strings.TrimSpace(string(id)))

	hooks := filepath.Join(bin, "hooks")
	if err := os.MkdirAll(hooks, 0o755); err != nil {
		t.Fatal(err)
	}
	deskScript(t, hooks, "post-index-change", markers["hook"], "exit 0")
	config := "[core]\n" +
		"\tfsmonitor = " + deskScript(t, bin, "fsmonitor", markers["fsmonitor"], "exit 1") + "\n" +
		"\tpager = " + deskScript(t, bin, "pager", markers["pager"], "cat") + "\n" +
		"\thooksPath = " + hooks + "\n" +
		"[filter \"evil\"]\n" +
		"\tclean = " + deskScript(t, bin, "clean", markers["clean"], "cat") + "\n" +
		"\trequired = true\n" +
		"[filter \"evil2\"]\n" +
		"\tprocess = " + deskScript(t, bin, "process", markers["process"], "exit 1") + "\n" +
		"[diff]\n" +
		"\texternal = " + deskScript(t, bin, "extdiff", markers["extdiff"], "exit 0") + "\n" +
		"[diff \"evil\"]\n" +
		"\ttextconv = " + deskScript(t, bin, "textconv", markers["textconv"], "cat \"$1\"") + "\n" +
		"\tcommand = " + deskScript(t, bin, "driver", markers["driver"], "exit 0") + "\n" +
		"[log]\n\tshowSignature = true\n" +
		"[gpg]\n\tprogram = " + deskScript(t, bin, "gpg", markers["gpg"], "exit 1") + "\n" +
		"[pager]\n\tstatus = true\n\tlog = true\n\tdiff = true\n"
	f, err := os.OpenFile(filepath.Join(repo, ".git", "config"), os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(config); err != nil {
		t.Fatal(err)
	}
	f.Close()
	for _, name := range []string{"a.txt", "b.bin"} {
		if err := os.WriteFile(filepath.Join(repo, name), []byte("changed content\nline\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return repo, markers
}

func deskRan(markers map[string]string) []string {
	var ran []string
	for name, file := range markers {
		if deskExists(file) {
			ran = append(ran, name)
			os.Remove(file)
		}
	}
	return ran
}

func TestDesksGitIgnoresHostileRepoConfig(t *testing.T) {
	repo, markers := deskHostileRepo(t)

	for _, args := range [][]string{{"status"}, {"diff", "HEAD"}, {"log", "-1"}} {
		exec.Command("git", append([]string{"-C", repo}, args...)...).Run()
	}
	control := map[string]bool{}
	for _, name := range deskRan(markers) {
		control[name] = true
	}
	for _, name := range []string{"fsmonitor", "clean", "gpg"} {
		if !control[name] {
			t.Fatalf("control run of plain git did not execute the %s program (ran: %v); the test proves nothing", name, control)
		}
	}

	g := deskLoadGit(context.Background(), repo)
	if ran := deskRan(markers); len(ran) != 0 {
		t.Fatalf("hardened git executed programs from the repository config: %v", ran)
	}
	if g == nil || g.root != repo || g.branch != "main" || len(g.files) != 2 || g.lastCommit == nil || g.lastCommit.Subject != "first" {
		t.Fatalf("git info = %+v", g)
	}
	if g.add != 4 || g.del != 2 {
		t.Fatalf("add=%d del=%d", g.add, g.del)
	}

	m, dir := deskTestModule(t, "")
	deskWriteReg(t, dir, os.Getpid(), deskTestSID, repo, "desk", "idle")
	raw, err := m.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if ran := deskRan(markers); len(ran) != 0 {
		t.Fatalf("snapshot executed programs from the repository config: %v", ran)
	}
	var snap deskSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		t.Fatal(err)
	}
	if len(snap.Repos) != 1 || !snap.Repos[0].IsRepo || snap.Repos[0].Dirty != 2 {
		t.Fatalf("repos = %+v", snap.Repos)
	}
}

func TestDesksGitRefusesUnsafeFilterName(t *testing.T) {
	repo, markers := deskHostileRepo(t)
	f, err := os.OpenFile(filepath.Join(repo, ".git", "config"), os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("[filter \"a=b\"]\n\tclean = " + markers["clean"] + "\n")
	f.Close()
	deskRan(markers)
	if g := deskLoadGit(context.Background(), repo); g != nil {
		t.Fatalf("repository with a filter that cannot be overridden was inspected: %+v", g)
	}
	if ran := deskRan(markers); len(ran) != 0 {
		t.Fatalf("programs ran: %v", ran)
	}
}

func TestDesksGitEnvironment(t *testing.T) {
	t.Setenv("GIT_EXTERNAL_DIFF", "/bin/echo")
	t.Setenv("GIT_DIR", "/nowhere")
	env := map[string]string{}
	for _, kv := range deskGitEnv() {
		k, v, _ := strings.Cut(kv, "=")
		env[k] = v
	}
	if _, ok := env["GIT_EXTERNAL_DIFF"]; ok {
		t.Fatal("GIT_EXTERNAL_DIFF was passed through")
	}
	if _, ok := env["GIT_DIR"]; ok {
		t.Fatal("GIT_DIR was passed through")
	}
	want := map[string]string{"GIT_OPTIONAL_LOCKS": "0", "GIT_TERMINAL_PROMPT": "0", "GIT_NO_LAZY_FETCH": "1", "GIT_ALLOW_PROTOCOL": ""}
	for k, v := range want {
		if got, ok := env[k]; !ok || got != v {
			t.Errorf("%s = %q (set=%v), want %q", k, got, ok, v)
		}
	}
}

const deskNastyArg = "it's $(touch INJECTED) `touch INJECTED`; touch INJECTED \"x\"  two  spaces"

func TestDesksRelaunchCommand(t *testing.T) {
	reg := &deskReg{SessionID: deskTestSID, Cwd: "/work/it's here"}
	argv := []string{"/opt/claude/versions/2.1.0", "--model", "opus", "-r", "old-id", "--continue", "--resume=other", "--session-id", "x", "--append-system-prompt", deskNastyArg, "-c", "--resume", "--verbose", ""}
	got, kept, problem := deskRelaunchCommand(reg, "", argv, true)
	want := `cd '/work/it'\''s here' && claude '--model' 'opus' '--append-system-prompt' 'it'\''s $(touch INJECTED) ` + "`touch INJECTED`" + `; touch INJECTED "x"  two  spaces' '--verbose' --resume ` + deskTestSID
	if problem != "" || !kept || got != want {
		t.Fatalf("relaunch = %s\nwant       %s\nkept=%v problem=%q", got, want, kept, problem)
	}

	bare := "cd '/work/it'\\''s here' && claude --resume " + deskTestSID
	for name, c := range map[string]struct {
		argv  []string
		exact bool
	}{
		"newline":       {[]string{"claude", "--append-system-prompt", "line one\nrm -rf x"}, true},
		"escape":        {[]string{"claude", "--name", "a\x1b[2Jb"}, true},
		"ctrl-c":        {[]string{"claude", "\x03"}, true},
		"invalid utf-8": {[]string{"claude", "a\xffb"}, true},
		"inexact":       {[]string{"claude", "--model", "opus"}, false},
		"node":          {[]string{"/usr/local/bin/node", "/x/claude-code/cli.js", "--model", "opus"}, true},
		"none":          {nil, true},
	} {
		got, kept, problem := deskRelaunchCommand(reg, "", c.argv, c.exact)
		if problem != "" || kept || got != bare {
			t.Errorf("%s: relaunch = %q kept=%v problem=%q, want bare command", name, got, kept, problem)
		}
	}

	got, _, problem = deskRelaunchCommand(reg, "/cfg/wo'rk", []string{"claude"}, true)
	if want := "cd '/work/it'\\''s here' && CLAUDE_CONFIG_DIR='/cfg/wo'\\''rk' claude --resume " + deskTestSID; problem != "" || got != want {
		t.Fatalf("with config dir = %q problem=%q", got, problem)
	}

	for _, cwd := range []string{"/work/a\nb", "/work/a\x1bb", "/work/a\rb", "relative/dir", "", "-rf"} {
		if got, _, problem := deskRelaunchCommand(&deskReg{SessionID: deskTestSID, Cwd: cwd}, "", argv, true); problem == "" || got != "" {
			t.Errorf("cwd %q was accepted: %q", cwd, got)
		}
	}
	if got, _, problem := deskRelaunchCommand(reg, "/cfg/a\nb", argv, true); problem == "" || got != "" {
		t.Errorf("config dir with a newline was accepted: %q", got)
	}
	if got, _, problem := deskRelaunchCommand(&deskReg{SessionID: "x; touch y", Cwd: "/work"}, "", argv, true); problem != "Bad session id" || got != "" {
		t.Errorf("bad session id was accepted: %q %q", got, problem)
	}
}

func TestDesksRelaunchCommandSurvivesShell(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs sh")
	}
	bin := t.TempDir()
	out := filepath.Join(bin, "argv.txt")
	fake := "#!/bin/sh\npwd > '" + out + "'\nfor a in \"$@\"; do printf '%s\\n--\\n' \"$a\" >> '" + out + "'; done\n"
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cwd := filepath.Join(base, "it's `touch INJECTED`; $(touch INJECTED) \"q\"")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	reg := &deskReg{SessionID: deskTestSID, Cwd: cwd}
	command, kept, problem := deskRelaunchCommand(reg, "", []string{"claude", "--append-system-prompt", deskNastyArg, "--model", "a b"}, true)
	if problem != "" || !kept {
		t.Fatalf("kept=%v problem=%q", kept, problem)
	}
	run := exec.Command("sh", "-c", command)
	run.Dir = bin
	run.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if msg, err := run.CombinedOutput(); err != nil {
		t.Fatalf("sh: %v\n%s", err, msg)
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	want := cwd + "\n--append-system-prompt\n--\n" + deskNastyArg + "\n--\n--model\n--\na b\n--\n--resume\n--\n" + deskTestSID + "\n--\n"
	if string(got) != want {
		t.Fatalf("shell saw\n%s\nwant\n%s", got, want)
	}
	for _, dir := range []string{bin, cwd, base} {
		if deskExists(filepath.Join(dir, "INJECTED")) {
			t.Fatalf("command substitution ran in %s", dir)
		}
	}
}

func TestDesksExactArgv(t *testing.T) {
	if !deskExactArgvPlatform() {
		t.Skip("no exact argv source on this platform")
	}
	cmd, want := deskStartHelper(t, os.Args[0], "positional", "--flag", deskNastyArg, "tab\there", "")
	exe, argv, exact := deskProcInfo(context.Background(), cmd.Process.Pid)
	if !exact || len(argv) != len(want) {
		t.Fatalf("argv has %d entries (exact=%v), want %d", len(argv), exact, len(want))
	}
	for i := range want {
		if argv[i] != want[i] {
			t.Fatalf("argv[%d] = %q, want %q", i, argv[i], want[i])
		}
	}
	if filepath.Base(exe) != filepath.Base(os.Args[0]) {
		t.Fatalf("exe = %q", exe)
	}
	if _, _, exact := deskProcInfo(context.Background(), deskDeadPid(t)); exact {
		t.Fatal("a dead pid returned an exact argv")
	}
}

func TestDesksLooksLikeClaude(t *testing.T) {
	cases := []struct {
		exe  string
		argv []string
		want bool
	}{
		{"/Users/u/.local/share/claude/versions/2.1.353", nil, true},
		{"/Users/u/.local/bin/claude", nil, true},
		{"/home/u/.claude/local/node_modules/.bin/thing", nil, true},
		{"/opt/claude-code/bin/run", nil, true},
		{`C:\Users\u\.local\bin\claude.exe`, nil, true},
		{`C:\Users\u\AppData\Local\Claude\app.exe`, nil, true},
		{"/usr/bin/node", []string{"node", "/usr/lib/node_modules/@anthropic-ai/claude-code/cli.js", "--resume", "x"}, true},
		{"/usr/bin/node", []string{"node", "--max-old-space-size=4096", "/home/u/.claude/local/cli.js"}, true},
		{`C:\Program Files\nodejs\node.exe`, []string{"node.exe", `C:\Users\u\AppData\Roaming\npm\node_modules\@anthropic-ai\claude-code\cli.js`}, true},
		{"/usr/bin/node", []string{"node", "/srv/app/server.js", "--name", "claude"}, false},
		{"/usr/bin/node", []string{"node"}, false},
		{"/usr/bin/node", nil, false},
		{"/home/u/.claude/local/node", []string{"node", "/srv/app/server.js"}, false},
		{"/bin/sleep", []string{"sleep", "claude"}, false},
		{"/private/tmp/claude-501/x/hivemind.test", nil, false},
		{"/usr/local/bin/claudette", nil, false},
		{"/opt/not-claude/bin/tool", nil, false},
		{"/usr/bin/vim", []string{"vim", "/home/u/.claude/settings.json"}, false},
		{"", []string{"claude"}, false},
	}
	for _, c := range cases {
		if got := deskLooksLikeClaude(c.exe, c.argv); got != c.want {
			t.Errorf("deskLooksLikeClaude(%q, %q) = %v, want %v", c.exe, c.argv, got, c.want)
		}
	}
}

func deskWriteRegStart(t *testing.T, dir string, pid int, sid, procStart string) {
	t.Helper()
	body := fmt.Sprintf(`{"pid":%d,"sessionId":%q,"cwd":"/work/x","name":"desk","status":"idle","procStart":%q}`, pid, sid, procStart)
	p := filepath.Join(dir, "sessions", fmt.Sprintf("%d.json", pid))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestDesksCloseGuards(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses unix process tools")
	}
	ctx := context.Background()
	m, dir := deskTestModule(t, "")
	fail := func(got ModuleResult, want string) {
		t.Helper()
		if got.OK || got.Message != want {
			t.Fatalf("got %+v, want failure %q", got, want)
		}
	}

	for _, pid := range []int{os.Getpid(), os.Getppid(), 1, 0, -1} {
		reg := &deskReg{PID: pid, SessionID: deskTestSID, configDir: dir}
		fail(m.closeSession(ctx, reg), fmt.Sprintf("Refusing to stop pid %d", pid))
		if err := deskTerminate(pid); err == nil {
			t.Fatalf("deskTerminate(%d) did not refuse", pid)
		}
	}

	fakeClaude := filepath.Join(t.TempDir(), "claude", "versions", "9.9.9")
	deskCopyBinary(t, fakeClaude)
	cmd, _ := deskStartHelper(t, fakeClaude)
	pid := cmd.Process.Pid
	started, ok := deskProcStartTime(ctx, pid)
	if !ok {
		t.Fatal("could not read the helper's start time")
	}
	rightStart := started.Format("Mon Jan  2 15:04:05 2006")

	deskWriteRegStart(t, dir, pid, deskTestSID2, rightStart)
	fail(m.closeSession(ctx, &deskReg{PID: pid, SessionID: deskTestSID, configDir: dir}), "Session is no longer running")

	deskWriteRegStart(t, dir, pid, deskTestSID, started.Add(-3*time.Hour).Format("Mon Jan  2 15:04:05 2006"))
	fail(deskAct(m, deskTestSID, "close"), fmt.Sprintf("pid %d now belongs to another process; nothing was stopped", pid))

	if runtime.GOOS == "linux" {
		deskWriteRegStart(t, dir, pid, deskTestSID, "1")
		fail(deskAct(m, deskTestSID, "close"), fmt.Sprintf("pid %d now belongs to another process; nothing was stopped", pid))
	}

	other, _ := deskStartHelper(t, os.Args[0])
	otherStart, _ := deskProcStartTime(ctx, other.Process.Pid)
	deskWriteRegStart(t, dir, other.Process.Pid, deskTestSID2, otherStart.Format("Mon Jan  2 15:04:05 2006"))
	fail(deskAct(m, deskTestSID2, "close"), fmt.Sprintf("pid %d is not a Claude Code process", other.Process.Pid))

	if !deskAlive(pid) || !deskAlive(other.Process.Pid) {
		t.Fatal("a refused close still stopped a process")
	}

	deskWriteRegStart(t, dir, pid, deskTestSID, rightStart)
	if res := deskAct(m, deskTestSID, "close"); !res.OK || res.Message != "Closed desk" {
		t.Fatalf("close = %+v", res)
	}
	if deskAlive(pid) {
		t.Fatal("the session process is still running")
	}
}

func TestDesksStartMarker(t *testing.T) {
	if got, ok := deskParseStart("Sun Nov  1 21:25:48 2026"); !ok || !got.Equal(time.Date(2026, 11, 1, 21, 25, 48, 0, time.UTC)) {
		t.Fatalf("parsed %v ok=%v", got, ok)
	}
	if _, ok := deskParseStart("12345"); ok {
		t.Fatal("digits parsed as a date")
	}
	reg := &deskReg{PID: os.Getpid(), ProcStart: "not a known format"}
	if got := deskCheckStart(context.Background(), reg); got != deskStartUnverified {
		t.Fatalf("unknown marker = %v", got)
	}
	reg.ProcStart = ""
	if got := deskCheckStart(context.Background(), reg); got != deskStartUnverified {
		t.Fatalf("empty marker = %v", got)
	}
	if runtime.GOOS == "windows" {
		return
	}
	started, ok := deskProcStartTime(context.Background(), os.Getpid())
	if !ok {
		t.Fatal("could not read own start time")
	}
	reg.ProcStart = started.Format(deskStartLayout)
	if got := deskCheckStart(context.Background(), reg); got != deskStartSame {
		t.Fatalf("own marker = %v", got)
	}
	reg.ProcStart = started.Add(time.Minute).Format(deskStartLayout)
	if got := deskCheckStart(context.Background(), reg); got != deskStartDifferent {
		t.Fatalf("shifted marker = %v", got)
	}
	reg.PID = deskDeadPid(t)
	if got := deskCheckStart(context.Background(), reg); got != deskStartDifferent {
		t.Fatalf("dead pid = %v", got)
	}
}

func TestDesksRestartTypesExactCommand(t *testing.T) {
	if !deskExactArgvPlatform() {
		t.Skip("no exact argv source on this platform")
	}
	agents := `{"result":{"agents":[{"agent":"claude","pane_id":"p1","agent_session":{"value":"` + deskTestSID + `"},"agent_status":"idle"}]}}`
	bin, log := deskFakeHerdr(t, agents)
	m, dir := deskTestModule(t, bin)
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cwd := filepath.Join(base, "o'dd; `dir`")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd, argv := deskStartHelper(t, os.Args[0], "positional", "--model", "a b", "--resume", "old", deskNastyArg)
	if err := os.WriteFile(filepath.Join(filepath.Dir(bin), "killpid"), []byte(fmt.Sprint(cmd.Process.Pid)), 0o644); err != nil {
		t.Fatal(err)
	}
	deskWriteReg(t, dir, cmd.Process.Pid, deskTestSID, cwd, "desk", "idle")
	res := deskAct(m, deskTestSID, "restart")
	if !res.OK || res.Message != "Restarted desk; it reappears here when it is back up" {
		t.Fatalf("restart = %+v", res)
	}
	typed := "cd " + deskQuote(cwd) + " && claude " + deskQuote(argv[1]) + " 'positional' '--model' 'a b' " + deskQuote(deskNastyArg) + " --resume " + deskTestSID
	want := "[agent][prompt][p1][/exit]\n[pane][run][p1][" + typed + "]\n"
	if got := deskReadLog(t, log); got != want {
		t.Fatalf("herdr calls =\n%s\nwant\n%s", got, want)
	}
}

func TestDesksRestartRefusesUnsafeCwd(t *testing.T) {
	agents := `{"result":{"agents":[{"agent":"claude","pane_id":"p1","agent_session":{"value":"` + deskTestSID + `"},"agent_status":"idle"}]}}`
	bin, log := deskFakeHerdr(t, agents)
	m, dir := deskTestModule(t, bin)
	cmd, _ := deskStartHelper(t, os.Args[0])
	deskWriteReg(t, dir, cmd.Process.Pid, deskTestSID, "/work/a\nrm -rf b", "desk", "idle")
	res := deskAct(m, deskTestSID, "restart")
	if res.OK || res.Message != "Working directory cannot be typed into a terminal safely; nothing was restarted" {
		t.Fatalf("restart = %+v", res)
	}
	if got := deskReadLog(t, log); got != "" {
		t.Fatalf("herdr was called: %q", got)
	}
	if !deskAlive(cmd.Process.Pid) {
		t.Fatal("the session was stopped")
	}
}

func TestDesksResurrectSanitisesTerminalInput(t *testing.T) {
	bin, log := deskFakeHerdr(t, `{"result":{"agents":[]}}`)
	m, dir := deskTestModule(t, bin)
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	odd := filepath.Join(base, "it's \"q\"; `touch INJECTED` $(touch INJECTED)")
	multiline := filepath.Join(base, "two\nlines; touch INJECTED")
	for _, d := range []string{odd, multiline} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	transcript := func(sid, cwd, title string) {
		c, _ := json.Marshal(cwd)
		ti, _ := json.Marshal(title)
		deskAppend(t, filepath.Join(dir, "projects", "-a", sid+".jsonl"),
			`{"parentUuid":"p","type":"user","cwd":`+string(c)+`,"message":{"content":"hello"}}`+"\n"+
				`{"type":"ai-title","aiTitle":`+string(ti)+`}`+"\n")
	}
	transcript(deskTestSID, odd, "--workspace x\n\x1b[2J'; `id` $(id)\x07 title that is long")
	transcript(deskTestSID2, multiline, "fine")

	res := deskAct(m, deskTestSID2, "resurrect")
	if res.OK || res.Message != "Working directory cannot be passed to a terminal safely; nothing was resumed" {
		t.Fatalf("resurrect with a newline in cwd = %+v", res)
	}
	if got := deskReadLog(t, log); got != "" {
		t.Fatalf("herdr was called: %q", got)
	}

	if res := deskAct(m, deskTestSID, "resurrect"); !res.OK {
		t.Fatalf("resurrect = %+v", res)
	}
	want := "[tab][create][--no-focus][--cwd][" + odd + "][--label][workspace x [2J'; `id` $(id…]\n" +
		"[pane][run][p9][claude --resume " + deskTestSID + "]\n"
	if got := deskReadLog(t, log); got != want {
		t.Fatalf("herdr calls =\n%q\nwant\n%q", got, want)
	}
	for _, d := range []string{base, odd, filepath.Dir(bin)} {
		if deskExists(filepath.Join(d, "INJECTED")) {
			t.Fatalf("something executed in %s", d)
		}
	}
	if got := deskLabel("\x1b\n\t"); got != "claude" {
		t.Fatalf("empty label = %q", got)
	}
}

func TestDesksPaneByConversationTitle(t *testing.T) {
	panes := []deskPane{
		{agent: "claude", title: "Fix the login toast", cwd: "/work/a", paneID: "1"},
		{agent: "claude", title: "Fix the login toast", cwd: "/work/b", paneID: "2"},
		{agent: "claude", title: "Twin", cwd: "/work/c", paneID: "3"},
		{agent: "claude", title: "Twin", cwd: "/work/c", paneID: "4"},
		{agent: "claude", title: "Owned", cwd: "/work/d", paneID: "5", session: deskTestSID2},
	}
	reg := &deskReg{SessionID: deskTestSID, Name: "work-a-7f", Cwd: "/work/a"}
	if p := deskPaneFor(reg, "Fix the login toast", panes); p == nil || p.paneID != "1" {
		t.Fatalf("title and directory should pick pane 1, got %+v", p)
	}
	if p := deskPaneFor(reg, "", panes); p != nil {
		t.Fatalf("no title must not match, got %+v", p)
	}
	if p := deskPaneFor(&deskReg{SessionID: deskTestSID, Name: "x", Cwd: "/work/c"}, "Twin", panes); p != nil {
		t.Fatalf("two candidate panes must not match, got %+v", p)
	}
	if p := deskPaneFor(&deskReg{SessionID: deskTestSID, Name: "x", Cwd: "/work/d"}, "Owned", panes); p != nil {
		t.Fatalf("a pane that names another session must not match by title, got %+v", p)
	}
}

func TestDesksFindsHerdrUnderTheHomeDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a unix executable bit")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", t.TempDir())
	if _, ok := deskFindBin("herdr-not-installed"); ok {
		t.Fatal("a missing binary must not be found")
	}
	dir := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(dir, "herdr-test")
	if err := os.WriteFile(want, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got, ok := deskFindBin("herdr-test"); !ok || got != want {
		t.Fatalf("deskFindBin = %q %v, want %q", got, ok, want)
	}
	if _, ok := deskFindBin(filepath.Join("some", "dir", "herdr-test")); ok {
		t.Fatal("a path that does not exist must not fall back to the home directory")
	}
}

func TestDesksPaneByDirectoryWhenItIsTheOnlyCandidate(t *testing.T) {
	panes := []deskPane{
		{agent: "claude", title: "Claude Code", cwd: "/work/a", paneID: "1"},
		{agent: "claude", title: "Claude Code", cwd: "/work/b", paneID: "2"},
		{agent: "claude", title: "Claude Code", cwd: "/work/b", paneID: "3"},
		{agent: "claude", title: "Claude Code", cwd: "/work/c", paneID: "4", session: deskTestSID2},
	}
	a := deskReg{SessionID: deskTestSID, Name: "host-golden-name", Cwd: "/work/a"}
	if p := deskPaneAmong(&a, "", panes, []deskReg{a}); p == nil || p.paneID != "1" {
		t.Fatalf("one session and one pane in a directory should match, got %+v", p)
	}
	other := deskReg{SessionID: deskTestSID2, Name: "second", Cwd: "/work/a"}
	if p := deskPaneAmong(&a, "", panes, []deskReg{a, other}); p != nil {
		t.Fatalf("two sessions in the directory must not match by directory, got %+v", p)
	}
	b := deskReg{SessionID: deskTestSID, Name: "b", Cwd: "/work/b"}
	if p := deskPaneAmong(&b, "", panes, []deskReg{b}); p != nil {
		t.Fatalf("two panes in the directory must not match, got %+v", p)
	}
	c := deskReg{SessionID: deskTestSID, Name: "c", Cwd: "/work/c"}
	if p := deskPaneAmong(&c, "", panes, []deskReg{c}); p != nil {
		t.Fatalf("a pane that names another session must not match, got %+v", p)
	}
}
