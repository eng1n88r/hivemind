package main

import (
	"encoding/json"
	"net/http"
	"sync"
	"time"
)

// Event types broadcast over SSE.
const (
	evAgentRegistered = "agent.registered"
	evAgentOnline     = "agent.online"
	evAgentOffline    = "agent.offline"
	evAgentRemoved    = "agent.removed"
	evAgentUpdate     = "agent.update"  // agents: check for a new binary now
	evAgentRestart    = "agent.restart" // one agent: re-exec yourself
	evTaskQueued      = "task.queued"
	evTaskClaimed     = "task.claimed"
	evTaskRunning     = "task.running"
	evTaskOutput      = "task.output"
	evTaskCancel      = "task.cancel"
	evTaskDone        = "task.done"
	evModuleUpdated   = "module.updated"
	evModuleWatch     = "module.watch"
	evModuleAction    = "module.action"
)

// Event is broadcast to all SSE subscribers: dashboards and worker agents.
type Event struct {
	Type    string        `json:"type"`
	Agent   *Agent        `json:"agent,omitempty"`
	Task    *Task         `json:"task,omitempty"`
	TaskID  string        `json:"task_id,omitempty"`  // for task.output / task.cancel
	AgentID string        `json:"agent_id,omitempty"` // for agent.restart — whose turn it is
	Restart *restartReq   `json:"restart,omitempty"`  // agent.restart: what to do
	Seq     int64         `json:"seq,omitempty"`
	Chunk   string        `json:"chunk,omitempty"`
	Module  string        `json:"module,omitempty"`
	Action  *moduleAction `json:"action,omitempty"`
}

// Hub fans out events to all connected SSE subscribers.
type Hub struct {
	mu   sync.Mutex
	subs map[chan Event]struct{}
}

func NewHub() *Hub {
	return &Hub{subs: make(map[chan Event]struct{})}
}

func (h *Hub) subscribe() chan Event {
	// Larger buffer than a plain notification stream: task.output events can
	// burst, and a dropped output event only delays the ?after= backfill.
	ch := make(chan Event, 64)
	h.mu.Lock()
	h.subs[ch] = struct{}{}
	h.mu.Unlock()
	return ch
}

func (h *Hub) unsubscribe(ch chan Event) {
	h.mu.Lock()
	if _, ok := h.subs[ch]; ok {
		delete(h.subs, ch)
		close(ch)
	}
	h.mu.Unlock()
}

// Count reports connected SSE subscribers (dashboards + worker daemons).
func (h *Hub) Count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs)
}

// Broadcast sends an event to every subscriber, dropping it for any slow consumer.
func (h *Hub) Broadcast(ev Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs {
		select {
		case ch <- ev:
		default: // subscriber buffer full — skip rather than block.
		}
	}
}

// handleEvents streams events to one client until they disconnect.
func (app *App) handleEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	ch := app.hub.subscribe()
	defer app.hub.unsubscribe(ch)

	// Initial comment so the client's connection opens immediately.
	if _, err := w.Write([]byte(": connected\n\n")); err != nil {
		return
	}
	flusher.Flush()

	heartbeat := time.NewTicker(25 * time.Second)
	defer heartbeat.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-heartbeat.C:
			if _, err := w.Write([]byte(": ping\n\n")); err != nil {
				return
			}
			flusher.Flush()
		case ev, ok := <-ch:
			if !ok {
				return
			}
			data, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			if _, err := w.Write([]byte("data: ")); err != nil {
				return
			}
			if _, err := w.Write(data); err != nil {
				return
			}
			if _, err := w.Write([]byte("\n\n")); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}
