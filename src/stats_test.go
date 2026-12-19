//go:build !windows

package main

import (
	"context"
	"testing"
	"time"
)

func TestCollectHostStats(t *testing.T) {
	st := collectHostStats()
	if st.CollectedAt == 0 {
		t.Error("collected_at not set")
	}
	// mac and linux both must resolve these; windows is excluded by build tag.
	if st.OSVersion == "" {
		t.Error("os_version empty")
	}
	if st.MemTotal == 0 {
		t.Error("mem_total is 0")
	}
	if st.MemFree == 0 || st.MemFree >= st.MemTotal {
		t.Errorf("mem_free implausible: free=%d total=%d", st.MemFree, st.MemTotal)
	}
	if len(st.Disks) == 0 {
		t.Fatal("no disks found")
	}
	for _, d := range st.Disks {
		if d.Mount == "" || d.Total == 0 {
			t.Errorf("implausible disk: %+v", d)
		}
	}
}

func TestHeartbeatPersistsStats(t *testing.T) {
	app, _, c := newTestServer(t)
	ctx := context.Background()

	ag, err := c.Register(ctx, Agent{Name: "statful", Runners: []string{"shell"}})
	if err != nil {
		t.Fatal(err)
	}
	st := HostStats{
		OSVersion:   "TestOS 1.0",
		MemTotal:    16 << 30,
		MemFree:     4 << 30,
		Disks:       []DiskStat{{Mount: "/", Total: 500 << 30, Free: 100 << 30}},
		CollectedAt: time.Now().Unix(),
	}
	if _, err := c.Heartbeat(ctx, ag.ID, nil, &st); err != nil {
		t.Fatalf("heartbeat: %v", err)
	}

	agents, err := c.ListAgents(ctx)
	if err != nil || len(agents) != 1 {
		t.Fatalf("list: %v", err)
	}
	got := agents[0].Stats
	if got == nil || got.OSVersion != "TestOS 1.0" || got.MemTotal != 16<<30 || len(got.Disks) != 1 {
		t.Fatalf("stats not persisted: %+v", got)
	}

	// /api/info reports totals and the server's own snapshot.
	var info struct {
		Hostname     string           `json:"hostname"`
		AgentsOnline int              `json:"agents_online"`
		AgentsTotal  int              `json:"agents_total"`
		TaskCounts   map[string]int64 `json:"task_counts"`
		StartedAt    int64            `json:"started_at"`
	}
	if err := c.do(ctx, "GET", "/api/info", nil, &info); err != nil {
		t.Fatalf("info: %v", err)
	}
	if info.Hostname == "" || info.AgentsTotal != 1 || info.AgentsOnline != 1 || info.StartedAt == 0 {
		t.Errorf("unexpected info: %+v", info)
	}
	_ = app
}
