package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"
)

var permissionModes = map[string]bool{
	"default":           true,
	"acceptEdits":       true,
	"plan":              true,
	"bypassPermissions": true,
}

var validRunners = map[string]bool{
	runnerClaude: true,
	runnerShell:  true,
}

// --- Pages -----------------------------------------------------------------

func (app *App) handleIndex(w http.ResponseWriter, r *http.Request) {
	app.servePage(w, "web/index.html")
}

func (app *App) handleLoginPage(w http.ResponseWriter, r *http.Request) {
	if st := app.identify(r); st == authBearer || st == authCookie {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	app.servePage(w, "web/login.html")
}

func (app *App) servePage(w http.ResponseWriter, path string) {
	b, err := webFS.ReadFile(path)
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(b)
}

// --- Auth ------------------------------------------------------------------

func (app *App) handleLogin(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)

	ip := app.clientIP(r)
	if app.logins.lockedFor(ip) > 0 {
		log.Printf("login rate-limited: %s", ip)
		app.writeThrottled(w, r)
		return
	}

	var token string
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		var body struct {
			Token string `json:"token"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		token = body.Token
	} else {
		token = r.FormValue("token")
	}

	switch app.checkToken(r, token) {
	case authBearer:
	case authThrottled:
		app.writeThrottled(w, r)
		return
	default:
		log.Printf("login failed: %s", ip)
		http.Error(w, "invalid token", http.StatusUnauthorized)
		return
	}
	app.auth.issueCookie(w, app.secureRequest(r))
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (app *App) handleLogout(w http.ResponseWriter, r *http.Request) {
	clearCookie(w)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// --- Agents ----------------------------------------------------------------

func (app *App) handleRegisterAgent(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	var body struct {
		Name           string            `json:"name"`
		Hostname       string            `json:"hostname"`
		IP             string            `json:"ip"`
		AdvertiseIP    string            `json:"advertise_ip"`
		OS             string            `json:"os"`
		Arch           string            `json:"arch"`
		Account        string            `json:"account"`
		AcceptAccounts []string          `json:"accept_accounts"`
		Tags           []string          `json:"tags"`
		Runners        []string          `json:"runners"`
		Modules        []string          `json:"modules"`
		Meta           map[string]string `json:"meta"`
		Stats          *HostStats        `json:"stats"`
		MaxParallel    int               `json:"max_parallel"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	body.Name = strings.TrimSpace(body.Name)
	if body.Name == "" {
		http.Error(w, "name is required", http.StatusBadRequest)
		return
	}
	if body.Account == "" {
		body.Account = "personal"
	}
	// The observed peer address is right for LAN agents but useless for an
	// agent on the server's own box (loopback) — use its self-reported LAN
	// address then.
	ip := app.clientIP(r)
	if isLoopbackIP(ip) && body.IP != "" && net.ParseIP(body.IP) != nil {
		ip = body.IP
	}
	// An explicit HIVEMIND_IP wins outright. On a machine with more than one
	// interface the observed address is whichever one won the route, and that
	// is not necessarily the one anybody should be connecting to.
	if body.AdvertiseIP != "" && net.ParseIP(body.AdvertiseIP) != nil {
		ip = body.AdvertiseIP
	}
	ag, err := app.store.UpsertAgent(Agent{
		Name:           body.Name,
		Hostname:       body.Hostname,
		IP:             ip,
		AdvertiseIP:    body.AdvertiseIP,
		OS:             body.OS,
		Arch:           body.Arch,
		Account:        body.Account,
		AcceptAccounts: body.AcceptAccounts,
		Tags:           body.Tags,
		Runners:        body.Runners,
		Modules:        body.Modules,
		Meta:           body.Meta,
		Stats:          body.Stats,
		MaxParallel:    body.MaxParallel,
	})
	if err != nil {
		serverError(w, "register failed", err)
		return
	}
	// A registration means the agent restarted, so any pending restart request
	// is already satisfied. SSE delivers it without consuming it — only the
	// heartbeat fallback does — so without this the next beat would ask the
	// machine to restart (or reinstall) a second time.
	app.mu.Lock()
	delete(app.restartWanted, ag.ID)
	app.mu.Unlock()
	app.modules.keepOnly(ag.ID, ag.Modules)

	// A registration also means a fresh process, so anything still marked in
	// flight for this agent died with the one before it. Without this, a
	// machine that restarts faster than the offline sweep (45s) leaves its
	// tasks running forever with nobody executing them.
	orphaned, err := app.store.FailAgentTasks(ag.ID, "agent restarted")
	if err != nil {
		log.Printf("register: fail orphaned tasks: %v", err)
	}
	for i := range orphaned {
		log.Printf("task %s failed: agent restarted", orphaned[i].ID)
		app.hub.Broadcast(Event{Type: evTaskDone, Task: &orphaned[i]})
	}

	ag.Online = true
	app.markOnline(ag.ID)
	app.hub.Broadcast(Event{Type: evAgentRegistered, Agent: &ag})
	writeJSON(w, http.StatusOK, ag)
}

func (app *App) handleHeartbeat(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validID(id) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	var body struct {
		RunningTaskIDs []string   `json:"running_task_ids"`
		Stats          *HostStats `json:"stats"`
	}
	// Body is informational; tolerate an empty one.
	_ = json.NewDecoder(r.Body).Decode(&body)

	// A loopback heartbeat must not clobber a good LAN address, and neither
	// must an observed one on a machine that declared where to reach it.
	hbIP := app.clientIP(r)
	if isLoopbackIP(hbIP) {
		hbIP = ""
	} else if ag, err := app.store.GetAgent(id); err == nil && ag.AdvertiseIP != "" {
		hbIP = ""
	}
	if err := app.store.Heartbeat(id, hbIP); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, "unknown agent — re-register", http.StatusNotFound)
			return
		}
		serverError(w, "heartbeat failed", err)
		return
	}
	app.markOnline(id)
	if body.Stats != nil {
		if err := app.store.UpdateAgentStats(id, *body.Stats); err != nil {
			log.Printf("update agent stats: %v", err)
		}
	}
	cancel, err := app.store.CancelRequestedIDs(id)
	if err != nil {
		serverError(w, "heartbeat failed", err)
		return
	}
	writeJSON(w, http.StatusOK, heartbeatReply{
		Cancel:  cancel,
		Restart: app.takeRestart(id),
		Watch:   app.modules.watched(app.now()),
		Actions: app.modules.pendingFor(id),
		Resend:  app.missingModules(id),
	})
}

// handleDeleteAgent removes a machine from the hive — the uninstall flow. The
// path segment accepts an agent id or its name. The daemon on that machine
// must already be stopped: a live one re-registers on its next heartbeat 404.
func (app *App) handleDeleteAgent(w http.ResponseWriter, r *http.Request) {
	ag, failed, err := app.store.DeleteAgent(r.PathValue("id"))
	if errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "agent not found", http.StatusNotFound)
		return
	}
	if err != nil {
		serverError(w, "delete failed", err)
		return
	}
	for i := range failed {
		log.Printf("task %s failed: agent removed", failed[i].ID)
		app.hub.Broadcast(Event{Type: evTaskDone, Task: &failed[i]})
	}
	app.mu.Lock()
	delete(app.online, ag.ID)
	app.mu.Unlock()
	app.modules.dropAgent(ag.ID)
	log.Printf("agent removed: %s (%s)", ag.Name, ag.Hostname)
	app.hub.Broadcast(Event{Type: evAgentRemoved, Agent: &ag})
	w.WriteHeader(http.StatusNoContent)
}

// handleRestartAgent asks one machine (by id or name) to restart its daemon.
// The agent re-executes its binary, so this is how a replaced binary gets
// picked up without knowing whether the box runs systemd, launchd or a
// scheduled task. Delivery mirrors cancel: SSE now, heartbeat as the fallback
// that actually guarantees it.
func (app *App) handleRestartAgent(w http.ResponseWriter, r *http.Request) {
	app.requestAgentRestart(w, r, false)
}

// handleReinstallAgent additionally re-runs the server's installer on the
// machine first — the only way to refresh what sits around the binary: the
// service definition, the launcher, the config, the Claude skill.
func (app *App) handleReinstallAgent(w http.ResponseWriter, r *http.Request) {
	app.requestAgentRestart(w, r, true)
}

func (app *App) requestAgentRestart(w http.ResponseWriter, r *http.Request, reinstall bool) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	var body restartReq
	_ = json.NewDecoder(r.Body).Decode(&body) // body is optional
	body.Reinstall = reinstall

	idOrName := r.PathValue("id")
	ag, err := app.store.GetAgent(idOrName)
	if errors.Is(err, sql.ErrNoRows) {
		ag, err = app.store.GetAgentByName(idOrName)
	}
	if errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "agent not found", http.StatusNotFound)
		return
	}
	if err != nil {
		serverError(w, "restart failed", err)
		return
	}

	app.mu.Lock()
	app.restartWanted[ag.ID] = body
	app.mu.Unlock()

	log.Printf("%s requested: %s (force=%v)", body.what(), ag.Name, body.Force)
	app.hub.Broadcast(Event{Type: evAgentRestart, AgentID: ag.ID, Restart: &body})
	ag.Online = app.now()-ag.LastSeen <= offlineAfterSec
	writeJSON(w, http.StatusOK, ag)
}

// takeRestart consumes a pending restart request for an agent, if any.
func (app *App) takeRestart(agentID string) *restartReq {
	app.mu.Lock()
	defer app.mu.Unlock()
	req, ok := app.restartWanted[agentID]
	if !ok {
		return nil
	}
	delete(app.restartWanted, agentID)
	return &req
}

func (app *App) handleListAgents(w http.ResponseWriter, r *http.Request) {
	agents, err := app.store.ListAgents()
	if err != nil {
		serverError(w, "list failed", err)
		return
	}
	now := app.now()
	for i := range agents {
		agents[i].Online = now-agents[i].LastSeen <= offlineAfterSec
	}
	writeJSON(w, http.StatusOK, agents)
}

// --- Tasks -----------------------------------------------------------------

func (app *App) handleSubmitTask(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 10<<20) // prompts can be large
	var body struct {
		Prompt         string   `json:"prompt"`
		Runner         string   `json:"runner"`
		TargetName     string   `json:"target_name"`
		TargetAccount  string   `json:"target_account"`
		TargetTags     []string `json:"target_tags"`
		Workdir        string   `json:"workdir"`
		Model          string   `json:"model"`
		PermissionMode string   `json:"permission_mode"`
		TimeoutSec     int      `json:"timeout_sec"`
		SubmittedBy    string   `json:"submitted_by"`
		RunAt          int64    `json:"run_at"`     // unix time; hold it until then
		ExpiresAt      int64    `json:"expires_at"` // unix time; drop it if unclaimed by then
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(body.Prompt) == "" {
		http.Error(w, "empty prompt", http.StatusBadRequest)
		return
	}
	if body.Runner != "" && !validRunners[body.Runner] {
		http.Error(w, "invalid runner (claude|shell)", http.StatusBadRequest)
		return
	}
	if body.PermissionMode != "" && !permissionModes[body.PermissionMode] {
		http.Error(w, "invalid permission_mode", http.StatusBadRequest)
		return
	}
	if body.TimeoutSec < 0 || body.TimeoutSec > 24*3600 {
		http.Error(w, "timeout_sec out of range (0..86400)", http.StatusBadRequest)
		return
	}
	body.TargetName = strings.TrimSpace(body.TargetName)
	body.TargetAccount = strings.TrimSpace(body.TargetAccount)
	if body.TargetName != "" {
		ag, err := app.store.GetAgentByName(body.TargetName)
		if err != nil {
			http.Error(w, "target agent not found", http.StatusNotFound)
			return
		}
		// Catch a contradiction at submit time rather than letting the task sit
		// queued forever because the named machine will never accept it.
		if !acceptsAccount(ag.AcceptAccounts, body.TargetAccount) {
			if body.TargetAccount == "" {
				http.Error(w, fmt.Sprintf("agent %q only runs tasks labeled: %s (add -A)",
					ag.Name, strings.Join(ag.AcceptAccounts, ", ")), http.StatusBadRequest)
			} else {
				http.Error(w, fmt.Sprintf("agent %q does not accept %q tasks (accepts: %s)",
					ag.Name, body.TargetAccount, strings.Join(ag.AcceptAccounts, ", ")), http.StatusBadRequest)
			}
			return
		}
	}
	// A task with a future run_at is written down but not claimable yet: the
	// sweep releases it when its time comes, and until then it is visible as
	// "scheduled" alongside everything else.
	status := ""
	if body.RunAt > app.now() {
		status = statusScheduled
	} else {
		body.RunAt = 0
	}
	t, err := app.store.CreateTask(Task{
		Status:         status,
		RunAt:          body.RunAt,
		ExpiresAt:      body.ExpiresAt,
		Prompt:         body.Prompt,
		Runner:         body.Runner,
		TargetName:     body.TargetName,
		TargetAccount:  body.TargetAccount,
		TargetTags:     body.TargetTags,
		Workdir:        body.Workdir,
		Model:          body.Model,
		PermissionMode: body.PermissionMode,
		TimeoutSec:     body.TimeoutSec,
		SubmittedBy:    body.SubmittedBy,
	})
	if err != nil {
		serverError(w, "save failed", err)
		return
	}
	app.hub.Broadcast(Event{Type: evTaskQueued, Task: &t})
	writeJSON(w, http.StatusCreated, t)
}

func (app *App) handleListTasks(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	tasks, err := app.store.ListTasks(r.URL.Query().Get("status"), r.URL.Query().Get("agent"), limit)
	if err != nil {
		serverError(w, "list failed", err)
		return
	}
	writeJSON(w, http.StatusOK, tasks)
}

func (app *App) handleGetTask(w http.ResponseWriter, r *http.Request) {
	t, ok := app.taskFromPath(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, t)
}

func (app *App) handleGetOutput(w http.ResponseWriter, r *http.Request) {
	t, ok := app.taskFromPath(w, r)
	if !ok {
		return
	}
	after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	chunks, err := app.store.GetOutput(t.ID, after)
	if err != nil {
		serverError(w, "read failed", err)
		return
	}
	next := after
	if len(chunks) > 0 {
		next = chunks[len(chunks)-1].Seq
	}
	writeJSON(w, http.StatusOK, map[string]any{"chunks": chunks, "next": next})
}

func (app *App) handleClaim(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	var body struct {
		AgentID string `json:"agent_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !validID(body.AgentID) {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	t, ok, err := app.store.ClaimNext(body.AgentID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, "unknown agent — re-register", http.StatusNotFound)
			return
		}
		serverError(w, "claim failed", err)
		return
	}
	if !ok {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	app.hub.Broadcast(Event{Type: evTaskClaimed, Task: &t})
	writeJSON(w, http.StatusOK, t)
}

func (app *App) handleStartTask(w http.ResponseWriter, r *http.Request) {
	t, ok := app.taskFromPath(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	var body struct {
		AgentID string `json:"agent_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if err := app.store.StartTask(t.ID, body.AgentID); err != nil {
		if errors.Is(err, errConflict) {
			http.Error(w, "task is not claimed by this agent", http.StatusConflict)
			return
		}
		serverError(w, "start failed", err)
		return
	}
	t, _ = app.store.GetTask(t.ID)
	app.hub.Broadcast(Event{Type: evTaskRunning, Task: &t})
	writeJSON(w, http.StatusOK, t)
}

func (app *App) handleAppendOutput(w http.ResponseWriter, r *http.Request) {
	t, ok := app.taskFromPath(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var body struct {
		Seq   int64  `json:"seq"`
		Chunk string `json:"chunk"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	stored, err := app.store.AppendOutput(t.ID, body.Seq, body.Chunk)
	if err != nil {
		serverError(w, "append failed", err)
		return
	}
	if stored {
		app.hub.Broadcast(Event{Type: evTaskOutput, TaskID: t.ID, Seq: body.Seq, Chunk: body.Chunk})
	}
	writeJSON(w, http.StatusOK, map[string]bool{"stored": stored})
}

func (app *App) handleCompleteTask(w http.ResponseWriter, r *http.Request) {
	t, ok := app.taskFromPath(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var body struct {
		AgentID    string `json:"agent_id"`
		Status     string `json:"status"`
		ExitCode   *int   `json:"exit_code"`
		ResultText string `json:"result_text"`
		Error      string `json:"error"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if !terminalStatus(body.Status) {
		http.Error(w, "status must be succeeded|failed|timeout|cancelled", http.StatusBadRequest)
		return
	}
	err := app.store.CompleteTask(t.ID, body.AgentID, body.Status, body.ExitCode, body.ResultText, body.Error)
	if err != nil {
		if errors.Is(err, errConflict) {
			http.Error(w, "task is not claimed/running by this agent", http.StatusConflict)
			return
		}
		serverError(w, "complete failed", err)
		return
	}
	t, _ = app.store.GetTask(t.ID)
	app.hub.Broadcast(Event{Type: evTaskDone, Task: &t})
	writeJSON(w, http.StatusOK, t)
}

func (app *App) handleCancelTask(w http.ResponseWriter, r *http.Request) {
	t, ok := app.taskFromPath(w, r)
	if !ok {
		return
	}
	t, direct, err := app.store.CancelTask(t.ID)
	if err != nil {
		if errors.Is(err, errConflict) {
			http.Error(w, "task already finished", http.StatusConflict)
			return
		}
		serverError(w, "cancel failed", err)
		return
	}
	if direct {
		app.hub.Broadcast(Event{Type: evTaskDone, Task: &t})
	} else {
		// Nudge the executing agent over SSE; the heartbeat response is the
		// reliable fallback channel.
		app.hub.Broadcast(Event{Type: evTaskCancel, TaskID: t.ID, Task: &t})
	}
	writeJSON(w, http.StatusOK, t)
}

func (app *App) handleHealth(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{"ok": true}
	if st := app.identify(r); st == authBearer || st == authCookie || isLoopbackIP(app.clientIP(r)) {
		out["version"] = version
	}
	writeJSON(w, http.StatusOK, out)
}

// handleInstallToken returns the shared token so the dashboard can bake it into
// the installer one-liners. Safe to expose to a cookie session: that cookie can
// already queue prompts on every machine. Keep it on its own endpoint (not
// folded into /api/info) and uncached.
func (app *App) handleInstallToken(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"token": app.cfg.Token})
}

// handleInfo reports the command center's own identity, host health, and hive
// totals — the dashboard's top panel.
func (app *App) handleInfo(w http.ResponseWriter, r *http.Request) {
	agents, err := app.store.ListAgents()
	if err != nil {
		serverError(w, "info failed", err)
		return
	}
	now := app.now()
	online := 0
	for _, ag := range agents {
		if now-ag.LastSeen <= offlineAfterSec {
			online++
		}
	}
	counts, err := app.store.TaskCounts()
	if err != nil {
		serverError(w, "info failed", err)
		return
	}
	day, err := app.store.Stats24h()
	if err != nil {
		serverError(w, "info failed", err)
		return
	}
	var tasksTotal int64
	for _, n := range counts {
		tasksTotal += n
	}
	hostname, _ := os.Hostname()
	writeJSON(w, http.StatusOK, map[string]any{
		"version":       version,
		"hostname":      hostname,
		"os":            runtime.GOOS,
		"arch":          runtime.GOARCH,
		"started_at":    app.startedAt,
		"agents_online": online,
		"agents_total":  len(agents),
		"task_counts":   counts,
		"tasks_total":   tasksTotal,
		"tasks_24h":     day,
		"streams":       app.hub.Count(),
		"db_bytes":      app.store.DBSize(),
		"stats":         app.serverStats(),
	})
}

// --- helpers ---------------------------------------------------------------

// taskFromPath resolves the {id} path value (full id or unique prefix) to a
// task, writing the error response itself when resolution fails.
func (app *App) taskFromPath(w http.ResponseWriter, r *http.Request) (Task, bool) {
	id := r.PathValue("id")
	if !validIDPrefix(id) {
		http.Error(w, "not found", http.StatusNotFound)
		return Task{}, false
	}
	t, err := app.store.GetTask(id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, "not found", http.StatusNotFound)
		} else if strings.Contains(err.Error(), "ambiguous") {
			http.Error(w, err.Error(), http.StatusConflict)
		} else {
			serverError(w, "lookup failed", err)
		}
		return Task{}, false
	}
	return t, true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// validID reports whether id has the exact shape of our 16-byte hex ids.
func validID(id string) bool {
	return len(id) == 32 && validIDPrefix(id)
}

// validIDPrefix reports whether id could be a (git-style) prefix of an id:
// 4..32 lowercase hex chars.
func validIDPrefix(id string) bool {
	if len(id) < 4 || len(id) > 32 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// isLoopbackIP reports whether s parses as a loopback address.
func isLoopbackIP(s string) bool {
	ip := net.ParseIP(s)
	return ip != nil && ip.IsLoopback()
}

// isLoopbackHost also catches "localhost", which ParseIP does not.
func isLoopbackHost(host string) bool {
	return host == "localhost" || isLoopbackIP(host)
}

// --- schedules --------------------------------------------------------------

func (app *App) handleCreateSchedule(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var body Schedule
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	body.Name = strings.TrimSpace(body.Name)
	body.Spec = strings.TrimSpace(body.Spec)
	if body.Name == "" || strings.TrimSpace(body.Prompt) == "" {
		http.Error(w, "name and prompt are required", http.StatusBadRequest)
		return
	}
	if err := parseSpec(body.Spec); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	// A @wake schedule has no clock, so it can only be aimed at one machine —
	// there is no "online" moment for "any machine with these tags".
	if strings.EqualFold(body.Spec, specWake) && body.TargetName == "" {
		http.Error(w, "@wake needs a target machine (-t): it fires when that machine comes online",
			http.StatusBadRequest)
		return
	}
	if body.TZ != "" {
		if _, err := time.LoadLocation(body.TZ); err != nil {
			http.Error(w, "unknown timezone: "+body.TZ, http.StatusBadRequest)
			return
		}
	}

	sc, err := app.store.CreateSchedule(body)
	if err == nil {
		app.materialize(sc) // write its first run down straight away
	}
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			http.Error(w, "a schedule named "+body.Name+" already exists", http.StatusConflict)
			return
		}
		serverError(w, "create failed", err)
		return
	}
	log.Printf("schedule created: %s (%s)", sc.Name, sc.Spec)
	writeJSON(w, http.StatusCreated, sc)
}

func (app *App) handleListSchedules(w http.ResponseWriter, r *http.Request) {
	out, err := app.store.ListSchedules()
	if err != nil {
		serverError(w, "list failed", err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (app *App) handleDeleteSchedule(w http.ResponseWriter, r *http.Request) {
	if sc, err := app.store.GetSchedule(r.PathValue("id")); err == nil {
		if err := app.store.DropPendingRun(sc.ID); err != nil {
			log.Printf("schedule %s: drop pending run: %v", sc.Name, err)
		}
	}
	if err := app.store.DeleteSchedule(r.PathValue("id")); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, "schedule not found", http.StatusNotFound)
			return
		}
		serverError(w, "delete failed", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handlePatchSchedule pauses or resumes, and can run one now.
func (app *App) handlePatchSchedule(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	var body struct {
		Enabled *bool `json:"enabled,omitempty"`
		RunNow  bool  `json:"run_now,omitempty"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)

	sc, err := app.store.GetSchedule(r.PathValue("id"))
	if errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "schedule not found", http.StatusNotFound)
		return
	}
	if err != nil {
		serverError(w, "update failed", err)
		return
	}

	if body.RunNow {
		// Release the waiting run now instead of at its time. Overlap still
		// applies — a manual run should not collide with one already going.
		pending, perr := app.store.PendingRun(sc.ID)
		if perr != nil {
			http.Error(w, "no waiting run to release", http.StatusConflict)
			return
		}
		app.activate(pending, app.now())
		app.materialize(sc)
		sc, _ = app.store.GetSchedule(sc.ID)
	}
	if body.Enabled != nil {
		if sc, err = app.store.SetScheduleEnabled(sc.ID, *body.Enabled); err != nil {
			serverError(w, "update failed", err)
			return
		}
		// A paused schedule must stop showing a run that is never coming; a
		// resumed one needs its next run written down again.
		if *body.Enabled {
			app.materialize(sc)
		} else if err := app.store.DropPendingRun(sc.ID); err != nil {
			log.Printf("schedule %s: drop pending run: %v", sc.Name, err)
		}
	}
	writeJSON(w, http.StatusOK, sc)
}

// serverError answers a 500 with a stable message and logs the real cause,
// which the client must never see but the operator always needs.
func serverError(w http.ResponseWriter, msg string, err error) {
	log.Printf("%s: %v", msg, err)
	http.Error(w, msg, http.StatusInternalServerError)
}
