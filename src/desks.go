package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	deskGitTTL      = 8 * time.Second
	deskHerdrTTL    = 2500 * time.Millisecond
	deskGraveTTL    = 60 * time.Second
	deskGraveWindow = 30 * 24 * time.Hour
	deskGraveCap    = 100
	deskGraveBudget = 2 * time.Second
	deskStatsIdle   = 10 * time.Minute
	deskFilesCap    = 150
	deskTouchedCap  = 200
	deskToolsCap    = 8
	deskPoll        = 500 * time.Millisecond
)

var (
	deskUUID    = regexp.MustCompile(`^[0-9a-f-]{36}$`)
	deskRegFile = regexp.MustCompile(`^\d+\.json$`)
	deskPrompts = map[string]string{"recap": "/recap", "compact": "/compact", "clear": "/clear", "restart": "/exit"}
	deskOneMRe  = regexp.MustCompile(`(?i)\[1m\]`)
)

func init() {
	registerModule("desks", func(cfg AgentConfig) Module { return newDesksModule(cfg) })
}

type deskReg struct {
	PID             int     `json:"pid"`
	SessionID       string  `json:"sessionId"`
	Cwd             string  `json:"cwd"`
	Name            string  `json:"name"`
	Status          string  `json:"status"`
	Kind            string  `json:"kind"`
	Entrypoint      string  `json:"entrypoint"`
	Version         string  `json:"version"`
	StartedAt       float64 `json:"startedAt"`
	StatusUpdatedAt float64 `json:"statusUpdatedAt"`
	UpdatedAt       float64 `json:"updatedAt"`
	ProcStart       string  `json:"procStart"`
	configDir       string
}

func (r *deskReg) label() string {
	if r.Name != "" {
		return r.Name
	}
	return r.SessionID[:min(8, len(r.SessionID))]
}

type deskCtx struct {
	Tokens int64 `json:"tokens"`
	Limit  int64 `json:"limit"`
}

type deskAgents struct {
	Total   int      `json:"total"`
	Running []string `json:"running"`
}

type deskToolCount struct {
	Name string `json:"name"`
	N    int    `json:"n"`
}

type deskSession struct {
	ID             string          `json:"id"`
	PID            int             `json:"pid"`
	Name           string          `json:"name"`
	Cwd            string          `json:"cwd"`
	ConfigDir      string          `json:"configDir"`
	RepoKey        string          `json:"repoKey"`
	RepoName       string          `json:"repoName"`
	Status         string          `json:"status"`
	RawStatus      string          `json:"rawStatus"`
	Kind           string          `json:"kind"`
	Entrypoint     string          `json:"entrypoint"`
	Version        string          `json:"version"`
	StartedAt      int64           `json:"startedAt"`
	StatusSince    int64           `json:"statusSince"`
	LastActivity   int64           `json:"lastActivity"`
	Model          string          `json:"model"`
	Requested      string          `json:"requested"`
	Effort         string          `json:"effort"`
	PermissionMode string          `json:"permissionMode"`
	Branch         string          `json:"branch"`
	Task           string          `json:"task"`
	LastPrompt     string          `json:"lastPrompt"`
	Prompts        int             `json:"prompts"`
	Ctx            deskCtx         `json:"ctx"`
	Usage          []deskUsage     `json:"usage"`
	Activity       string          `json:"activity"`
	Agents         deskAgents      `json:"agents"`
	Tools          []deskToolCount `json:"tools"`
	Touched        []string        `json:"touched"`
	TouchedCount   int             `json:"touchedCount"`
	TouchedDirty   int             `json:"touchedDirty"`
	Recap          *deskRecap      `json:"recap"`
	Transcript     string          `json:"transcript"`
	Control        bool            `json:"control"`
	cwdAbs         string
}

type deskRepo struct {
	Key        string          `json:"key"`
	Name       string          `json:"name"`
	Path       string          `json:"path"`
	IsRepo     bool            `json:"isRepo"`
	Sessions   []string        `json:"sessions"`
	Branch     string          `json:"branch"`
	Upstream   string          `json:"upstream"`
	Ahead      int             `json:"ahead"`
	Behind     int             `json:"behind"`
	Dirty      int             `json:"dirty"`
	Staged     int             `json:"staged"`
	Untracked  int             `json:"untracked"`
	Add        int             `json:"add"`
	Del        int             `json:"del"`
	Files      []deskFile      `json:"files"`
	Unpushed   []deskCommit    `json:"unpushed"`
	LastCommit *deskLastCommit `json:"lastCommit"`
}

type deskGrave struct {
	ID         string      `json:"id"`
	Name       string      `json:"name"`
	Cwd        string      `json:"cwd"`
	RepoName   string      `json:"repoName"`
	Gone       bool        `json:"gone"`
	EndedAt    int64       `json:"endedAt"`
	Model      string      `json:"model"`
	LastPrompt string      `json:"lastPrompt"`
	Recap      string      `json:"recap"`
	Prompts    int         `json:"prompts"`
	Usage      []deskUsage `json:"usage"`
}

type deskSnapshot struct {
	Herdr    bool          `json:"herdr"`
	Sessions []deskSession `json:"sessions"`
	Repos    []deskRepo    `json:"repos"`
	Grave    []deskGrave   `json:"grave"`
}

type deskGitEntry struct {
	at time.Time
	g  *deskGit
}

type desksModule struct {
	herdrBin string
	home     string
	dirs     []string

	mu          sync.Mutex
	stats       map[string]*deskStats
	transcripts map[string]string
	git         map[string]deskGitEntry
	panesAt     time.Time
	panes       []deskPane
	panesOK     bool
	graveAt     time.Time
	grave       []deskGrave
}

func newDesksModule(cfg AgentConfig) *desksModule {
	home, _ := os.UserHomeDir()
	m := &desksModule{
		herdrBin:    cfg.HerdrBin,
		home:        home,
		stats:       map[string]*deskStats{},
		transcripts: map[string]string{},
		git:         map[string]deskGitEntry{},
	}
	if m.herdrBin == "" {
		m.herdrBin = "herdr"
	}
	primary := os.Getenv("CLAUDE_CONFIG_DIR")
	if primary == "" && home != "" {
		primary = filepath.Join(home, ".claude")
	}
	seen := map[string]bool{}
	for _, d := range []string{primary, cfg.ConfigDir} {
		if d == "" {
			continue
		}
		d = filepath.Clean(d)
		key := d
		if real, err := filepath.EvalSymlinks(d); err == nil {
			key = real
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		m.dirs = append(m.dirs, d)
	}
	return m
}

func (m *desksModule) Name() string { return "desks" }

func (m *desksModule) tilde(p string) string {
	if m.home != "" && strings.HasPrefix(p, m.home) {
		return "~" + p[len(m.home):]
	}
	return p
}

func deskSafeID(id string) bool {
	return id != "" && !strings.ContainsAny(id, `/\`) && !strings.Contains(id, "..")
}

func deskExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func (m *desksModule) readRegistry() []deskReg {
	out := []deskReg{}
	for _, dir := range m.dirs {
		entries, err := os.ReadDir(filepath.Join(dir, "sessions"))
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !deskRegFile.MatchString(e.Name()) {
				continue
			}
			data, err := os.ReadFile(filepath.Join(dir, "sessions", e.Name()))
			if err != nil {
				continue
			}
			var r deskReg
			if !deskDecode(data, &r) || r.PID <= 1 || !deskSafeID(r.SessionID) || !deskAlive(r.PID) {
				continue
			}
			r.configDir = dir
			out = append(out, r)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].StartedAt != out[j].StartedAt {
			return out[i].StartedAt < out[j].StartedAt
		}
		if out[i].SessionID != out[j].SessionID {
			return out[i].SessionID < out[j].SessionID
		}
		return out[i].PID < out[j].PID
	})
	return out
}

func (m *desksModule) findRunning(id string) *deskReg {
	for _, r := range m.readRegistry() {
		if r.SessionID == id {
			return &r
		}
	}
	return nil
}

func (m *desksModule) findTranscript(sid, prefer string) string {
	if known := m.transcripts[sid]; known != "" && deskExists(known) {
		return known
	}
	dirs := m.dirs
	if prefer != "" {
		dirs = append([]string{prefer}, m.dirs...)
	}
	for _, dir := range dirs {
		root := filepath.Join(dir, "projects")
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, e := range entries {
			f := filepath.Join(root, e.Name(), sid+".jsonl")
			if deskExists(f) {
				m.transcripts[sid] = f
				return f
			}
		}
	}
	return ""
}

func (m *desksModule) titleOf(reg *deskReg) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	file := m.findTranscript(reg.SessionID, reg.configDir)
	if file == "" {
		return ""
	}
	return m.statsFor(file, false).title
}

func (m *desksModule) statsFor(file string, sub bool) *deskStats {
	st := m.stats[file]
	if st == nil {
		st = newDeskStats()
		m.stats[file] = st
	}
	st.read(file, sub)
	st.used = time.Now()
	return st
}

func deskSubDir(file, sid string) string {
	return filepath.Join(filepath.Dir(file), sid, "subagents")
}

func (m *desksModule) build(sid, file string) (*deskStats, []deskUsage, int) {
	if file == "" {
		return newDeskStats(), []deskUsage{}, 0
	}
	st := m.statsFor(file, false)
	totals := map[string]*deskUsage{}
	merge := func(s *deskStats) {
		for model, u := range s.totals {
			t := totals[model]
			if t == nil {
				t = &deskUsage{Model: model}
				totals[model] = t
			}
			t.add(*u, 1)
		}
	}
	merge(st)
	subFiles := 0
	subDir := deskSubDir(file, sid)
	if entries, err := os.ReadDir(subDir); err == nil {
		for _, e := range entries {
			if !strings.HasSuffix(e.Name(), ".jsonl") {
				continue
			}
			subFiles++
			merge(m.statsFor(filepath.Join(subDir, e.Name()), true))
		}
	}
	usage := make([]deskUsage, 0, len(totals))
	for _, u := range totals {
		usage = append(usage, *u)
	}
	sort.Slice(usage, func(i, j int) bool { return usage[i].Model < usage[j].Model })
	return st, usage, subFiles
}

func deskStatus(raw string, blocked bool) string {
	switch {
	case blocked:
		return "waiting"
	case raw == "busy":
		return "working"
	case raw == "waiting":
		return "waiting"
	}
	return "idle"
}

func (m *desksModule) finish(reg *deskReg, file string, st *deskStats, usage []deskUsage, subFiles int, g *deskGit, pane *deskPane) deskSession {
	limit := int64(200000)
	if deskOneMRe.MatchString(st.requested) || st.ctxMax > 200000 {
		limit = 1000000
	}
	root := ""
	dirty := map[string]bool{}
	if g != nil {
		root = g.root
		for _, f := range g.files {
			dirty[f.Path] = true
		}
	}
	touchedRel := []string{}
	if root != "" {
		prefix := filepath.ToSlash(root) + "/"
		for _, p := range st.touched {
			if rel, ok := strings.CutPrefix(filepath.ToSlash(p), prefix); ok {
				touchedRel = append(touchedRel, rel)
			}
		}
	}
	touchedDirty := 0
	for _, p := range touchedRel {
		if dirty[p] {
			touchedDirty++
		}
	}
	status := deskStatus(reg.Status, pane != nil && pane.status == "blocked")
	running := []string{}
	for _, p := range st.pending {
		if deskAgentTools[p.name] {
			desc := p.desc
			if desc == "" {
				desc = "subagent"
			}
			running = append(running, desc)
		}
	}
	if file != "" {
		for _, b := range st.bg {
			if !deskSafeID(b.id) {
				continue
			}
			info, err := os.Stat(filepath.Join(deskSubDir(file, reg.SessionID), "agent-"+b.id+".jsonl"))
			if err == nil && time.Since(info.ModTime()) < time.Hour {
				running = append(running, b.desc)
			}
		}
	}
	last := st.lastTool
	if n := len(st.pending); n > 0 {
		last = &st.pending[n-1]
	}
	activity := ""
	switch status {
	case "working":
		activity = "Thinking"
		if last != nil {
			activity = last.name
			if last.desc != "" {
				activity += ": " + last.desc
			}
		}
	case "waiting":
		activity = "Waiting for you"
		if reg.Status != "" && reg.Status != "waiting" {
			activity += " (" + reg.Status + ")"
		}
	}
	tools := make([]deskToolCount, 0, len(st.tools))
	for name, n := range st.tools {
		tools = append(tools, deskToolCount{Name: name, N: n})
	}
	sort.Slice(tools, func(i, j int) bool {
		if tools[i].N != tools[j].N {
			return tools[i].N > tools[j].N
		}
		return tools[i].Name < tools[j].Name
	})
	if len(tools) > deskToolsCap {
		tools = tools[:deskToolsCap]
	}
	repoKey := root
	if repoKey == "" {
		repoKey = reg.Cwd
	}
	branch := st.branch
	if g != nil && g.branch != "" {
		branch = g.branch
	}
	task := deskShort(st.lastPrompt, 90)
	if st.title != "" && st.title != reg.Name {
		task = st.title
	}
	statusSince := reg.StatusUpdatedAt
	if statusSince == 0 {
		statusSince = reg.UpdatedAt
	}
	var recap *deskRecap
	if st.recap != nil {
		c := *st.recap
		recap = &c
	}
	s := deskSession{
		ID: reg.SessionID, PID: reg.PID, Name: reg.label(), Cwd: m.tilde(reg.Cwd), ConfigDir: m.tilde(reg.configDir),
		RepoKey: repoKey, RepoName: filepath.Base(repoKey), Status: status, RawStatus: reg.Status,
		Kind: reg.Kind, Entrypoint: reg.Entrypoint, Version: reg.Version,
		StartedAt: int64(reg.StartedAt), StatusSince: int64(statusSince), LastActivity: st.lastTs,
		Model: st.model, Requested: st.requested, Effort: st.effort, PermissionMode: st.permMode, Branch: branch,
		Task: task, LastPrompt: st.lastPrompt, Prompts: st.prompts,
		Ctx: deskCtx{Tokens: st.ctx, Limit: limit}, Usage: usage, Activity: activity,
		Agents: deskAgents{Total: max(st.agentsTotal, subFiles), Running: running},
		Tools:  tools, Touched: touchedRel[:min(len(touchedRel), deskTouchedCap)],
		TouchedCount: len(st.touched), TouchedDirty: touchedDirty,
		Recap: recap, Transcript: file, Control: pane != nil, cwdAbs: reg.Cwd,
	}
	return s
}

func (m *desksModule) gitFor(ctx context.Context, cwds []string) map[string]*deskGit {
	now := time.Now()
	out := map[string]*deskGit{}
	var wg sync.WaitGroup
	var mu sync.Mutex
	loaded := map[string]*deskGit{}
	for _, cwd := range cwds {
		if c, ok := m.git[cwd]; ok && now.Sub(c.at) < deskGitTTL {
			out[cwd] = c.g
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			g := deskLoadGit(ctx, cwd)
			mu.Lock()
			loaded[cwd] = g
			mu.Unlock()
		}()
	}
	wg.Wait()
	if ctx.Err() != nil {
		return nil
	}
	for cwd, g := range loaded {
		out[cwd] = g
		m.git[cwd] = deskGitEntry{at: now, g: g}
	}
	for cwd, c := range m.git {
		if _, current := out[cwd]; !current && now.Sub(c.at) >= deskGitTTL {
			delete(m.git, cwd)
		}
	}
	return out
}

func (m *desksModule) cachedPanes(ctx context.Context) ([]deskPane, bool) {
	if !m.panesAt.IsZero() && time.Since(m.panesAt) < deskHerdrTTL {
		return m.panes, m.panesOK
	}
	m.panes, m.panesOK = deskListPanes(ctx, m.herdrBin)
	m.panesAt = time.Now()
	return m.panes, m.panesOK
}

func (m *desksModule) freshPanes(ctx context.Context) []deskPane {
	panes, ok := deskListPanes(ctx, m.herdrBin)
	m.mu.Lock()
	m.panes, m.panesOK, m.panesAt = panes, ok, time.Now()
	m.mu.Unlock()
	return panes
}

type deskCandidate struct {
	id    string
	file  string
	mtime int64
}

func (m *desksModule) graveCandidates(since int64) []deskCandidate {
	seen := map[string]bool{}
	var out []deskCandidate
	for _, dir := range m.dirs {
		root := filepath.Join(dir, "projects")
		projects, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, p := range projects {
			if !p.IsDir() {
				continue
			}
			files, err := os.ReadDir(filepath.Join(root, p.Name()))
			if err != nil {
				continue
			}
			for _, f := range files {
				id, ok := strings.CutSuffix(f.Name(), ".jsonl")
				if !ok || seen[id] {
					continue
				}
				info, err := f.Info()
				if err != nil || info.IsDir() || info.ModTime().UnixMilli() < since {
					continue
				}
				seen[id] = true
				out = append(out, deskCandidate{id: id, file: filepath.Join(root, p.Name(), f.Name()), mtime: info.ModTime().UnixMilli()})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].mtime != out[j].mtime {
			return out[i].mtime > out[j].mtime
		}
		return out[i].file < out[j].file
	})
	return out
}

func deskSortGrave(list []deskGrave) {
	sort.Slice(list, func(i, j int) bool {
		if list[i].EndedAt != list[j].EndedAt {
			return list[i].EndedAt > list[j].EndedAt
		}
		return list[i].ID < list[j].ID
	})
}

func (m *desksModule) graveyard(ctx context.Context, live map[string]bool) []deskGrave {
	start := time.Now()
	if !m.graveAt.IsZero() && start.Sub(m.graveAt) < deskGraveTTL {
		return m.grave
	}
	list := []deskGrave{}
	complete := true
	for _, c := range m.graveCandidates(start.Add(-deskGraveWindow).UnixMilli()) {
		if live[c.id] {
			continue
		}
		if len(list) >= deskGraveCap {
			deskSortGrave(list)
			if c.mtime < list[deskGraveCap-1].EndedAt {
				break
			}
		}
		if ctx.Err() != nil || time.Since(start) > deskGraveBudget {
			complete = false
			break
		}
		m.transcripts[c.id] = c.file
		st, usage, _ := m.build(c.id, c.file)
		if st.prompts == 0 || st.cwd == "" {
			continue
		}
		name := st.title
		if name == "" {
			name = deskShort(st.lastPrompt, 40)
		}
		if name == "" {
			name = c.id[:min(8, len(c.id))]
		}
		ended := st.lastTs
		if ended == 0 {
			ended = c.mtime
		}
		recap := ""
		if st.recap != nil {
			recap = st.recap.Text
		}
		list = append(list, deskGrave{
			ID: c.id, Name: name, Cwd: m.tilde(st.cwd), RepoName: filepath.Base(st.cwd), Gone: !deskExists(st.cwd),
			EndedAt: ended, Model: st.model, LastPrompt: deskShort(st.lastPrompt, 200), Recap: deskShort(recap, 200),
			Prompts: st.prompts, Usage: usage,
		})
	}
	deskSortGrave(list)
	if len(list) > deskGraveCap {
		list = list[:deskGraveCap]
	}
	if complete {
		m.grave, m.graveAt = list, time.Now()
		m.prune()
	}
	return list
}

func (m *desksModule) prune() {
	now := time.Now()
	for file, st := range m.stats {
		if now.Sub(st.used) > deskStatsIdle {
			delete(m.stats, file)
		}
	}
	for id, file := range m.transcripts {
		if _, ok := m.stats[file]; !ok {
			delete(m.transcripts, id)
		}
	}
}

func (m *desksModule) Snapshot(ctx context.Context) (json.RawMessage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	regs := m.readRegistry()
	type built struct {
		file     string
		st       *deskStats
		usage    []deskUsage
		subFiles int
	}
	builds := make([]built, len(regs))
	live := map[string]bool{}
	var cwds []string
	seenCwd := map[string]bool{}
	for i := range regs {
		r := &regs[i]
		live[r.SessionID] = true
		file := m.findTranscript(r.SessionID, r.configDir)
		st, usage, subFiles := m.build(r.SessionID, file)
		builds[i] = built{file, st, usage, subFiles}
		if !seenCwd[r.Cwd] {
			seenCwd[r.Cwd] = true
			cwds = append(cwds, r.Cwd)
		}
	}
	panes, herdrOK := m.cachedPanes(ctx)
	gits := m.gitFor(ctx, cwds)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	snap := deskSnapshot{Herdr: herdrOK, Sessions: make([]deskSession, 0, len(regs)), Repos: []deskRepo{}, Grave: []deskGrave{}}
	repoAt := map[string]int{}
	for i := range regs {
		r := &regs[i]
		b := builds[i]
		g := gits[r.Cwd]
		s := m.finish(r, b.file, b.st, b.usage, b.subFiles, g, deskPaneAmong(r, b.st.title, panes, regs))
		snap.Sessions = append(snap.Sessions, s)
		at, ok := repoAt[s.RepoKey]
		if !ok {
			repo := deskRepo{Key: s.RepoKey, Name: s.RepoName, Path: m.tilde(s.RepoKey), Sessions: []string{}, Files: []deskFile{}, Unpushed: []deskCommit{}}
			if g != nil {
				repo.IsRepo = true
				repo.Branch, repo.Upstream, repo.Ahead, repo.Behind = g.branch, g.upstream, g.ahead, g.behind
				repo.Dirty, repo.Staged, repo.Untracked, repo.Add, repo.Del = len(g.files), g.staged, g.untracked, g.add, g.del
				repo.Files = g.files[:min(len(g.files), deskFilesCap)]
				repo.Unpushed = g.unpushed
				repo.LastCommit = g.lastCommit
			}
			at = len(snap.Repos)
			repoAt[s.RepoKey] = at
			snap.Repos = append(snap.Repos, repo)
		}
		snap.Repos[at].Sessions = append(snap.Repos[at].Sessions, s.ID)
	}
	sort.Slice(snap.Repos, func(i, j int) bool { return snap.Repos[i].Key < snap.Repos[j].Key })
	for _, gr := range m.graveyard(ctx, live) {
		if !live[gr.ID] {
			snap.Grave = append(snap.Grave, gr)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return json.Marshal(snap)
}

func deskFail(format string, args ...any) ModuleResult {
	return ModuleResult{Message: fmt.Sprintf(format, args...)}
}

func deskSleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func deskWaitGone(ctx context.Context, pid, tries int) bool {
	for i := 0; i < tries && deskAlive(pid); i++ {
		if !deskSleep(ctx, deskPoll) {
			break
		}
	}
	return !deskAlive(pid)
}

func (m *desksModule) Action(ctx context.Context, req json.RawMessage) ModuleResult {
	var r struct {
		Session string `json:"session"`
		Action  string `json:"action"`
	}
	if err := json.Unmarshal(req, &r); err != nil {
		return deskFail("Bad request")
	}
	if !deskUUID.MatchString(r.Session) {
		return deskFail("Bad session id")
	}
	if r.Action == "resurrect" {
		return m.resurrect(ctx, r.Session)
	}
	text, prompt := deskPrompts[r.Action]
	if !prompt && r.Action != "close" {
		return deskFail("Unknown action")
	}
	reg := m.findRunning(r.Session)
	if reg == nil {
		return deskFail("Session is no longer running")
	}
	if r.Action == "close" {
		return m.closeSession(ctx, reg)
	}
	if deskStatus(reg.Status, false) != "idle" {
		return deskFail("Session is busy; wait until it is idle")
	}
	pane := deskPaneAmong(reg, m.titleOf(reg), m.freshPanes(ctx), m.readRegistry())
	if pane == nil {
		return deskFail("No herdr pane found for this session")
	}
	if pane.status != "idle" && pane.status != "done" {
		return deskFail("Pane is %s", pane.status)
	}
	if r.Action == "restart" {
		return m.restart(ctx, reg, pane)
	}
	if _, err := deskHerdr(ctx, m.herdrBin, "agent", "prompt", pane.paneID, text); err != nil {
		return deskFail("%s", err)
	}
	if r.Action == "recap" {
		return ModuleResult{OK: true, Message: "Recap requested; it appears at the top of this panel when the session answers"}
	}
	return ModuleResult{OK: true, Message: fmt.Sprintf("Sent %s to %s", text, reg.label())}
}

func (m *desksModule) closeSession(ctx context.Context, reg *deskReg) ModuleResult {
	if problem := deskConfirmTarget(ctx, reg); problem != "" {
		return deskFail("%s", problem)
	}
	if err := deskTerminate(reg.PID); err != nil {
		return deskFail("%s", deskShort(err.Error(), 160))
	}
	if !deskWaitGone(ctx, reg.PID, 20) {
		return deskFail("Asked %s to stop but it is still running after 10 s", reg.label())
	}
	return ModuleResult{OK: true, Message: "Closed " + reg.label()}
}

func (m *desksModule) typedConfigDir(dir string) string {
	if !deskCanRestart || dir == "" || len(m.dirs) == 0 || dir == m.dirs[0] {
		return ""
	}
	return dir
}

func (m *desksModule) restart(ctx context.Context, reg *deskReg, pane *deskPane) ModuleResult {
	if !deskCanRestart {
		return deskFail("Restart is not supported on Windows")
	}
	_, argv, exact := deskProcInfo(ctx, reg.PID)
	command, kept, problem := deskRelaunchCommand(reg, m.typedConfigDir(reg.configDir), argv, exact)
	if problem != "" {
		return deskFail("%s", problem)
	}
	if _, err := deskHerdr(ctx, m.herdrBin, "agent", "prompt", pane.paneID, "/exit"); err != nil {
		return deskFail("%s", err)
	}
	if !deskWaitGone(ctx, reg.PID, 40) {
		return deskFail("Sent /exit but the session did not close within 20 s; nothing was relaunched")
	}
	deskSleep(ctx, 700*time.Millisecond)
	if _, err := deskHerdr(ctx, m.herdrBin, "pane", "run", pane.paneID, command); err != nil {
		return deskFail("%s", err)
	}
	if !kept {
		return ModuleResult{OK: true, Message: fmt.Sprintf("Restarted %s without its original command-line options (they could not be read back safely); it reappears here when it is back up", reg.label())}
	}
	return ModuleResult{OK: true, Message: fmt.Sprintf("Restarted %s; it reappears here when it is back up", reg.label())}
}

func (m *desksModule) resurrect(ctx context.Context, id string) ModuleResult {
	if m.findRunning(id) != nil {
		return deskFail("Session is already running")
	}
	m.mu.Lock()
	file := m.findTranscript(id, "")
	cwd, title := "", ""
	if file != "" {
		st := m.statsFor(file, false)
		cwd, title = st.cwd, st.title
	}
	m.mu.Unlock()
	if file == "" {
		return deskFail("Transcript not found")
	}
	if cwd == "" || !deskExists(cwd) {
		return deskFail("Directory %s no longer exists", deskStripControl(m.tilde(cwd)))
	}
	if !deskTypedPath(cwd) {
		return deskFail("Working directory cannot be passed to a terminal safely; nothing was resumed")
	}
	command, problem := deskClaudeCommand(id, m.typedConfigDir(m.configDirOf(file)), nil)
	if problem != "" {
		return deskFail("%s", problem)
	}
	if title == "" {
		title = filepath.Base(cwd)
	}
	args := []string{"tab", "create", "--no-focus", "--cwd", cwd, "--label", deskLabel(title)}
	for _, p := range m.freshPanes(ctx) {
		if p.cwd == cwd {
			args = append(args, "--workspace", p.workspaceID)
			break
		}
	}
	out, err := deskHerdr(ctx, m.herdrBin, args...)
	if err != nil {
		return deskFail("%s", err)
	}
	var made struct {
		Result struct {
			RootPane struct {
				PaneID json.RawMessage `json:"pane_id"`
			} `json:"root_pane"`
			Tab struct {
				Label string `json:"label"`
			} `json:"tab"`
		} `json:"result"`
	}
	paneID := ""
	if deskDecode([]byte(out), &made) {
		paneID = deskLoose(made.Result.RootPane.PaneID)
	}
	if paneID == "" {
		return deskFail("herdr did not return the new pane")
	}
	deskSleep(ctx, 600*time.Millisecond)
	if _, err := deskHerdr(ctx, m.herdrBin, "pane", "run", paneID, command); err != nil {
		return deskFail("%s", err)
	}
	m.mu.Lock()
	m.graveAt = time.Time{}
	m.mu.Unlock()
	return ModuleResult{OK: true, Message: fmt.Sprintf("Resumed in a new herdr tab (%s); it appears on the floor shortly", deskStripControl(made.Result.Tab.Label))}
}

func (m *desksModule) configDirOf(file string) string {
	for _, dir := range m.dirs {
		if strings.HasPrefix(file, filepath.Join(dir, "projects")+string(filepath.Separator)) {
			return dir
		}
	}
	return ""
}
