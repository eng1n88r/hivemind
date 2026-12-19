package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/hex"
	"errors"
	"io/fs"
	"log"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"
)

//go:embed web
var webFS embed.FS

const (
	// An agent heartbeats every 15s (agent.go); it counts as offline after
	// three missed beats.
	offlineAfterSec = 45
	// A task claimed but not started within this window goes back to the queue.
	claimStaleSec = 60
	// How often the server checks for offline agents and stale claims.
	sweepInterval = 15 * time.Second
)

// ServerConfig holds `hivemind serve` runtime configuration from environment variables.
type ServerConfig struct {
	Port           string
	DataDir        string
	BinDir         string // cross-compiled binaries for the one-liner installer
	Token          string
	TLSCert        string // both set → serve HTTPS directly
	TLSKey         string
	MaxTaskAgeDays int
	MaxOutputMB    int64
	// DotfilesRepo is baked into every installer, so a new machine can run
	// `hivemind config pull` without being told where the config lives.
	DotfilesRepo string

	BindAddr       string
	TrustedProxies []netip.Prefix
	AllowedHosts   []string
}

func loadServerConfig() ServerConfig {
	proxies, err := parseTrustedProxies(os.Getenv("TRUSTED_PROXIES"))
	if err != nil {
		log.Fatal(err)
	}
	hosts, err := parseAllowedHosts(os.Getenv("ALLOWED_HOSTS"))
	if err != nil {
		log.Fatal(err)
	}
	return ServerConfig{
		BindAddr:       os.Getenv("BIND_ADDR"),
		TrustedProxies: proxies,
		AllowedHosts:   hosts,
		Port:           env("PORT", "7833"),
		DataDir:        env("DATA_DIR", "/data"),
		BinDir:         env("BIN_DIR", "bin"), // `make release` output; docker sets /opt/hivemind/bin
		Token:          os.Getenv("HIVEMIND_TOKEN"),
		TLSCert:        os.Getenv("TLS_CERT"),
		TLSKey:         os.Getenv("TLS_KEY"),
		MaxTaskAgeDays: envInt("MAX_TASK_AGE_DAYS", 30),
		MaxOutputMB:    int64(envInt("MAX_OUTPUT_MB", 10)),
		DotfilesRepo:   os.Getenv("DOTFILES_REPO"),
	}
}

// App bundles the shared dependencies passed to HTTP handlers.
type App struct {
	cfg    ServerConfig
	store  *Store
	auth   *Auth
	hub    *Hub
	logins *loginLimiter

	// Last known online state per agent id, for detecting online↔offline
	// transitions to broadcast. Guarded by mu.
	mu     sync.Mutex
	online map[string]bool

	// Agent ids with a restart pending, and whether it was forced. SSE
	// delivers it in a moment; this is what the heartbeat falls back to when
	// the stream is down. In memory on purpose — a request that outlives a
	// server restart would be a surprise, not a feature. Guarded by mu.
	restartWanted map[string]restartReq

	modules *moduleState

	// nowFn is swappable in tests to fake liveness cutoffs.
	nowFn func() int64

	startedAt int64

	// The server host's own stats, cached for the dashboard panel. Guarded by
	// statsMu; refreshed at most once a minute.
	statsMu     sync.Mutex
	hostStats   HostStats
	hostStatsAt time.Time

	// sha256 of each bundled binary, keyed by file name. Hashing 20MB per
	// agent poll would be silly; entries are invalidated by size+mtime.
	binMu   sync.Mutex
	binSums map[string]binSum
}

func newApp(cfg ServerConfig, store *Store) *App {
	return &App{
		cfg:           cfg,
		store:         store,
		auth:          NewAuth(cfg.Token),
		hub:           NewHub(),
		logins:        newLoginLimiter(tokenFailMax, tokenFailWindow, tokenLockFor),
		online:        make(map[string]bool),
		restartWanted: make(map[string]restartReq),
		modules:       newModuleState(),
		binSums:       make(map[string]binSum),
		nowFn:         func() int64 { return time.Now().Unix() },
		startedAt:     time.Now().Unix(),
	}
}

func (app *App) now() int64 { return app.nowFn() }

// serverStats returns the server host's own health snapshot, cached for 60s —
// collection shells out (df, vm_stat, …) and must not run per request.
func (app *App) serverStats() HostStats {
	app.statsMu.Lock()
	defer app.statsMu.Unlock()
	if time.Since(app.hostStatsAt) > time.Minute {
		app.hostStats = collectHostStats()
		app.hostStatsAt = time.Now()
	}
	return app.hostStats
}

// markOnline records liveness from a register/heartbeat and broadcasts the
// offline→online transition.
func (app *App) markOnline(agentID string) {
	app.mu.Lock()
	was, seen := app.online[agentID]
	app.online[agentID] = true
	app.mu.Unlock()
	if seen && !was {
		if ag, err := app.store.GetAgent(agentID); err == nil {
			ag.Online = true
			app.hub.Broadcast(Event{Type: evAgentOnline, Agent: &ag})
			go app.fireWakeSchedules(ag.Name)
		}
	}
}

func runServe() {
	cfg := loadServerConfig()

	fatal, warning := checkServerToken(cfg.Token)
	if fatal != "" {
		log.Fatal(fatal)
	}
	if warning != "" {
		log.Print(warning)
	}

	store, err := NewStore(cfg)
	if err != nil {
		log.Fatalf("init store: %v", err)
	}
	defer store.Close()

	app := newApp(cfg, store)

	stop := make(chan struct{})
	go app.sweepLoop(stop)
	go app.pruneLoop(stop)

	srv := newHTTPServer(cfg, app.routes())

	go func() {
		var err error
		if cfg.TLSCert != "" && cfg.TLSKey != "" {
			log.Printf("hivemind listening on %s with TLS (data dir: %s)", srv.Addr, cfg.DataDir)
			err = srv.ListenAndServeTLS(cfg.TLSCert, cfg.TLSKey)
		} else {
			log.Printf("hivemind listening on %s (data dir: %s)", srv.Addr, cfg.DataDir)
			err = srv.ListenAndServe()
		}
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("server: %v", err)
		}
	}()

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	<-sig
	log.Println("shutting down…")
	close(stop)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		log.Printf("shutdown: %v", err)
	}
}

// sweepLoop periodically detects offline agents, fails their in-flight tasks,
// and requeues stale claims.
func (app *App) sweepLoop(stop <-chan struct{}) {
	ticker := time.NewTicker(sweepInterval)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			app.sweepOnce()
		}
	}
}

// sweepOnce runs one sweep pass. Split out so tests can drive it directly.
func (app *App) sweepOnce() {
	now := app.now()

	agents, err := app.store.ListAgents()
	if err != nil {
		log.Printf("sweep: list agents: %v", err)
		return
	}
	for _, ag := range agents {
		online := now-ag.LastSeen <= offlineAfterSec
		app.mu.Lock()
		was, seen := app.online[ag.ID]
		app.online[ag.ID] = online
		app.mu.Unlock()
		if seen && was && !online {
			a := ag
			a.Online = false
			app.hub.Broadcast(Event{Type: evAgentOffline, Agent: &a})
			log.Printf("agent offline: %s (%s)", ag.Name, ag.Hostname)
		}
		if !online {
			app.modules.dropAgent(ag.ID)
		}
	}

	failed, err := app.store.FailLostTasks(now - offlineAfterSec)
	if err != nil {
		log.Printf("sweep: fail lost tasks: %v", err)
	}
	for i := range failed {
		log.Printf("task %s failed: agent lost", failed[i].ID)
		app.hub.Broadcast(Event{Type: evTaskDone, Task: &failed[i]})
	}

	requeued, err := app.store.RequeueStaleClaims(now - claimStaleSec)
	if err != nil {
		log.Printf("sweep: requeue stale claims: %v", err)
	}
	for i := range requeued {
		log.Printf("task %s requeued: claimed but never started", requeued[i].ID)
		app.hub.Broadcast(Event{Type: evTaskQueued, Task: &requeued[i]})
	}

	expired, err := app.store.ExpireTasks(now)
	if err != nil {
		log.Printf("sweep: expire tasks: %v", err)
	}
	for i := range expired {
		log.Printf("task %s cancelled: expired before any machine claimed it", expired[i].ID)
		app.hub.Broadcast(Event{Type: evTaskDone, Task: &expired[i]})
	}

	app.activateDueTasks(now)
	app.materializeSchedules()
}

// activateDueTasks moves scheduled tasks into the queue as their time arrives.
// Everything about triggering happens here, on tasks — a schedule's only job is
// to keep one materialised run waiting.
func (app *App) activateDueTasks(now int64) {
	due, err := app.store.DueScheduledTasks(now)
	if err != nil {
		log.Printf("sweep: due scheduled tasks: %v", err)
		return
	}
	for _, t := range due {
		app.activate(t, now)
	}
}

// activate queues one scheduled task and lines up its schedule's next run.
func (app *App) activate(t Task, now int64) {
	sc, haveSchedule := Schedule{}, false
	if t.ScheduleID != "" {
		if got, err := app.store.GetSchedule(t.ScheduleID); err == nil {
			sc, haveSchedule = got, true
		}
	}

	// Overlap: a recurring task whose previous run is still going skips its
	// turn rather than stacking a second one onto the same machine. These are
	// prompts and commands with side effects.
	if haveSchedule && sc.LastTaskID != "" {
		if prev, err := app.store.GetTask(sc.LastTaskID); err == nil && !terminalStatus(prev.Status) {
			log.Printf("schedule %s: skipped, previous run %s is still %s", sc.Name, prev.ID, prev.Status)
			if skipped, err := app.store.SkipScheduledTask(t.ID,
				"skipped: the previous run of this schedule was still "+prev.Status); err == nil {
				app.hub.Broadcast(Event{Type: evTaskDone, Task: &skipped})
			}
			app.recordFired(sc, sc.LastTaskID, now)
			return
		}
	}

	var expires int64
	if haveSchedule && sc.MaxDelaySec > 0 {
		expires = now + int64(sc.MaxDelaySec)
	} else {
		expires = t.ExpiresAt
	}
	queued, err := app.store.ActivateScheduledTask(t.ID, expires)
	if err != nil {
		if !errors.Is(err, errConflict) { // conflict = something else activated it first
			log.Printf("activate task %s: %v", t.ID, err)
		}
		return
	}
	log.Printf("task %s: scheduled → queued", queued.ID)
	app.hub.Broadcast(Event{Type: evTaskQueued, Task: &queued})

	if haveSchedule {
		app.recordFired(sc, queued.ID, now)
	}
}

// recordFired advances a schedule past the run just activated.
func (app *App) recordFired(sc Schedule, taskID string, now int64) {
	next, err := nextRun(sc, time.Unix(now, 0))
	if err != nil {
		log.Printf("schedule %s: next run: %v", sc.Name, err)
		return
	}
	if err := app.store.MarkScheduleFired(sc, taskID, now, next); err != nil && !errors.Is(err, errConflict) {
		log.Printf("schedule %s: mark fired: %v", sc.Name, err)
	}
}

// materializeSchedules keeps exactly one waiting run per enabled schedule, so
// the task list shows what is coming rather than only what has happened.
func (app *App) materializeSchedules() {
	scheds, err := app.store.ListSchedules()
	if err != nil {
		log.Printf("sweep: list schedules: %v", err)
		return
	}
	for _, sc := range scheds {
		if !sc.Enabled {
			continue
		}
		app.materialize(sc)
	}
}

// materialize writes a schedule's next run as a scheduled task, unless one is
// already waiting. A @wake run carries run_at 0: no clock will release it, only
// its machine coming online.
func (app *App) materialize(sc Schedule) {
	if _, err := app.store.PendingRun(sc.ID); err == nil {
		return // one is already waiting
	} else if !errors.Is(err, sql.ErrNoRows) {
		log.Printf("schedule %s: pending run: %v", sc.Name, err)
		return
	}
	t := sc.taskFrom(0) // the expiry window opens at activation, not now
	t.Status = statusScheduled
	t.ScheduleID = sc.ID
	t.RunAt = sc.NextAt
	created, err := app.store.CreateTask(t)
	if err != nil {
		log.Printf("schedule %s: materialize: %v", sc.Name, err)
		return
	}
	app.hub.Broadcast(Event{Type: evTaskQueued, Task: &created})
}

// fireWakeSchedules releases the runs waiting on a machine that just came
// online, at most once per calendar day per schedule. This is the trigger that
// suits a laptop: it is reliably online at some point most days, and reliably
// asleep at whatever hour a clock schedule would have picked.
func (app *App) fireWakeSchedules(agentName string) {
	waiting, err := app.store.WakeScheduledTasks(agentName)
	if err != nil {
		log.Printf("wake tasks for %s: %v", agentName, err)
		return
	}
	now := app.now()
	for _, t := range waiting {
		if t.ScheduleID != "" {
			sc, err := app.store.GetSchedule(t.ScheduleID)
			if err != nil {
				continue
			}
			if sameDay(sc.LastFiredAt, now, sc.location()) {
				continue // already run today
			}
		}
		app.activate(t, now)
	}
	app.materializeSchedules()
}

func (app *App) pruneLoop(stop <-chan struct{}) {
	ticker := time.NewTicker(1 * time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			if n, err := app.store.Prune(); err != nil {
				log.Printf("prune: %v", err)
			} else if n > 0 {
				log.Printf("pruned %d finished task(s)", n)
			}
		}
	}
}

func (app *App) routes() http.Handler {
	mux := http.NewServeMux()

	// Static assets — served from the embedded web/ dir, no auth needed.
	sub, err := fs.Sub(webFS, "web")
	if err != nil {
		log.Fatalf("embed sub: %v", err)
	}
	assets := staticCache(sub, http.FileServer(http.FS(sub)))
	mux.Handle("GET /static/", http.StripPrefix("/static/", assets))

	// Auth + health.
	mux.HandleFunc("GET /login", app.handleLoginPage)
	mux.HandleFunc("POST /api/login", app.handleLogin)
	mux.HandleFunc("POST /api/logout", app.requireAuth(app.handleLogout))
	mux.HandleFunc("GET /api/health", app.handleHealth)
	mux.HandleFunc("GET /api/info", app.requireAuth(app.handleInfo))

	// One-liner installer + the binaries it downloads.
	mux.HandleFunc("GET /api/install-token", app.requireAuth(app.handleInstallToken))
	mux.HandleFunc("GET /install.sh", app.handleInstallScript)
	mux.HandleFunc("GET /install.ps1", app.handleInstallScript)
	mux.HandleFunc("GET /bin/{name}", app.requireAuth(app.handleBinary))
	mux.HandleFunc("GET /api/update/{os}/{arch}", app.requireAuth(app.handleUpdateInfo))
	mux.HandleFunc("POST /api/update", app.requireAuth(app.handleBroadcastUpdate))

	// UI.
	mux.HandleFunc("GET /", app.requireAuthPage(app.handleIndex))

	// Agents.
	mux.HandleFunc("POST /api/agents", app.requireAuth(app.handleRegisterAgent))
	mux.HandleFunc("PUT /api/agents/{id}/heartbeat", app.requireAuth(app.handleHeartbeat))
	mux.HandleFunc("GET /api/agents", app.requireAuth(app.handleListAgents))
	mux.HandleFunc("DELETE /api/agents/{id}", app.requireAuth(app.handleDeleteAgent))
	mux.HandleFunc("POST /api/agents/{id}/restart", app.requireAuth(app.handleRestartAgent))
	mux.HandleFunc("POST /api/agents/{id}/reinstall", app.requireAuth(app.handleReinstallAgent))

	// Modules.
	mux.HandleFunc("GET /api/modules/{name}", app.requireAuth(app.handleListModule))
	mux.HandleFunc("POST /api/modules/{name}/watch", app.requireAuth(app.handleWatchModule))
	mux.HandleFunc("PUT /api/agents/{id}/modules/{name}", app.requireAuth(app.handlePushModule))
	mux.HandleFunc("GET /api/agents/{id}/modules/{name}", app.requireAuth(app.handleGetModule))
	mux.HandleFunc("POST /api/agents/{id}/modules/{name}/actions", app.requireAuth(app.handleModuleAction))
	mux.HandleFunc("POST /api/agents/{id}/modules/{name}/actions/{aid}/result", app.requireAuth(app.handleModuleActionResult))

	// Tasks.
	mux.HandleFunc("POST /api/schedules", app.requireAuth(app.handleCreateSchedule))
	mux.HandleFunc("GET /api/schedules", app.requireAuth(app.handleListSchedules))
	mux.HandleFunc("PATCH /api/schedules/{id}", app.requireAuth(app.handlePatchSchedule))
	mux.HandleFunc("DELETE /api/schedules/{id}", app.requireAuth(app.handleDeleteSchedule))

	mux.HandleFunc("POST /api/tasks", app.requireAuth(app.handleSubmitTask))
	mux.HandleFunc("GET /api/tasks", app.requireAuth(app.handleListTasks))
	mux.HandleFunc("GET /api/tasks/{id}", app.requireAuth(app.handleGetTask))
	mux.HandleFunc("GET /api/tasks/{id}/output", app.requireAuth(app.handleGetOutput))
	mux.HandleFunc("POST /api/claim", app.requireAuth(app.handleClaim))
	mux.HandleFunc("POST /api/tasks/{id}/start", app.requireAuth(app.handleStartTask))
	mux.HandleFunc("POST /api/tasks/{id}/output", app.requireAuth(app.handleAppendOutput))
	mux.HandleFunc("POST /api/tasks/{id}/complete", app.requireAuth(app.handleCompleteTask))
	mux.HandleFunc("POST /api/tasks/{id}/cancel", app.requireAuth(app.handleCancelTask))

	// Events (dashboard via cookie, agents via Bearer).
	mux.HandleFunc("GET /api/events", app.requireAuth(app.handleEvents))

	return app.checkHost(securityHeaders(mux))
}

// staticCache adds a content-hash ETag + Cache-Control: no-cache to static
// assets. Embedded files have no mod time, so http.FileServer alone emits no
// validators and caches hold stale assets across releases.
func staticCache(sub fs.FS, next http.Handler) http.Handler {
	etags := map[string]string{}
	err := fs.WalkDir(sub, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(sub, p)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(b)
		etags[p] = `"` + hex.EncodeToString(sum[:8]) + `"`
		return nil
	})
	if err != nil {
		log.Fatalf("hash static assets: %v", err)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tag, ok := etags[strings.TrimPrefix(r.URL.Path, "/")]
		if ok {
			w.Header().Set("ETag", tag)
			w.Header().Set("Cache-Control", "no-cache")
			if strings.Contains(r.Header.Get("If-None-Match"), tag) {
				w.WriteHeader(http.StatusNotModified)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// securityHeaders adds defense-in-depth headers to every response. The strict
// CSP works because all assets are embedded and served from this origin —
// keep scripts/styles in external files under web/, never inline.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy",
			"default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; "+
				"connect-src 'self'; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}
