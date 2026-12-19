package main

import (
	"errors"
	"strings"
	"testing"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	cfg := ServerConfig{DataDir: t.TempDir(), Token: "testtoken", MaxTaskAgeDays: 30, MaxOutputMB: 1}
	store, err := NewStore(cfg)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	t.Cleanup(func() { store.Close() })
	return store
}

func mustAgent(t *testing.T, s *Store, name string, tags ...string) Agent {
	t.Helper()
	ag, err := s.UpsertAgent(Agent{Name: name, Hostname: name + ".local", OS: "linux", Arch: "amd64",
		Tags: tags, Runners: []string{runnerShell, runnerClaude}})
	if err != nil {
		t.Fatalf("UpsertAgent(%s): %v", name, err)
	}
	return ag
}

func mustTask(t *testing.T, s *Store, task Task) Task {
	t.Helper()
	created, err := s.CreateTask(task)
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	return created
}

func TestUpsertAgentKeepsIdentity(t *testing.T) {
	s := newTestStore(t)
	first := mustAgent(t, s, "mac", "metal")
	second, err := s.UpsertAgent(Agent{Name: "mac", Hostname: "new.local", Tags: []string{"metal", "fast"}})
	if err != nil {
		t.Fatalf("re-upsert: %v", err)
	}
	if second.ID != first.ID {
		t.Errorf("re-register changed id: %s → %s", first.ID, second.ID)
	}
	if second.Hostname != "new.local" || len(second.Tags) != 2 {
		t.Errorf("re-register did not update fields: %+v", second)
	}
	agents, _ := s.ListAgents()
	if len(agents) != 1 {
		t.Errorf("expected 1 agent after re-register, got %d", len(agents))
	}
}

func TestTaskLifecycle(t *testing.T) {
	s := newTestStore(t)
	ag := mustAgent(t, s, "worker")
	task := mustTask(t, s, Task{Prompt: "do things"})

	if task.Status != statusQueued || task.PermissionMode != "acceptEdits" || task.TimeoutSec != 3600 {
		t.Fatalf("unexpected defaults: %+v", task)
	}

	// Illegal transitions from queued.
	if err := s.StartTask(task.ID, ag.ID); !errors.Is(err, errConflict) {
		t.Errorf("start before claim: want errConflict, got %v", err)
	}
	if err := s.CompleteTask(task.ID, ag.ID, statusSucceeded, nil, "", ""); !errors.Is(err, errConflict) {
		t.Errorf("complete before claim: want errConflict, got %v", err)
	}

	claimed, ok, err := s.ClaimNext(ag.ID)
	if err != nil || !ok {
		t.Fatalf("claim: ok=%v err=%v", ok, err)
	}
	if claimed.ID != task.ID || claimed.Status != statusClaimed || claimed.AgentName != "worker" {
		t.Fatalf("unexpected claim: %+v", claimed)
	}

	// Second claim finds nothing.
	if _, ok, _ := s.ClaimNext(ag.ID); ok {
		t.Error("second claim should find nothing")
	}

	if err := s.StartTask(task.ID, "wrong-agent"); !errors.Is(err, errConflict) {
		t.Errorf("start by wrong agent: want errConflict, got %v", err)
	}
	if err := s.StartTask(task.ID, ag.ID); err != nil {
		t.Fatalf("start: %v", err)
	}

	exit := 0
	if err := s.CompleteTask(task.ID, ag.ID, statusSucceeded, &exit, "answer", ""); err != nil {
		t.Fatalf("complete: %v", err)
	}
	final, _ := s.GetTask(task.ID)
	if final.Status != statusSucceeded || final.ResultText != "answer" || final.ExitCode == nil || *final.ExitCode != 0 {
		t.Errorf("unexpected final task: %+v", final)
	}
	if err := s.CompleteTask(task.ID, ag.ID, statusFailed, nil, "", ""); !errors.Is(err, errConflict) {
		t.Errorf("double complete: want errConflict, got %v", err)
	}
	if err := s.CompleteTask(task.ID, ag.ID, "queued", nil, "", ""); !errors.Is(err, errConflict) {
		t.Errorf("complete with non-terminal status: want errConflict, got %v", err)
	}
}

func TestClaimRouting(t *testing.T) {
	s := newTestStore(t)
	plain := mustAgent(t, s, "plain")
	tagged := mustAgent(t, s, "tagged", "gpu", "linux")

	needsGPU := mustTask(t, s, Task{Prompt: "train", TargetTags: []string{"gpu"}})
	forPlain := mustTask(t, s, Task{Prompt: "hi", TargetName: "plain"})

	// plain lacks the gpu tag and is not targeted by needsGPU: it gets forPlain.
	got, ok, err := s.ClaimNext(plain.ID)
	if err != nil || !ok || got.ID != forPlain.ID {
		t.Fatalf("plain claim: ok=%v err=%v got=%+v", ok, err, got)
	}
	// tagged is not "plain", so only needsGPU matches.
	got, ok, err = s.ClaimNext(tagged.ID)
	if err != nil || !ok || got.ID != needsGPU.ID {
		t.Fatalf("tagged claim: ok=%v err=%v got=%+v", ok, err, got)
	}

	// A task requiring a tag nobody has stays queued.
	mustTask(t, s, Task{Prompt: "x", TargetTags: []string{"windows"}})
	if _, ok, _ := s.ClaimNext(plain.ID); ok {
		t.Error("plain should not claim windows-tagged task")
	}
	if _, ok, _ := s.ClaimNext(tagged.ID); ok {
		t.Error("tagged should not claim windows-tagged task")
	}

	// Targeted tasks queue for offline agents rather than failing.
	other := mustTask(t, s, Task{Prompt: "later", TargetName: "tagged"})
	got, ok, _ = s.ClaimNext(tagged.ID)
	if !ok || got.ID != other.ID {
		t.Fatalf("targeted claim: ok=%v got=%+v", ok, got)
	}
}

// The account guard is asymmetric by design: a machine with an accept policy
// runs only tasks labeled for it, while open machines run anything, labeled
// tasks included.
func TestClaimAccountGuard(t *testing.T) {
	s := newTestStore(t)
	guarded, err := s.UpsertAgent(Agent{Name: "guarded-box", Account: "work",
		AcceptAccounts: []string{"work"}, Runners: []string{runnerShell, runnerClaude}})
	if err != nil {
		t.Fatal(err)
	}
	open, err := s.UpsertAgent(Agent{Name: "open-box", Account: "personal",
		Runners: []string{runnerShell, runnerClaude}})
	if err != nil {
		t.Fatal(err)
	}

	personalTask := mustTask(t, s, Task{Prompt: "tidy up", TargetAccount: "personal"})
	unlabeled := mustTask(t, s, Task{Prompt: "one-off"})
	workTask := mustTask(t, s, Task{Prompt: "review the repo", TargetAccount: "work"})

	// The guarded machine skips the personal and unlabeled tasks (both older)
	// and takes only the work-labeled one.
	got, ok, err := s.ClaimNext(guarded.ID)
	if err != nil || !ok || got.ID != workTask.ID {
		t.Fatalf("guarded claim: ok=%v err=%v got=%+v", ok, err, got)
	}
	if got, ok, _ := s.ClaimNext(guarded.ID); ok {
		t.Fatalf("guarded machine claimed a non-work task: %+v", got)
	}

	// The open machine runs everything left — and would have taken the work
	// task too, had it claimed first. (Same-second tasks tie on created_at and
	// order by random id, so assert the set, not the order.)
	claimed := map[string]bool{}
	for i := 0; i < 2; i++ {
		got, ok, err := s.ClaimNext(open.ID)
		if err != nil || !ok {
			t.Fatalf("open claim %d: ok=%v err=%v", i+1, ok, err)
		}
		claimed[got.ID] = true
	}
	if !claimed[personalTask.ID] || !claimed[unlabeled.ID] {
		t.Fatalf("open machine should have claimed personal+unlabeled, got %v", claimed)
	}

	// The guard composes with tags rather than overriding them.
	mustTask(t, s, Task{Prompt: "work + gpu", TargetAccount: "work", TargetTags: []string{"gpu"}})
	if _, ok, _ := s.ClaimNext(guarded.ID); ok {
		t.Error("guarded machine lacks the gpu tag but claimed the task anyway")
	}
}

func TestAcceptsAccount(t *testing.T) {
	cases := []struct {
		policy []string
		label  string
		want   bool
	}{
		{nil, "", true},                       // no policy: runs anything
		{nil, "work", true},                   // no policy: labeled tasks too
		{[]string{"work"}, "work", true},      // guarded: matching label
		{[]string{"work"}, "personal", false}, // guarded: wrong label
		{[]string{"work"}, "", false},         // guarded: unclassified refused
		{[]string{"a", "b"}, "b", true},       // multiple labels accepted
	}
	for _, c := range cases {
		if got := acceptsAccount(c.policy, c.label); got != c.want {
			t.Errorf("acceptsAccount(%v, %q) = %v, want %v", c.policy, c.label, got, c.want)
		}
	}
}

func TestClaimRunnerRouting(t *testing.T) {
	s := newTestStore(t)
	shellOnly, err := s.UpsertAgent(Agent{Name: "no-claude", Runners: []string{runnerShell}})
	if err != nil {
		t.Fatal(err)
	}
	full, err := s.UpsertAgent(Agent{Name: "full", Runners: []string{runnerShell, runnerClaude}})
	if err != nil {
		t.Fatal(err)
	}

	claudeTask := mustTask(t, s, Task{Prompt: "think"}) // runner defaults to claude
	if claudeTask.Runner != runnerClaude {
		t.Fatalf("default runner: %q", claudeTask.Runner)
	}
	shellTask := mustTask(t, s, Task{Prompt: "uname -a", Runner: runnerShell})

	// The shell-only machine skips the claude task and takes the shell one.
	got, ok, err := s.ClaimNext(shellOnly.ID)
	if err != nil || !ok || got.ID != shellTask.ID {
		t.Fatalf("shell-only claim: ok=%v err=%v got=%+v", ok, err, got)
	}
	// The full machine can take the claude task.
	got, ok, err = s.ClaimNext(full.ID)
	if err != nil || !ok || got.ID != claudeTask.ID {
		t.Fatalf("full claim: ok=%v err=%v got=%+v", ok, err, got)
	}
}

func TestCancelTask(t *testing.T) {
	s := newTestStore(t)
	ag := mustAgent(t, s, "worker")

	// Queued → cancelled outright.
	queued := mustTask(t, s, Task{Prompt: "a"})
	got, direct, err := s.CancelTask(queued.ID)
	if err != nil || !direct || got.Status != statusCancelled {
		t.Fatalf("cancel queued: direct=%v err=%v status=%s", direct, err, got.Status)
	}

	// Running → flagged for the agent.
	running := mustTask(t, s, Task{Prompt: "b"})
	if _, ok, _ := s.ClaimNext(ag.ID); !ok {
		t.Fatal("claim failed")
	}
	if err := s.StartTask(running.ID, ag.ID); err != nil {
		t.Fatalf("start: %v", err)
	}
	got, direct, err = s.CancelTask(running.ID)
	if err != nil || direct || !got.CancelRequested {
		t.Fatalf("cancel running: direct=%v err=%v task=%+v", direct, err, got)
	}
	ids, err := s.CancelRequestedIDs(ag.ID)
	if err != nil || len(ids) != 1 || ids[0] != running.ID {
		t.Fatalf("CancelRequestedIDs: %v %v", ids, err)
	}

	// Finished → conflict.
	if err := s.CompleteTask(running.ID, ag.ID, statusCancelled, nil, "", "stopped"); err != nil {
		t.Fatalf("complete: %v", err)
	}
	if _, _, err := s.CancelTask(running.ID); !errors.Is(err, errConflict) {
		t.Errorf("cancel finished: want errConflict, got %v", err)
	}
}

func TestTaskIDPrefixLookup(t *testing.T) {
	s := newTestStore(t)
	task := mustTask(t, s, Task{Prompt: "x"})
	got, err := s.GetTask(task.ID[:8])
	if err != nil || got.ID != task.ID {
		t.Fatalf("prefix lookup: %v", err)
	}
	if _, err := s.GetTask("ffffffff"); err == nil {
		t.Error("lookup of unknown prefix should fail")
	}
}

func TestFailLostAndRequeueStale(t *testing.T) {
	s := newTestStore(t)
	ag := mustAgent(t, s, "worker")

	runningTask := mustTask(t, s, Task{Prompt: "running"})
	if _, ok, _ := s.ClaimNext(ag.ID); !ok {
		t.Fatal("claim failed")
	}
	if err := s.StartTask(runningTask.ID, ag.ID); err != nil {
		t.Fatal(err)
	}
	mustTask(t, s, Task{Prompt: "claimed only"})
	if _, ok, _ := s.ClaimNext(ag.ID); !ok {
		t.Fatal("second claim failed")
	}

	// Nothing is stale yet: cutoffs in the past.
	if failed, _ := s.FailLostTasks(0); len(failed) != 0 {
		t.Errorf("premature fail: %+v", failed)
	}

	// Simulate the agent going silent long ago.
	if _, err := s.db.Exec(`UPDATE agents SET last_seen = 1 WHERE id = ?`, ag.ID); err != nil {
		t.Fatal(err)
	}
	failed, err := s.FailLostTasks(100)
	if err != nil || len(failed) != 2 {
		t.Fatalf("FailLostTasks: n=%d err=%v", len(failed), err)
	}
	for _, f := range failed {
		if f.Status != statusFailed || f.Error != "agent lost" {
			t.Errorf("lost task not failed: %+v", f)
		}
	}

	// Requeue: a claimed-but-never-started task with an old claimed_at.
	stale := mustTask(t, s, Task{Prompt: "stale claim"})
	if _, err := s.db.Exec(`UPDATE agents SET last_seen = ? WHERE id = ?`, int64(1<<40), ag.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.ClaimNext(ag.ID); !ok {
		t.Fatal("claim failed")
	}
	if _, err := s.db.Exec(`UPDATE tasks SET claimed_at = 1 WHERE id = ?`, stale.ID); err != nil {
		t.Fatal(err)
	}
	requeued, err := s.RequeueStaleClaims(100)
	if err != nil || len(requeued) != 1 || requeued[0].Status != statusQueued {
		t.Fatalf("RequeueStaleClaims: %+v err=%v", requeued, err)
	}
	if requeued[0].AgentID != "" {
		t.Errorf("requeued task kept agent_id %q", requeued[0].AgentID)
	}
}

func TestAppendOutputIdempotentAndCapped(t *testing.T) {
	s := newTestStore(t) // MaxOutputMB = 1
	task := mustTask(t, s, Task{Prompt: "x"})

	stored, err := s.AppendOutput(task.ID, 1, "hello\n")
	if err != nil || !stored {
		t.Fatalf("append: stored=%v err=%v", stored, err)
	}
	// Duplicate seq is ignored.
	stored, err = s.AppendOutput(task.ID, 1, "dup\n")
	if err != nil || stored {
		t.Fatalf("dup append: stored=%v err=%v", stored, err)
	}

	// Blow past the 1MB cap: a truncation marker replaces the overflowing chunk…
	big := strings.Repeat("a", 700<<10)
	if stored, _ = s.AppendOutput(task.ID, 2, big); !stored {
		t.Fatal("first big chunk should store")
	}
	if stored, _ = s.AppendOutput(task.ID, 3, big); !stored {
		t.Fatal("overflowing chunk should store the truncation marker")
	}
	// …and everything after is dropped.
	if stored, _ = s.AppendOutput(task.ID, 4, "more"); stored {
		t.Error("chunk after cap should be dropped")
	}

	chunks, err := s.GetOutput(task.ID, 0)
	if err != nil || len(chunks) != 3 {
		t.Fatalf("GetOutput: n=%d err=%v", len(chunks), err)
	}
	if !strings.Contains(chunks[2].Chunk, "output truncated") {
		t.Errorf("expected truncation marker, got %q", chunks[2].Chunk[:60])
	}
	// Incremental read.
	tail, _ := s.GetOutput(task.ID, 2)
	if len(tail) != 1 || tail[0].Seq != 3 {
		t.Errorf("after=2 read: %+v", tail)
	}
}

func TestSubset(t *testing.T) {
	cases := []struct {
		need, have []string
		want       bool
	}{
		{nil, nil, true},
		{[]string{}, []string{"a"}, true},
		{[]string{"a"}, []string{"a", "b"}, true},
		{[]string{"a", "b"}, []string{"a"}, false},
		{[]string{"a"}, nil, false},
	}
	for _, c := range cases {
		if got := subset(c.need, c.have); got != c.want {
			t.Errorf("subset(%v, %v) = %v, want %v", c.need, c.have, got, c.want)
		}
	}
}

// The server runs under ProtectSystem=strict with no writable /tmp, so the
// store must never need a temp directory: temp_store stays in memory and the
// unfiltered task list sorts by index rather than spilling.
func TestStoreNeedsNoTempDir(t *testing.T) {
	s := newTestStore(t)
	var mode int
	if err := s.db.QueryRow(`PRAGMA temp_store`).Scan(&mode); err != nil {
		t.Fatal(err)
	}
	if mode != 2 {
		t.Fatalf("temp_store = %d, want 2 (MEMORY)", mode)
	}
	big := strings.Repeat("x", 64<<10)
	for i := 0; i < 64; i++ {
		if _, err := s.CreateTask(Task{Prompt: big}); err != nil {
			t.Fatal(err)
		}
	}
	tasks, err := s.ListTasks("", "", 100)
	if err != nil {
		t.Fatalf("list 4MB of tasks: %v", err)
	}
	if len(tasks) != 64 {
		t.Fatalf("got %d tasks, want 64", len(tasks))
	}
}

// A list row is a summary: prompt excerpt, no result. The full record comes
// from GetTask.
func TestListTasksSummarises(t *testing.T) {
	s := newTestStore(t)
	long := strings.Repeat("é", listPromptChars+50)
	created, err := s.CreateTask(Task{Prompt: long})
	if err != nil {
		t.Fatal(err)
	}
	ag, _ := s.UpsertAgent(Agent{Name: "a1", Runners: []string{runnerClaude}})
	if _, _, err := s.ClaimNext(ag.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateTask(Task{Prompt: "short"}); err != nil {
		t.Fatal(err)
	}
	if err := s.StartTask(created.ID, ag.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.CompleteTask(created.ID, ag.ID, statusSucceeded, nil, "the answer", ""); err != nil {
		t.Fatal(err)
	}

	tasks, err := s.ListTasks("", "", 10)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]Task{}
	for _, x := range tasks {
		byID[x.ID] = x
	}
	got := byID[created.ID]
	if want := strings.Repeat("é", listPromptChars) + "…"; got.Prompt != want {
		t.Fatalf("list prompt = %d chars, want excerpt of %d + ellipsis", len([]rune(got.Prompt)), listPromptChars)
	}
	if got.ResultText != "" {
		t.Fatalf("list row carries a result: %q", got.ResultText)
	}
	for _, x := range tasks {
		if x.Prompt == "short" && x.ID != created.ID {
			return
		}
	}
	t.Fatal("short prompt was altered in the list")
}
