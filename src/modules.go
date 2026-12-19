package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"sync"
	"time"
)

const (
	moduleSnapshotMax   = 2 << 20
	moduleActionMax     = 16 << 10
	moduleWatchSec      = 45
	moduleWatchQuietSec = 5
)

var moduleActionWait = 45 * time.Second

var moduleNameRe = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

type moduleAction struct {
	ID      string          `json:"id"`
	Module  string          `json:"module"`
	Payload json.RawMessage `json:"payload"`
}

type moduleSnapshot struct {
	at   int64
	data json.RawMessage
}

type moduleSnapshotView struct {
	AgentID   string          `json:"agent_id"`
	AgentName string          `json:"agent_name"`
	At        int64           `json:"at"`
	Data      json.RawMessage `json:"data"`
}

type pendingModuleAction struct {
	agentID string
	seq     int64
	action  moduleAction
	done    chan ModuleResult
}

type moduleState struct {
	mu          sync.Mutex
	snapshots   map[string]map[string]moduleSnapshot
	watchedAt   map[string]int64
	watchSentAt map[string]int64
	actions     map[string]*pendingModuleAction
	actionSeq   int64
}

func newModuleState() *moduleState {
	return &moduleState{
		snapshots:   make(map[string]map[string]moduleSnapshot),
		watchedAt:   make(map[string]int64),
		watchSentAt: make(map[string]int64),
		actions:     make(map[string]*pendingModuleAction),
	}
}

func (m *moduleState) put(agentID, module string, data json.RawMessage, at int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.snapshots[agentID] == nil {
		m.snapshots[agentID] = make(map[string]moduleSnapshot)
	}
	m.snapshots[agentID][module] = moduleSnapshot{at: at, data: data}
}

func (m *moduleState) get(agentID, module string) (moduleSnapshot, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	snap, ok := m.snapshots[agentID][module]
	return snap, ok
}

func (m *moduleState) missing(agentID string, modules []string) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for _, name := range modules {
		if _, ok := m.snapshots[agentID][name]; !ok {
			out = append(out, name)
		}
	}
	return out
}

func (app *App) missingModules(agentID string) []string {
	ag, err := app.store.GetAgent(agentID)
	if err != nil {
		return nil
	}
	return app.modules.missing(agentID, ag.Modules)
}

func (m *moduleState) dropAgent(agentID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.snapshots, agentID)
}

func (m *moduleState) keepOnly(agentID string, modules []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for name := range m.snapshots[agentID] {
		if !slices.Contains(modules, name) {
			delete(m.snapshots[agentID], name)
		}
	}
	if len(m.snapshots[agentID]) == 0 {
		delete(m.snapshots, agentID)
	}
}

func (m *moduleState) watch(module string, now int64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.watchedAt[module] = now
	sent, ok := m.watchSentAt[module]
	if ok && now >= sent && now-sent < moduleWatchQuietSec {
		return false
	}
	m.watchSentAt[module] = now
	return true
}

func (m *moduleState) watched(now int64) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for name, at := range m.watchedAt {
		if now-at > moduleWatchSec {
			delete(m.watchedAt, name)
			delete(m.watchSentAt, name)
			continue
		}
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func (m *moduleState) addAction(agentID, module string, payload json.RawMessage) *pendingModuleAction {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.actionSeq++
	p := &pendingModuleAction{
		agentID: agentID,
		seq:     m.actionSeq,
		action:  moduleAction{ID: newID(), Module: module, Payload: payload},
		done:    make(chan ModuleResult, 1),
	}
	m.actions[p.action.ID] = p
	return p
}

func (m *moduleState) removeAction(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.actions, id)
}

func (m *moduleState) resolveAction(agentID, module, id string, res ModuleResult) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.actions[id]
	if !ok || p.agentID != agentID || p.action.Module != module {
		return false
	}
	delete(m.actions, id)
	p.done <- res
	return true
}

func (m *moduleState) pendingFor(agentID string) []moduleAction {
	m.mu.Lock()
	defer m.mu.Unlock()
	var pending []*pendingModuleAction
	for _, p := range m.actions {
		if p.agentID == agentID {
			pending = append(pending, p)
		}
	}
	sort.Slice(pending, func(i, j int) bool { return pending[i].seq < pending[j].seq })
	var out []moduleAction
	for _, p := range pending {
		out = append(out, p.action)
	}
	return out
}

func moduleNameFromPath(w http.ResponseWriter, r *http.Request) (string, bool) {
	name := r.PathValue("name")
	if !moduleNameRe.MatchString(name) {
		http.Error(w, "not found", http.StatusNotFound)
		return "", false
	}
	return name, true
}

func (app *App) agentFromPath(w http.ResponseWriter, r *http.Request) (Agent, bool) {
	idOrName := r.PathValue("id")
	ag, err := app.store.GetAgent(idOrName)
	if errors.Is(err, sql.ErrNoRows) {
		ag, err = app.store.GetAgentByName(idOrName)
	}
	if errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "agent not found", http.StatusNotFound)
		return Agent{}, false
	}
	if err != nil {
		http.Error(w, "lookup failed", http.StatusInternalServerError)
		return Agent{}, false
	}
	return ag, true
}

func readJSONBody(w http.ResponseWriter, r *http.Request, limit int64) (json.RawMessage, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			http.Error(w, "body too large", http.StatusRequestEntityTooLarge)
		} else {
			http.Error(w, "bad request", http.StatusBadRequest)
		}
		return nil, false
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, raw); err != nil {
		http.Error(w, "body must be valid JSON", http.StatusBadRequest)
		return nil, false
	}
	return compact.Bytes(), true
}

func (app *App) handlePushModule(w http.ResponseWriter, r *http.Request) {
	name, ok := moduleNameFromPath(w, r)
	if !ok {
		return
	}
	raw, ok := readJSONBody(w, r, moduleSnapshotMax)
	if !ok {
		return
	}
	ag, ok := app.agentFromPath(w, r)
	if !ok {
		return
	}
	app.modules.put(ag.ID, name, raw, app.now())
	app.hub.Broadcast(Event{Type: evModuleUpdated, AgentID: ag.ID, Module: name})
	w.WriteHeader(http.StatusNoContent)
}

func (app *App) handleListModule(w http.ResponseWriter, r *http.Request) {
	name, ok := moduleNameFromPath(w, r)
	if !ok {
		return
	}
	agents, err := app.store.ListAgents()
	if err != nil {
		http.Error(w, "list failed", http.StatusInternalServerError)
		return
	}
	out := []moduleSnapshotView{}
	for _, ag := range agents {
		if snap, ok := app.modules.get(ag.ID, name); ok {
			out = append(out, moduleSnapshotView{AgentID: ag.ID, AgentName: ag.Name, At: snap.at, Data: snap.data})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].AgentName < out[j].AgentName })
	writeJSON(w, http.StatusOK, out)
}

func (app *App) handleGetModule(w http.ResponseWriter, r *http.Request) {
	name, ok := moduleNameFromPath(w, r)
	if !ok {
		return
	}
	ag, ok := app.agentFromPath(w, r)
	if !ok {
		return
	}
	snap, ok := app.modules.get(ag.ID, name)
	if !ok {
		http.Error(w, "no snapshot", http.StatusNotFound)
		return
	}
	writeJSON(w, http.StatusOK, moduleSnapshotView{AgentID: ag.ID, AgentName: ag.Name, At: snap.at, Data: snap.data})
}

func (app *App) handleWatchModule(w http.ResponseWriter, r *http.Request) {
	name, ok := moduleNameFromPath(w, r)
	if !ok {
		return
	}
	if app.modules.watch(name, app.now()) {
		app.hub.Broadcast(Event{Type: evModuleWatch, Module: name})
	}
	w.WriteHeader(http.StatusNoContent)
}

func (app *App) handleModuleAction(w http.ResponseWriter, r *http.Request) {
	name, ok := moduleNameFromPath(w, r)
	if !ok {
		return
	}
	payload, ok := readJSONBody(w, r, moduleActionMax)
	if !ok {
		return
	}
	ag, ok := app.agentFromPath(w, r)
	if !ok {
		return
	}
	if app.now()-ag.LastSeen > offlineAfterSec {
		http.Error(w, "agent is offline", http.StatusConflict)
		return
	}
	if !slices.Contains(ag.Modules, name) {
		http.Error(w, "agent does not run module "+name, http.StatusConflict)
		return
	}

	p := app.modules.addAction(ag.ID, name, payload)
	defer app.modules.removeAction(p.action.ID)
	action := p.action
	app.hub.Broadcast(Event{Type: evModuleAction, AgentID: ag.ID, Module: name, Action: &action})

	timer := time.NewTimer(moduleActionWait)
	defer timer.Stop()
	select {
	case res := <-p.done:
		writeJSON(w, http.StatusOK, res)
	case <-timer.C:
		http.Error(w, "no result from the agent in time", http.StatusGatewayTimeout)
	case <-r.Context().Done():
	}
}

func (app *App) handleModuleActionResult(w http.ResponseWriter, r *http.Request) {
	name, ok := moduleNameFromPath(w, r)
	if !ok {
		return
	}
	aid := r.PathValue("aid")
	if !validID(aid) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, moduleActionMax)
	var res ModuleResult
	if err := json.NewDecoder(r.Body).Decode(&res); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	ag, ok := app.agentFromPath(w, r)
	if !ok {
		return
	}
	if !app.modules.resolveAction(ag.ID, name, aid, res) {
		http.Error(w, "unknown action", http.StatusNotFound)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
