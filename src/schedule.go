package main

import (
	"fmt"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // static binaries carry no system zoneinfo to fall back on
)

// Scheduled tasks. The queue already solves the hard half: a queued task with a
// target waits until that machine wakes and claims it, because claiming only
// ever happens from an agent's own poll. So a schedule just has to create the
// task at the right moment — no agent involvement at all.
//
// Two trigger kinds, because a laptop is not a server:
//
//	time  — a wall-clock spec, for the machines that are always on
//	@wake — the first time the target comes online on a given day, which is
//	        the only thing that reliably happens on a laptop
//
// A schedule with no max_delay lets its task wait in the queue indefinitely.
const specWake = "@wake"

// Schedule is a task template plus when to stamp it out.
type Schedule struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Spec string `json:"spec"`
	TZ   string `json:"timezone,omitempty"`

	// Task template. These mirror Task and are copied onto each run.
	Prompt         string   `json:"prompt"`
	Runner         string   `json:"runner"`
	TargetName     string   `json:"target_name,omitempty"`
	TargetAccount  string   `json:"target_account,omitempty"`
	TargetTags     []string `json:"target_tags,omitempty"`
	Workdir        string   `json:"workdir,omitempty"`
	Model          string   `json:"model,omitempty"`
	PermissionMode string   `json:"permission_mode,omitempty"`
	TimeoutSec     int      `json:"timeout_sec"`

	// MaxDelaySec drops a run that nobody claimed in time. A backup is fine
	// hours late; a morning briefing is not.
	MaxDelaySec int `json:"max_delay_sec"`

	Enabled     bool   `json:"enabled"`
	NextAt      int64  `json:"next_at"` // 0 for @wake, which has no clock
	LastFiredAt int64  `json:"last_fired_at"`
	LastTaskID  string `json:"last_task_id,omitempty"`
	CreatedAt   int64  `json:"created_at"`
}

// isWake reports whether this schedule fires on the target coming online
// rather than on the clock.
func (s Schedule) isWake() bool { return strings.EqualFold(strings.TrimSpace(s.Spec), specWake) }

// location resolves the schedule's timezone, falling back to the server's.
func (s Schedule) location() *time.Location {
	if s.TZ == "" {
		return time.Local
	}
	if loc, err := time.LoadLocation(s.TZ); err == nil {
		return loc
	}
	return time.Local
}

var weekdays = map[string]time.Weekday{
	"sun": time.Sunday, "mon": time.Monday, "tue": time.Tuesday, "wed": time.Wednesday,
	"thu": time.Thursday, "fri": time.Friday, "sat": time.Saturday,
}

// parseSpec validates a schedule spec. Deliberately a small language rather
// than cron: these are the shapes a small hive needs, and every one of
// them reads unambiguously months later.
//
//	@wake            first time the target comes online each day
//	@hourly          on the hour
//	@daily           00:00
//	@weekly          Sunday 00:00
//	@every 30m       fixed interval (30s minimum)
//	07:30            daily at that local time
//	mon 09:00        weekly on that weekday
func parseSpec(spec string) error {
	_, err := nextRunAfter(Schedule{Spec: spec}, time.Now())
	return err
}

// nextRun returns when this schedule should next produce a task, strictly
// after `after`. Advancing from the current time rather than from the missed
// slot is what coalesces a backlog: a machine asleep for five days gets one
// run, not five.
func nextRun(s Schedule, after time.Time) (time.Time, error) {
	return nextRunAfter(s, after)
}

func nextRunAfter(s Schedule, after time.Time) (time.Time, error) {
	spec := strings.ToLower(strings.TrimSpace(s.Spec))
	if spec == "" {
		return time.Time{}, fmt.Errorf("empty schedule spec")
	}
	loc := s.location()
	after = after.In(loc)

	switch {
	case spec == specWake:
		// No clock. The online transition decides, so there is nothing to
		// compute — the caller stores 0 and fires from markOnline.
		return time.Time{}, nil

	case spec == "@hourly":
		t := after.Truncate(time.Hour)
		for !t.After(after) {
			t = t.Add(time.Hour)
		}
		return t, nil

	case spec == "@daily" || spec == "@midnight":
		return nextDaily(after, loc, 0, 0), nil

	case spec == "@weekly":
		return nextWeekly(after, loc, time.Sunday, 0, 0), nil

	case strings.HasPrefix(spec, "@every "):
		d, err := time.ParseDuration(strings.TrimSpace(strings.TrimPrefix(spec, "@every ")))
		if err != nil {
			return time.Time{}, fmt.Errorf("@every needs a duration like 30m or 2h: %w", err)
		}
		if d < 30*time.Second {
			return time.Time{}, fmt.Errorf("@every interval must be at least 30s, got %s", d)
		}
		return after.Add(d), nil
	}

	// "mon 09:00" — a weekday then a time.
	if day, rest, ok := strings.Cut(spec, " "); ok {
		wd, known := weekdays[day]
		if !known {
			return time.Time{}, fmt.Errorf("unknown schedule spec %q "+
				"(want @wake, @hourly, @daily, @weekly, '@every 30m', '07:30' or 'mon 09:00')", s.Spec)
		}
		h, m, err := parseHHMM(strings.TrimSpace(rest))
		if err != nil {
			return time.Time{}, err
		}
		return nextWeekly(after, loc, wd, h, m), nil
	}

	// "07:30" — daily at a local time.
	h, m, err := parseHHMM(spec)
	if err != nil {
		return time.Time{}, fmt.Errorf("unknown schedule spec %q "+
			"(want @wake, @hourly, @daily, @weekly, '@every 30m', '07:30' or 'mon 09:00')", s.Spec)
	}
	return nextDaily(after, loc, h, m), nil
}

func parseHHMM(s string) (hour, min int, err error) {
	hh, mm, ok := strings.Cut(s, ":")
	if !ok {
		return 0, 0, fmt.Errorf("time must be HH:MM, got %q", s)
	}
	hour, err = strconv.Atoi(strings.TrimSpace(hh))
	if err != nil || hour < 0 || hour > 23 {
		return 0, 0, fmt.Errorf("hour must be 00-23, got %q", hh)
	}
	min, err = strconv.Atoi(strings.TrimSpace(mm))
	if err != nil || min < 0 || min > 59 {
		return 0, 0, fmt.Errorf("minute must be 00-59, got %q", mm)
	}
	return hour, min, nil
}

// nextDaily is the next occurrence of hour:min strictly after `after`.
// Building the time from calendar fields (rather than adding 24h) is what
// keeps it correct across a DST shift: the wall-clock time is what was asked
// for, and the day may be 23 or 25 hours long.
func nextDaily(after time.Time, loc *time.Location, hour, min int) time.Time {
	t := time.Date(after.Year(), after.Month(), after.Day(), hour, min, 0, 0, loc)
	if !t.After(after) {
		t = time.Date(after.Year(), after.Month(), after.Day()+1, hour, min, 0, 0, loc)
	}
	return t
}

func nextWeekly(after time.Time, loc *time.Location, wd time.Weekday, hour, min int) time.Time {
	t := nextDaily(after.Add(-time.Second), loc, hour, min)
	for i := 0; i < 8; i++ {
		if t.Weekday() == wd && t.After(after) {
			return t
		}
		t = time.Date(t.Year(), t.Month(), t.Day()+1, hour, min, 0, 0, loc)
	}
	return t
}

// sameDay reports whether two instants fall on the same calendar day in loc —
// how a @wake schedule knows it has already run today.
func sameDay(a, b int64, loc *time.Location) bool {
	if a == 0 || b == 0 {
		return false
	}
	ta, tb := time.Unix(a, 0).In(loc), time.Unix(b, 0).In(loc)
	ya, ma, da := ta.Date()
	yb, mb, db := tb.Date()
	return ya == yb && ma == mb && da == db
}

// taskFrom stamps out one run of a schedule.
func (s Schedule) taskFrom(now int64) Task {
	t := Task{
		Prompt:         s.Prompt,
		Runner:         s.Runner,
		TargetName:     s.TargetName,
		TargetAccount:  s.TargetAccount,
		TargetTags:     s.TargetTags,
		Workdir:        s.Workdir,
		Model:          s.Model,
		PermissionMode: s.PermissionMode,
		TimeoutSec:     s.TimeoutSec,
		SubmittedBy:    "schedule:" + s.Name,
	}
	if s.MaxDelaySec > 0 {
		t.ExpiresAt = now + int64(s.MaxDelaySec)
	}
	return t
}
