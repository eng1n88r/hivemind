package main

import (
	"context"
	"strings"
	"testing"
	"time"
)

func mustLoad(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatalf("LoadLocation(%q): %v — static binaries need time/tzdata imported", name, err)
	}
	return loc
}

func TestNextRunSpecs(t *testing.T) {
	utc := mustLoad(t, "UTC")
	// Wednesday 2026-09-02, 10:20 UTC.
	from := time.Date(2026, 9, 2, 10, 20, 0, 0, utc)

	for _, tc := range []struct {
		spec string
		want string
	}{
		{"@hourly", "2026-09-02 11:00"},
		{"@daily", "2026-09-03 00:00"},
		{"@weekly", "2026-09-06 00:00"}, // next Sunday
		{"@every 30m", "2026-09-02 10:50"},
		{"07:30", "2026-09-03 07:30"}, // already past today
		{"23:00", "2026-09-02 23:00"}, // still to come today
		{"mon 09:00", "2026-09-07 09:00"},
		{"wed 09:00", "2026-09-09 09:00"}, // today's slot has passed
		{"wed 23:00", "2026-09-02 23:00"},
	} {
		got, err := nextRun(Schedule{Spec: tc.spec, TZ: "UTC"}, from)
		if err != nil {
			t.Errorf("%s: %v", tc.spec, err)
			continue
		}
		if s := got.Format("2006-01-02 15:04"); s != tc.want {
			t.Errorf("%s → %s, want %s", tc.spec, s, tc.want)
		}
		if !got.After(from) {
			t.Errorf("%s → %s, which is not after %s", tc.spec, got, from)
		}
	}
}

func TestNextRunRejectsNonsense(t *testing.T) {
	for _, spec := range []string{"", "tomorrow", "25:00", "07:99", "@every", "@every 5s", "xyz 09:00"} {
		if err := parseSpec(spec); err == nil {
			t.Errorf("parseSpec(%q) accepted it", spec)
		}
	}
}

// A missed schedule must produce one run, not one per slot it slept through.
// This is the whole point for a laptop: five nights asleep is one backup, not
// five stacked on top of each other.
func TestMissedRunsCoalesce(t *testing.T) {
	utc := mustLoad(t, "UTC")
	sc := Schedule{Spec: "03:00", TZ: "UTC"}

	// It last ran five days ago and everything since was missed.
	now := time.Date(2026, 9, 6, 9, 0, 0, 0, utc)
	next, err := nextRun(sc, now)
	if err != nil {
		t.Fatal(err)
	}
	if want := "2026-09-07 03:00"; next.Format("2006-01-02 15:04") != want {
		t.Fatalf("next = %s, want %s (advanced from now, not from the missed slot)", next, want)
	}
}

// A daily time must stay at that wall-clock time across a DST change, which
// adding 24h would not do.
func TestDailySurvivesDST(t *testing.T) {
	berlin := mustLoad(t, "Europe/Berlin")
	sc := Schedule{Spec: "09:00", TZ: "Europe/Berlin"}
	// Europe/Berlin leaves DST at 03:00 on 2026-10-25, so the pair 24th→25th
	// spans the shift and should be 25 hours apart, not 24.
	from := time.Date(2026, 10, 23, 12, 0, 0, 0, berlin)
	next, err := nextRun(sc, from)
	if err != nil {
		t.Fatal(err)
	}
	if h, m, _ := next.Clock(); h != 9 || m != 0 {
		t.Errorf("next = %s, want 09:00 local", next)
	}
	after, err := nextRun(sc, next)
	if err != nil {
		t.Fatal(err)
	}
	if h, m, _ := after.Clock(); h != 9 || m != 0 {
		t.Errorf("run after the shift = %s, want 09:00 local", after)
	}
	if d := after.Sub(next); d != 25*time.Hour {
		t.Errorf("gap across the DST boundary = %s, want 25h — the wall clock must hold at 09:00", d)
	}
}

func TestSameDay(t *testing.T) {
	utc := mustLoad(t, "UTC")
	a := time.Date(2026, 9, 2, 1, 0, 0, 0, utc).Unix()
	b := time.Date(2026, 9, 2, 23, 0, 0, 0, utc).Unix()
	c := time.Date(2026, 9, 3, 0, 30, 0, 0, utc).Unix()
	if !sameDay(a, b, utc) {
		t.Error("01:00 and 23:00 on one day should be the same day")
	}
	if sameDay(b, c, utc) {
		t.Error("23:00 and next-day 00:30 should not be the same day")
	}
	if sameDay(0, b, utc) {
		t.Error("a never-fired schedule must not count as having run today")
	}
}

// The queue is what makes a sleeping laptop work: a task targeted at an
// offline machine waits, and is handed over the moment it claims.
func TestScheduledTaskWaitsForASleepingMachine(t *testing.T) {
	_, _, c := newTestServer(t)
	ctx := context.Background()

	// The machine is not registered yet — it is "asleep".
	sc, err := c.CreateSchedule(ctx, Schedule{
		Name: "nightly", Spec: "@daily", Prompt: "df -h /", Runner: "shell", TargetName: "laptop",
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.PatchSchedule(ctx, sc.Name, nil, true) // run now
	if err != nil {
		t.Fatal(err)
	}
	if got.LastTaskID == "" {
		t.Fatal("run-now created no task")
	}
	task, err := c.GetTask(ctx, got.LastTaskID)
	if err != nil {
		t.Fatal(err)
	}
	if task.Status != statusQueued {
		t.Fatalf("task is %q, want it queued and waiting", task.Status)
	}
	if task.SubmittedBy != "schedule:nightly" {
		t.Errorf("submitted_by = %q, want the schedule named", task.SubmittedBy)
	}

	// The laptop wakes up and claims it.
	ag, err := c.Register(ctx, Agent{Name: "laptop", Runners: []string{"shell"}})
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := c.Claim(ctx, ag.ID)
	if err != nil || claimed == nil {
		t.Fatalf("claim after waking: %+v %v", claimed, err)
	}
	if claimed.ID != task.ID {
		t.Errorf("claimed %s, want the scheduled task %s", claimed.ID, task.ID)
	}
}

// max_delay is what keeps a morning job from running at midnight. The task is
// cancelled rather than failed: nothing ran and nothing broke.
func TestExpiredTaskIsNotHandedToALateMachine(t *testing.T) {
	app, _, c := newTestServer(t)
	ctx := context.Background()

	sc, err := c.CreateSchedule(ctx, Schedule{
		Name: "briefing", Spec: "@daily", Prompt: "echo morning", Runner: "shell",
		TargetName: "laptop", MaxDelaySec: 3600,
	})
	if err != nil {
		t.Fatal(err)
	}
	fired, err := c.PatchSchedule(ctx, sc.Name, nil, true)
	if err != nil {
		t.Fatal(err)
	}

	ag, err := c.Register(ctx, Agent{Name: "laptop", Runners: []string{"shell"}})
	if err != nil {
		t.Fatal(err)
	}
	// Still inside the window: claimable.
	claimed, err := c.Claim(ctx, ag.ID)
	if err != nil || claimed == nil || claimed.ID != fired.LastTaskID {
		t.Fatalf("inside the window the task should be claimable: %+v %v", claimed, err)
	}

	// Finish it, so the overlap rule does not block the next run.
	if err := c.CompleteTask(ctx, claimed.ID, ag.ID, statusSucceeded, nil, "ok", ""); err != nil {
		t.Fatal(err)
	}

	// A second run, and this time the laptop shows up far too late.
	if _, err := c.PatchSchedule(ctx, sc.Name, nil, true); err != nil {
		t.Fatal(err)
	}
	late, err := c.ListTasks(ctx, statusQueued, "", 10)
	if err != nil || len(late) != 1 {
		t.Fatalf("want one queued task, got %d (%v)", len(late), err)
	}
	app.nowFn = func() int64 { return time.Now().Unix() + 7200 } // two hours on
	app.sweepOnce()

	got, err := c.GetTask(ctx, late[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != statusCancelled {
		t.Errorf("expired task is %q, want %q", got.Status, statusCancelled)
	}
	if got.Error == "" {
		t.Error("expired task should say why")
	}
	if again, _ := c.Claim(ctx, ag.ID); again != nil && again.ID == late[0].ID {
		t.Errorf("an expired task was still handed out: %s", again.ID)
	}
}

// The overlap rule: a schedule whose previous run is still going does not
// start a second one on the same machine.
func TestScheduleSkipsWhilePreviousRunIsGoing(t *testing.T) {
	_, _, c := newTestServer(t)
	ctx := context.Background()

	sc, err := c.CreateSchedule(ctx, Schedule{
		Name: "slow", Spec: "@hourly", Prompt: "sleep 600", Runner: "shell", TargetName: "box",
	})
	if err != nil {
		t.Fatal(err)
	}
	first, err := c.PatchSchedule(ctx, sc.Name, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	ag, err := c.Register(ctx, Agent{Name: "box", Runners: []string{"shell"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Claim(ctx, ag.ID); err != nil {
		t.Fatal(err)
	}
	if err := c.StartTask(ctx, first.LastTaskID, ag.ID); err != nil {
		t.Fatal(err)
	}

	second, err := c.PatchSchedule(ctx, sc.Name, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if second.LastTaskID != first.LastTaskID {
		t.Errorf("a second run started while %s was still running", first.LastTaskID)
	}
	// Nothing else may be runnable: the point is that two runs of one schedule
	// never race on the same machine.
	all, _ := c.ListTasks(ctx, "", "", 20)
	for _, x := range all {
		if x.ID == first.LastTaskID {
			continue
		}
		if x.Status == statusQueued || x.Status == statusClaimed || x.Status == statusRunning {
			t.Errorf("task %s is %s alongside the still-running %s", x.ID, x.Status, first.LastTaskID)
		}
	}
	// And the skipped run says why, rather than vanishing.
	var skipped *Task
	for i := range all {
		if all[i].Status == statusCancelled {
			skipped = &all[i]
		}
	}
	if skipped == nil {
		t.Fatal("the overlapping run left no record")
	}
	if !strings.Contains(skipped.Error, "previous run") {
		t.Errorf("skip reason = %q, want it to explain the overlap", skipped.Error)
	}
}

// A one-shot deferred task: written down and visible immediately, but not
// handed to anyone until its time. This is the case a recurring schedule could
// not express at all.
func TestDeferredTaskIsVisibleButNotClaimable(t *testing.T) {
	app, _, c := newTestServer(t)
	ctx := context.Background()

	ag, err := c.Register(ctx, Agent{Name: "box", Runners: []string{"shell"}})
	if err != nil {
		t.Fatal(err)
	}
	runAt := time.Now().Add(time.Hour).Unix()
	task, err := c.Submit(ctx, submitRequest{
		Prompt: "echo later", Runner: "shell", RunAt: runAt, SubmittedBy: "test",
	})
	if err != nil {
		t.Fatal(err)
	}
	if task.Status != statusScheduled {
		t.Fatalf("status = %q, want %q", task.Status, statusScheduled)
	}
	if task.RunAt != runAt {
		t.Errorf("run_at = %d, want %d", task.RunAt, runAt)
	}
	// Visible in the list — the whole point of using a status rather than a
	// separate table.
	listed, err := c.ListTasks(ctx, statusScheduled, "", 10)
	if err != nil || len(listed) != 1 {
		t.Fatalf("scheduled filter returned %d tasks (%v)", len(listed), err)
	}
	if got, _ := c.Claim(ctx, ag.ID); got != nil {
		t.Fatalf("a scheduled task was claimable before its time: %s", got.ID)
	}

	// Its time arrives.
	app.nowFn = func() int64 { return runAt + 1 }
	app.sweepOnce()

	after, err := c.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Status != statusQueued {
		t.Fatalf("status = %q after its time, want %q", after.Status, statusQueued)
	}
	got, err := c.Claim(ctx, ag.ID)
	if err != nil || got == nil || got.ID != task.ID {
		t.Fatalf("claim after release: %+v %v", got, err)
	}
}

// A submit whose run_at has already passed is just a normal task — no point
// parking it in a state it would leave on the very next sweep.
func TestPastRunAtQueuesImmediately(t *testing.T) {
	_, _, c := newTestServer(t)
	task, err := c.Submit(context.Background(), submitRequest{
		Prompt: "echo now", Runner: "shell", RunAt: time.Now().Add(-time.Hour).Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if task.Status != statusQueued {
		t.Errorf("status = %q, want %q", task.Status, statusQueued)
	}
	if task.RunAt != 0 {
		t.Errorf("run_at = %d, want it cleared", task.RunAt)
	}
}

// A schedule writes its next run down straight away, so the task list can show
// what is coming rather than only what has happened. Pausing takes it back;
// resuming puts it there again.
func TestScheduleShowsItsNextRunUpfront(t *testing.T) {
	_, _, c := newTestServer(t)
	ctx := context.Background()

	sc, err := c.CreateSchedule(ctx, Schedule{
		Name: "nightly", Spec: "@daily", Prompt: "df -h /", Runner: "shell", TargetName: "rpi",
	})
	if err != nil {
		t.Fatal(err)
	}
	pending, err := c.ListTasks(ctx, statusScheduled, "", 10)
	if err != nil || len(pending) != 1 {
		t.Fatalf("want one waiting run right after creating the schedule, got %d (%v)", len(pending), err)
	}
	if pending[0].ScheduleID != sc.ID {
		t.Errorf("waiting run is not linked to its schedule")
	}
	if pending[0].RunAt != sc.NextAt {
		t.Errorf("waiting run at %d, schedule says %d", pending[0].RunAt, sc.NextAt)
	}

	off := false
	if _, err := c.PatchSchedule(ctx, "nightly", &off, false); err != nil {
		t.Fatal(err)
	}
	if left, _ := c.ListTasks(ctx, statusScheduled, "", 10); len(left) != 0 {
		t.Errorf("pausing left %d waiting runs; a paused schedule promises nothing", len(left))
	}

	on := true
	if _, err := c.PatchSchedule(ctx, "nightly", &on, false); err != nil {
		t.Fatal(err)
	}
	if back, _ := c.ListTasks(ctx, statusScheduled, "", 10); len(back) != 1 {
		t.Errorf("resuming restored %d waiting runs, want 1", len(back))
	}

	// Deleting the schedule must not leave a run that will never happen.
	if err := c.DeleteSchedule(ctx, "nightly"); err != nil {
		t.Fatal(err)
	}
	if orphan, _ := c.ListTasks(ctx, statusScheduled, "", 10); len(orphan) != 0 {
		t.Errorf("deleting left %d orphaned runs", len(orphan))
	}
}

func TestParseAt(t *testing.T) {
	// Clock times resolve in the local zone, so anchor now there too: on a
	// machine that is not on UTC, a UTC now made "09:00" land on the wrong day.
	now := time.Date(2026, 9, 1, 10, 0, 0, 0, time.Local)
	for _, tc := range []struct{ in, want string }{
		{"2h", "2026-09-01 12:00"},
		{"90m", "2026-09-01 11:30"},
		{"09:00", "2026-09-02 09:00"}, // already past today
		{"23:30", "2026-09-01 23:30"},
	} {
		got, err := parseAt(tc.in, now)
		if err != nil {
			t.Errorf("%s: %v", tc.in, err)
			continue
		}
		if s := got.In(time.Local).Format("2006-01-02 15:04"); s != tc.want {
			t.Errorf("%s → %s, want %s", tc.in, s, tc.want)
		}
	}
	for _, bad := range []string{"", "-2h", "0s", "lunchtime", "99:99"} {
		if _, err := parseAt(bad, now); err == nil {
			t.Errorf("parseAt(%q) accepted it", bad)
		}
	}
}
