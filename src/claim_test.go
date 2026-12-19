package main

import (
	"sync"
	"sync/atomic"
	"testing"
)

// TestClaimRace: N agents race for a single queued task — exactly one wins.
// SetMaxOpenConns(1) serializes the store, and the guarded UPDATE ensures a
// task can never be handed out twice even if that changes.
func TestClaimRace(t *testing.T) {
	s := newTestStore(t)
	const n = 20

	agents := make([]Agent, n)
	for i := 0; i < n; i++ {
		agents[i] = mustAgent(t, s, "racer-"+string(rune('a'+i)))
	}
	task := mustTask(t, s, Task{Prompt: "only one of you gets this"})

	var wins, errs atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(ag Agent) {
			defer wg.Done()
			got, ok, err := s.ClaimNext(ag.ID)
			if err != nil {
				errs.Add(1)
				return
			}
			if ok {
				if got.ID != task.ID {
					t.Errorf("claimed unexpected task %s", got.ID)
				}
				wins.Add(1)
			}
		}(agents[i])
	}
	wg.Wait()

	if errs.Load() != 0 {
		t.Fatalf("%d claim errors", errs.Load())
	}
	if wins.Load() != 1 {
		t.Fatalf("expected exactly 1 winner, got %d", wins.Load())
	}
	final, _ := s.GetTask(task.ID)
	if final.Status != statusClaimed || final.AgentID == "" {
		t.Errorf("task not properly claimed: %+v", final)
	}
}
