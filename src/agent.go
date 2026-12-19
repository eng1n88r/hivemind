package main

import (
	"context"
	"flag"
	"log"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	heartbeatInterval = 15 * time.Second
	claimPollInterval = 20 * time.Second
	registerBackoff   = 5 * time.Second
)

// AgentConfig holds `hivemind agent` runtime configuration from environment variables.
type AgentConfig struct {
	URL            string
	Token          string
	Name           string
	Account        string
	AcceptAccounts []string // empty = run any task; set = only these labels
	Tags           []string
	Runners        []string // empty → auto-detect (shell always, claude when found)
	Workdir        string
	MaxParallel    int
	ClaudeBin      string
	ConfigDir      string
	AllowDangerous bool
	AutoUpdate     bool // pull new binaries from the server (HIVEMIND_AUTOUPDATE=0 to pin)
	// AdvertiseIP is the address other machines should reach this one on,
	// when that is not the address its packets happen to leave from. A
	// multihomed box — a pi on both wifi and ethernet — is reported at
	// whichever interface won the route, which may not be the one you want
	// anyone using.
	AdvertiseIP string
	Modules     []string
	HerdrBin    string
	ExtraPath   string
}

// loadAgentConfig reads the environment, falling back to the installer's
// ~/.config/hivemind/config for anything unset. Reading that file directly is
// what lets the Windows service run the binary itself, instead of a .cmd
// wrapper launched by a hidden .vbs — a chain that is indistinguishable from
// malware persistence, and that antivirus software can quarantine.
//
// The environment still wins. A machine deliberately configured by env vars
// must not be redirected by a config file left lying around.
func loadAgentConfig() AgentConfig {
	hostname, _ := os.Hostname()
	file := parseConfigFile(configFile())
	env := func(key, def string) string {
		if v := os.Getenv(key); v != "" {
			return v
		}
		if v := file[key]; v != "" {
			return v
		}
		return def
	}
	name := env("HIVEMIND_AGENT_NAME", shortHost(hostname))
	maxParallel, err := strconv.Atoi(env("HIVEMIND_MAX_PARALLEL", "1"))
	if err != nil || maxParallel < 1 {
		maxParallel = 1
	}
	return AgentConfig{
		URL:            env("HIVEMIND_URL", ""),
		Token:          env("HIVEMIND_TOKEN", ""),
		Name:           name,
		Account:        env("HIVEMIND_ACCOUNT", "personal"),
		AcceptAccounts: splitCSV(env("HIVEMIND_ACCEPT_ACCOUNTS", "")),
		Tags:           splitCSV(env("HIVEMIND_TAGS", "")),
		Runners:        splitCSV(env("HIVEMIND_RUNNERS", "")),
		Workdir:        env("HIVEMIND_WORKDIR", ""),
		MaxParallel:    maxParallel,
		ClaudeBin:      env("HIVEMIND_CLAUDE_BIN", ""),
		ConfigDir:      env("HIVEMIND_CLAUDE_CONFIG_DIR", ""),
		AllowDangerous: env("HIVEMIND_ALLOW_DANGEROUS", "") == "1",
		AutoUpdate:     env("HIVEMIND_AUTOUPDATE", "1") != "0",
		AdvertiseIP:    env("HIVEMIND_IP", ""),
		Modules:        splitCSV(env("HIVEMIND_MODULES", "")),
		HerdrBin:       env("HIVEMIND_HERDR_BIN", "herdr"),
		ExtraPath:      env("HIVEMIND_PATH", ""),
	}
}

// shortHost strips the domain from a hostname ("mini.lan" → "mini").
func shortHost(h string) string {
	if i := strings.IndexByte(h, '.'); i > 0 {
		return h[:i]
	}
	return h
}

// localIP returns this machine's primary outbound address — what other LAN
// machines would use to reach it. Matters when the agent talks to a server on
// the same box: the server then observes 127.0.0.1, which is useless on the
// dashboard.
func localIP() string {
	// The UDP "dial" sends nothing; it just resolves the default route's
	// local address. TEST-NET-1 keeps it obviously non-routable.
	if conn, err := net.Dial("udp4", "192.0.2.1:9"); err == nil {
		a, ok := conn.LocalAddr().(*net.UDPAddr)
		_ = conn.Close()
		if ok && !a.IP.IsLoopback() {
			return a.IP.String()
		}
	}
	// No default route — first global-unicast IPv4 on an up interface.
	ifaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, addr := range addrs {
			if ipn, ok := addr.(*net.IPNet); ok && ipn.IP.To4() != nil && ipn.IP.IsGlobalUnicast() {
				return ipn.IP.String()
			}
		}
	}
	return ""
}

// extendPath appends the directories in extra that exist and are not already
// in path. A service starts with a short PATH; this is how it finds tools the
// installer located elsewhere.
func extendPath(path, extra string) (string, bool) {
	have := map[string]bool{}
	for _, d := range filepath.SplitList(path) {
		have[filepath.Clean(d)] = true
	}
	changed := false
	for _, d := range filepath.SplitList(extra) {
		if d == "" || !filepath.IsAbs(d) {
			continue
		}
		d = filepath.Clean(d)
		if have[d] {
			continue
		}
		if st, err := os.Stat(d); err != nil || !st.IsDir() {
			continue
		}
		have[d] = true
		if path != "" {
			path += string(os.PathListSeparator)
		}
		path += d
		changed = true
	}
	return path, changed
}

func splitCSV(raw string) []string {
	var out []string
	for _, v := range strings.Split(raw, ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// detectRunners reports what this machine can execute: shell always, claude
// when the CLI is present. HIVEMIND_RUNNERS overrides the auto-detection.
func detectRunners(cfg AgentConfig) []string {
	if len(cfg.Runners) > 0 {
		return cfg.Runners
	}
	runners := []string{runnerShell}
	if findClaude(cfg) != "" {
		runners = append(runners, runnerClaude)
	}
	return runners
}

// worker is the daemon state: identity, running tasks, and the claim signal.
type worker struct {
	cfg     AgentConfig
	client  *Client
	agentID string

	claimCh  chan struct{} // nudge to try claiming (buffered 1)
	updateCh chan struct{} // nudge to check for a new binary (buffered 1)

	// draining stops new claims once the process is committed to restarting —
	// for an update or an explicit restart. It must not pick up work it will
	// not finish.
	draining atomic.Bool

	// Last autoupdate failure, to log a stuck one once instead of every poll.
	lastUpdateErr string

	mu      sync.Mutex
	running map[string]*runningTask
	pending *restartReq // set while draining before a restart/reinstall
	wg      sync.WaitGroup

	regMu  sync.Mutex
	regGen atomic.Int64

	modules map[string]Module
	modMu   sync.Mutex
	modWake map[string]chan struct{}
	watched map[string]time.Time
	resend  map[string]bool
	actions recentIDs
}

type runningTask struct {
	cancel    context.CancelFunc
	cancelled atomic.Bool
}

func runAgent(args []string) {
	fs := flag.NewFlagSet("agent", flag.ExitOnError)
	hide := fs.Bool("hide-console", false,
		"log to agent.log and hide any console window (set by the Windows scheduled task)")
	_ = fs.Parse(args)
	if *hide {
		hideConsole()
	}

	cfg := loadAgentConfig()
	if cfg.URL == "" || cfg.Token == "" {
		log.Fatal("HIVEMIND_URL and HIVEMIND_TOKEN must be set")
	}
	if cfg.MaxParallel < 1 {
		cfg.MaxParallel = 1
	}
	if path, changed := extendPath(os.Getenv("PATH"), cfg.ExtraPath); changed {
		_ = os.Setenv("PATH", path)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	cleanupOldBinary()

	w := &worker{
		cfg:      cfg,
		client:   newClient(cfg.URL, cfg.Token),
		claimCh:  make(chan struct{}, 1),
		updateCh: make(chan struct{}, 1),
		running:  make(map[string]*runningTask),
	}
	w.initModules()

	if !w.register(ctx) {
		return // shutdown while registering
	}
	log.Printf("agent %q registered with %s (account=%s tags=%v runners=%v modules=%v max_parallel=%d)",
		cfg.Name, cfg.URL, cfg.Account, cfg.Tags, detectRunners(cfg), w.moduleNames(), cfg.MaxParallel)

	// Best-effort, and off the startup path: if the thing that starts this
	// agent is broken, the agent running now is the only one who can fix it.
	go repairLauncher()

	go w.heartbeatLoop(ctx)
	go w.updateLoop(ctx)
	go w.client.EventsLoop(ctx, w.handleEvent)
	w.startModules(ctx)

	// Claim loop: on nudge (SSE task.queued, task completion) or poll tick.
	ticker := time.NewTicker(claimPollInterval)
	defer ticker.Stop()
	w.tryClaim(ctx)
	for {
		select {
		case <-ctx.Done():
			log.Println("shutting down — stopping running tasks…")
			w.mu.Lock()
			for _, rt := range w.running {
				rt.cancel()
			}
			w.mu.Unlock()
			w.wg.Wait()
			return
		case <-w.claimCh:
			w.tryClaim(ctx)
		case <-ticker.C:
			w.tryClaim(ctx)
		}
	}
}

// register retries until the server accepts us or ctx ends.
func (w *worker) register(ctx context.Context) bool {
	hostname, _ := os.Hostname()
	meta := map[string]string{"version": version}
	if v := probeClaudeVersion(findClaude(w.cfg)); v != "" {
		meta["claude_version"] = v
	}
	stats := collectHostStats()
	req := Agent{
		Name:           w.cfg.Name,
		Hostname:       hostname,
		IP:             localIP(), // used by the server when it observes loopback
		AdvertiseIP:    w.cfg.AdvertiseIP,
		OS:             runtime.GOOS,
		Arch:           runtime.GOARCH,
		Account:        w.cfg.Account,
		AcceptAccounts: w.cfg.AcceptAccounts,
		Tags:           w.cfg.Tags,
		Runners:        detectRunners(w.cfg),
		Modules:        w.moduleNames(),
		Meta:           meta,
		Stats:          &stats,
		MaxParallel:    w.cfg.MaxParallel,
	}
	for {
		ag, err := w.client.Register(ctx, req)
		if err == nil {
			w.mu.Lock()
			w.agentID = ag.ID
			w.mu.Unlock()
			w.regGen.Add(1)
			return true
		}
		if ctx.Err() != nil {
			return false
		}
		log.Printf("register failed (%v), retrying in %s", err, registerBackoff)
		select {
		case <-ctx.Done():
			return false
		case <-time.After(registerBackoff):
		}
	}
}

func (w *worker) id() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.agentID
}

func (w *worker) reregister(ctx context.Context, gen int64) bool {
	w.regMu.Lock()
	defer w.regMu.Unlock()
	if w.regGen.Load() != gen {
		return true
	}
	return w.register(ctx)
}

func (w *worker) heartbeatLoop(ctx context.Context) {
	ticker := time.NewTicker(heartbeatInterval)
	defer ticker.Stop()
	beat := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			w.mu.Lock()
			ids := make([]string, 0, len(w.running))
			for id := range w.running {
				ids = append(ids, id)
			}
			w.mu.Unlock()

			// Refresh host stats every 4th beat (~1/min) — collection shells
			// out to df/vm_stat etc., too heavy for every 15s.
			var stats *HostStats
			if beat%4 == 0 {
				st := collectHostStats()
				stats = &st
			}
			beat++

			gen := w.regGen.Load()
			reply, err := w.client.Heartbeat(ctx, w.id(), ids, stats)
			if err != nil {
				if ae, ok := err.(*apiError); ok && ae.Status == 404 {
					// Server lost our registration (wiped DB) — re-register.
					log.Println("server does not know us — re-registering")
					if !w.reregister(ctx, gen) {
						return
					}
					continue
				}
				log.Printf("heartbeat failed: %v", err)
				continue
			}
			for _, id := range reply.Cancel {
				w.cancelTask(id)
			}
			if reply.Restart != nil {
				w.requestRestart(*reply.Restart)
			}
			for _, name := range reply.Resend {
				w.requestResend(name)
			}
			for _, name := range reply.Watch {
				w.markWatched(name)
			}
			for _, a := range reply.Actions {
				w.runModuleAction(a)
			}
		}
	}
}

// requestRestart schedules a re-exec of this daemon — how `hivemind restart`
// reaches a machine without the caller knowing whether it runs under systemd,
// launchd, or a scheduled task. Without force the agent drains first: killing
// a prompt mid-flight has side effects that cannot be taken back.
func (w *worker) requestRestart(req restartReq) {
	w.draining.Store(true) // stop claiming either way
	w.mu.Lock()
	w.pending = &req
	busy := len(w.running)
	w.mu.Unlock()

	if req.Force {
		log.Printf("%s requested (forced) — in-flight tasks will be lost", req.what())
		w.runPending()
		return
	}
	log.Printf("%s requested", req.what())
	if busy > 0 {
		log.Printf("%s pending — waiting for %d running task(s)", req.what(), busy)
		return
	}
	w.runPending()
}

// maybeRestart takes a pending restart once nothing is running. Called each
// time a task frees its slot.
func (w *worker) maybeRestart() {
	w.mu.Lock()
	req, busy := w.pending, len(w.running)
	w.mu.Unlock()
	if req == nil || busy > 0 {
		return
	}
	w.runPending()
}

// runPending does not return unless the restart could not be attempted. The
// pending request is taken under the lock, so a request and a freed slot
// racing to trigger it can only fire once.
func (w *worker) runPending() {
	w.mu.Lock()
	req := w.pending
	w.pending = nil
	w.mu.Unlock()
	if req == nil {
		return
	}

	if req.Reinstall {
		log.Println("reinstalling from the server's installer…")
		ctx, cancel := context.WithTimeout(context.Background(), reinstallTimeout)
		err := reinstall(ctx, w.client, w.cfg)
		cancel()
		if err != nil {
			// The installer refreshes in place and never stops the service, so
			// a failure leaves the machine on what it already had.
			log.Printf("reinstall failed: %v — keeping the current install", err)
			w.draining.Store(false)
			return
		}
	}

	exe, err := selfPath()
	if err != nil {
		log.Printf("restart failed: %v", err)
		w.draining.Store(false)
		return
	}
	log.Printf("restarting %s (running %s)", exe, version)
	restartProcess(exe)
}

// updateLoop keeps this machine on the binary the server bundles. It polls,
// and `hivemind update -a` broadcasts an event to skip the wait.
func (w *worker) updateLoop(ctx context.Context) {
	if !w.cfg.AutoUpdate {
		log.Println("autoupdate disabled (HIVEMIND_AUTOUPDATE=0)")
		return
	}
	// Hash what we are running now, before any update can replace the file.
	self, err := selfHash()
	if err != nil {
		log.Printf("autoupdate off: cannot read own binary: %v", err)
		return
	}
	ticker := time.NewTicker(updateCheckInterval)
	defer ticker.Stop()
	for {
		w.checkUpdate(ctx, self)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-w.updateCh:
		}
	}
}

// checkUpdate swaps in the server's binary and restarts if it differs from
// ours. Running tasks are never interrupted — a prompt has side effects, and
// there is no safe point to resume one from.
func (w *worker) checkUpdate(ctx context.Context, self string) {
	info, err := w.client.UpdateInfo(ctx, runtime.GOOS, runtime.GOARCH)
	if err != nil {
		w.noteUpdateErr("check", err)
		return
	}
	if info.SHA256 == self {
		w.lastUpdateErr = ""
		return
	}

	// Stop claiming before counting. A claim already in flight can still land
	// in the gap; the server requeues a task that is claimed but never
	// started, so that costs a delay, not the task.
	w.draining.Store(true)
	w.mu.Lock()
	busy := len(w.running)
	w.mu.Unlock()
	if busy > 0 {
		w.draining.Store(false)
		log.Printf("a new binary is available — waiting for %d running task(s)", busy)
		return
	}

	log.Printf("updating from %s…", version)
	res, err := selfUpdate(ctx, w.client, info, false) // a daemon has nobody to answer sudo
	if err != nil {
		w.draining.Store(false)
		w.noteUpdateErr("apply", err)
		return
	}
	log.Printf("updated to %s — restarting", res.Version)
	restartProcess(res.Path) // does not return
}

// noteUpdateErr logs a failure once. A binary the agent cannot replace (a
// root-owned /usr/local/bin, say) fails every poll, and that must not bury the
// log — but it must stay visible enough to notice.
func (w *worker) noteUpdateErr(stage string, err error) {
	msg := stage + ": " + err.Error()
	if msg == w.lastUpdateErr {
		return
	}
	w.lastUpdateErr = msg
	log.Printf("autoupdate %s", msg)
}

func (w *worker) handleEvent(ev Event) {
	switch ev.Type {
	case evTaskQueued:
		w.nudge()
	case evTaskCancel:
		w.cancelTask(ev.TaskID)
	case evAgentUpdate:
		select {
		case w.updateCh <- struct{}{}:
		default:
		}
	case evAgentRestart:
		if ev.AgentID == w.id() && ev.Restart != nil {
			w.requestRestart(*ev.Restart)
		}
	case evModuleWatch:
		w.markWatched(ev.Module)
	case evModuleAction:
		if ev.AgentID == w.id() && ev.Action != nil {
			a := *ev.Action
			if a.Module == "" {
				a.Module = ev.Module
			}
			w.runModuleAction(a)
		}
	}
}

func (w *worker) nudge() {
	select {
	case w.claimCh <- struct{}{}:
	default:
	}
}

func (w *worker) cancelTask(id string) {
	w.mu.Lock()
	rt := w.running[id]
	w.mu.Unlock()
	if rt != nil {
		log.Printf("task %s: cancel requested", id)
		rt.cancelled.Store(true)
		rt.cancel()
	}
}

// tryClaim fills free slots with queued tasks.
func (w *worker) tryClaim(ctx context.Context) {
	for {
		if ctx.Err() != nil || w.draining.Load() {
			return
		}
		w.mu.Lock()
		free := w.cfg.MaxParallel - len(w.running)
		w.mu.Unlock()
		if free <= 0 {
			return
		}
		gen := w.regGen.Load()
		t, err := w.client.Claim(ctx, w.id())
		if err != nil {
			if ae, ok := err.(*apiError); ok && ae.Status == 404 {
				if !w.reregister(ctx, gen) {
					return
				}
				continue
			}
			log.Printf("claim failed: %v", err)
			return
		}
		if t == nil {
			return // queue empty
		}
		w.launch(ctx, *t)
	}
}

func (w *worker) launch(ctx context.Context, t Task) {
	taskCtx, cancel := context.WithCancel(ctx)
	rt := &runningTask{cancel: cancel}
	w.mu.Lock()
	w.running[t.ID] = rt
	w.mu.Unlock()

	w.wg.Add(1)
	go func() {
		defer w.wg.Done()
		defer func() {
			cancel()
			w.mu.Lock()
			delete(w.running, t.ID)
			w.mu.Unlock()
			w.nudge()        // a slot freed — drain the queue
			w.maybeRestart() // …or, if one is pending, take it
		}()

		log.Printf("task %s: starting (workdir=%q model=%q mode=%s timeout=%ds)",
			t.ID, t.Workdir, t.Model, t.PermissionMode, t.TimeoutSec)
		if err := w.client.StartTask(taskCtx, t.ID, w.id()); err != nil {
			log.Printf("task %s: start report failed: %v", t.ID, err)
			w.complete(t.ID, runOutcome{Status: statusFailed, ErrMsg: "could not report start: " + err.Error()})
			return
		}

		post := func(seq int64, chunk string) error {
			// Output posts survive task-context cancellation so the tail of a
			// cancelled/timed-out run still lands on the server.
			pctx, pcancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer pcancel()
			return w.client.AppendOutput(pctx, t.ID, seq, chunk)
		}
		out := executeTask(taskCtx, &rt.cancelled, w.cfg, t, post)
		log.Printf("task %s: %s", t.ID, out.Status)
		w.complete(t.ID, out)
	}()
}

// complete reports a task outcome with retries; uses a background context so a
// shutdown doesn't lose the report.
func (w *worker) complete(taskID string, out runOutcome) {
	for attempt := 0; attempt < 3; attempt++ {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		err := w.client.CompleteTask(ctx, taskID, w.id(), out.Status, out.ExitCode, out.ResultText, out.ErrMsg)
		cancel()
		if err == nil {
			return
		}
		if ae, ok := err.(*apiError); ok && ae.Status == 409 {
			return // server already resolved it (e.g. swept as lost)
		}
		log.Printf("task %s: complete report failed (attempt %d): %v", taskID, attempt+1, err)
		time.Sleep(2 * time.Second)
	}
}
