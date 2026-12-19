package main

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// errConflict marks a store mutation rejected because the row is not in the
// required state (e.g. completing a task that is not claimed/running).
// Handlers map it to 409.
var errConflict = errors.New("conflict")

// Task lifecycle statuses. "scheduled" comes before the queue: the task exists
// and is visible, but is not claimable until its moment arrives — a clock time,
// or its machine waking up.
const (
	statusScheduled = "scheduled"
	statusQueued    = "queued"
	statusClaimed   = "claimed"
	statusRunning   = "running"
	statusSucceeded = "succeeded"
	statusFailed    = "failed"
	statusTimeout   = "timeout"
	statusCancelled = "cancelled"
)

func terminalStatus(s string) bool {
	switch s {
	case statusSucceeded, statusFailed, statusTimeout, statusCancelled:
		return true
	}
	return false
}

// Task runners. The hive itself is executor-agnostic: "claude" spawns headless
// Claude Code, "shell" runs the prompt as a plain shell command — so machines
// without claude installed are still useful hive members.
const (
	runnerClaude = "claude"
	runnerShell  = "shell"
)

// Agent is a worker daemon registered from one machine (one per account).
type Agent struct {
	ID             string            `json:"id"`
	Name           string            `json:"name"`
	Hostname       string            `json:"hostname"`
	IP             string            `json:"ip"`
	AdvertiseIP    string            `json:"advertise_ip,omitempty"` // set = use this, not the observed address
	OS             string            `json:"os"`
	Arch           string            `json:"arch"`
	Account        string            `json:"account"`
	AcceptAccounts []string          `json:"accept_accounts,omitempty"` // empty = runs any task
	Tags           []string          `json:"tags"`
	Runners        []string          `json:"runners"`
	Modules        []string          `json:"modules"`
	Meta           map[string]string `json:"meta,omitempty"`
	Stats          *HostStats        `json:"stats,omitempty"`
	MaxParallel    int               `json:"max_parallel"`
	RegisteredAt   int64             `json:"registered_at"`
	LastSeen       int64             `json:"last_seen"`
	Online         bool              `json:"online"` // computed at read time, not stored
}

// Task is one unit of work: a prompt executed by an agent via headless claude.
type Task struct {
	ID              string   `json:"id"`
	Prompt          string   `json:"prompt"`
	Runner          string   `json:"runner"`
	TargetName      string   `json:"target_name,omitempty"`
	TargetAccount   string   `json:"target_account,omitempty"`
	TargetTags      []string `json:"target_tags,omitempty"`
	Workdir         string   `json:"workdir,omitempty"`
	Model           string   `json:"model,omitempty"`
	PermissionMode  string   `json:"permission_mode"`
	TimeoutSec      int      `json:"timeout_sec"`
	Status          string   `json:"status"`
	AgentID         string   `json:"agent_id,omitempty"`
	AgentName       string   `json:"agent_name,omitempty"` // joined from agents for display
	SubmittedBy     string   `json:"submitted_by,omitempty"`
	CancelRequested bool     `json:"cancel_requested,omitempty"`
	RunAt           int64    `json:"run_at,omitempty"`      // scheduled: when it becomes claimable; 0 = on wake
	ScheduleID      string   `json:"schedule_id,omitempty"` // the schedule that produced it
	ExpiresAt       int64    `json:"expires_at,omitempty"`  // 0 = wait in the queue forever
	CreatedAt       int64    `json:"created_at"`
	ClaimedAt       int64    `json:"claimed_at,omitempty"`
	StartedAt       int64    `json:"started_at,omitempty"`
	FinishedAt      int64    `json:"finished_at,omitempty"`
	ExitCode        *int     `json:"exit_code,omitempty"`
	ResultText      string   `json:"result_text,omitempty"`
	Error           string   `json:"error,omitempty"`
}

// OutputChunk is one appended piece of a task's raw output stream.
type OutputChunk struct {
	Seq   int64  `json:"seq"`
	Chunk string `json:"chunk"`
}

// Store wraps the SQLite database holding agents, tasks, and task output.
type Store struct {
	db  *sql.DB
	cfg ServerConfig
}

func NewStore(cfg ServerConfig) (*Store, error) {
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return nil, fmt.Errorf("create data dir: %w", err)
	}
	dbPath := filepath.Join(cfg.DataDir, "hivemind.db")
	db, err := sql.Open("sqlite", dbPath+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=temp_store(MEMORY)")
	if err != nil {
		return nil, fmt.Errorf("open db: %w", err)
	}
	db.SetMaxOpenConns(1) // SQLite: serialize writes, avoids "database is locked".
	// temp_store=MEMORY: sorts and temp tables never touch disk. Under
	// ProtectSystem=strict there is no writable /tmp, and a sort that spilled
	// there failed the whole query with "disk I/O error" (SQLITE_IOERR_GETTEMPPATH).

	if _, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS agents (
			id            TEXT PRIMARY KEY,
			name          TEXT NOT NULL UNIQUE,
			hostname      TEXT NOT NULL DEFAULT '',
			ip            TEXT NOT NULL DEFAULT '',
			os            TEXT NOT NULL DEFAULT '',
			arch          TEXT NOT NULL DEFAULT '',
			account       TEXT NOT NULL DEFAULT 'personal',
			accept_accounts TEXT NOT NULL DEFAULT '[]',
			tags          TEXT NOT NULL DEFAULT '[]',
			runners       TEXT NOT NULL DEFAULT '["shell"]',
			modules       TEXT NOT NULL DEFAULT '[]',
			advertise_ip  TEXT NOT NULL DEFAULT '',
			meta          TEXT NOT NULL DEFAULT '{}',
			stats         TEXT NOT NULL DEFAULT '{}',
			max_parallel  INTEGER NOT NULL DEFAULT 1,
			registered_at INTEGER NOT NULL,
			last_seen     INTEGER NOT NULL
		);
		CREATE TABLE IF NOT EXISTS tasks (
			id               TEXT PRIMARY KEY,
			prompt           TEXT NOT NULL,
			runner           TEXT NOT NULL DEFAULT 'claude',
			target_name      TEXT NOT NULL DEFAULT '',
			target_account   TEXT NOT NULL DEFAULT '',
			target_tags      TEXT NOT NULL DEFAULT '[]',
			workdir          TEXT NOT NULL DEFAULT '',
			model            TEXT NOT NULL DEFAULT '',
			permission_mode  TEXT NOT NULL DEFAULT 'acceptEdits',
			timeout_sec      INTEGER NOT NULL DEFAULT 3600,
			status           TEXT NOT NULL DEFAULT 'queued',
			agent_id         TEXT NOT NULL DEFAULT '',
			submitted_by     TEXT NOT NULL DEFAULT '',
			cancel_requested INTEGER NOT NULL DEFAULT 0,
			run_at           INTEGER NOT NULL DEFAULT 0,
			schedule_id      TEXT NOT NULL DEFAULT '',
			created_at       INTEGER NOT NULL,
			claimed_at       INTEGER NOT NULL DEFAULT 0,
			started_at       INTEGER NOT NULL DEFAULT 0,
			finished_at      INTEGER NOT NULL DEFAULT 0,
			exit_code        INTEGER,
			result_text      TEXT NOT NULL DEFAULT '',
			error            TEXT NOT NULL DEFAULT ''
		);
		CREATE INDEX IF NOT EXISTS idx_tasks_status_created ON tasks(status, created_at);
		CREATE TABLE IF NOT EXISTS schedules (
			id              TEXT PRIMARY KEY,
			name            TEXT NOT NULL UNIQUE,
			spec            TEXT NOT NULL,
			timezone        TEXT NOT NULL DEFAULT '',
			prompt          TEXT NOT NULL,
			runner          TEXT NOT NULL DEFAULT 'claude',
			target_name     TEXT NOT NULL DEFAULT '',
			target_account  TEXT NOT NULL DEFAULT '',
			target_tags     TEXT NOT NULL DEFAULT '[]',
			workdir         TEXT NOT NULL DEFAULT '',
			model           TEXT NOT NULL DEFAULT '',
			permission_mode TEXT NOT NULL DEFAULT 'acceptEdits',
			timeout_sec     INTEGER NOT NULL DEFAULT 3600,
			max_delay_sec   INTEGER NOT NULL DEFAULT 0,
			enabled         INTEGER NOT NULL DEFAULT 1,
			next_at         INTEGER NOT NULL DEFAULT 0,
			last_fired_at   INTEGER NOT NULL DEFAULT 0,
			last_task_id    TEXT NOT NULL DEFAULT '',
			created_at      INTEGER NOT NULL
		);
		CREATE INDEX IF NOT EXISTS idx_tasks_agent ON tasks(agent_id);
		CREATE INDEX IF NOT EXISTS idx_tasks_created ON tasks(created_at, id);
		CREATE TABLE IF NOT EXISTS task_output (
			task_id TEXT NOT NULL,
			seq     INTEGER NOT NULL,
			chunk   TEXT NOT NULL,
			PRIMARY KEY (task_id, seq)
		);
	`); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}

	// Columns added after the initial schema; a no-op error when they already
	// exist. Keeps pre-release dev databases usable without a migration tool.
	for _, ddl := range []string{
		`ALTER TABLE agents ADD COLUMN runners TEXT NOT NULL DEFAULT '["shell"]'`,
		`ALTER TABLE agents ADD COLUMN modules TEXT NOT NULL DEFAULT '[]'`,
		`ALTER TABLE agents ADD COLUMN accept_accounts TEXT NOT NULL DEFAULT '[]'`,
		`ALTER TABLE agents ADD COLUMN stats TEXT NOT NULL DEFAULT '{}'`,
		`ALTER TABLE agents ADD COLUMN advertise_ip TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE tasks ADD COLUMN runner TEXT NOT NULL DEFAULT 'claude'`,
		`ALTER TABLE tasks ADD COLUMN target_account TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE tasks ADD COLUMN expires_at INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE tasks ADD COLUMN run_at INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE tasks ADD COLUMN schedule_id TEXT NOT NULL DEFAULT ''`,
	} {
		_, _ = db.Exec(ddl)
	}

	return &Store{db: db, cfg: cfg}, nil
}

func (s *Store) Close() error { return s.db.Close() }

func newID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func marshalStrings(v []string) string {
	if v == nil {
		v = []string{}
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func unmarshalStrings(s string) []string {
	var v []string
	if json.Unmarshal([]byte(s), &v) != nil || v == nil {
		return []string{}
	}
	return v
}

// acceptsAccount is a machine-side guard, not a matchmaking rule. An empty
// policy runs anything (the default). An explicit policy runs only tasks
// carrying one of the listed labels; unlabeled tasks are refused too.
func acceptsAccount(policy []string, label string) bool {
	if len(policy) == 0 {
		return true
	}
	if label == "" {
		return false
	}
	return subset([]string{label}, policy)
}

// subset reports whether every element of need is present in have.
func subset(need, have []string) bool {
	for _, n := range need {
		found := false
		for _, h := range have {
			if n == h {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// --- Agents ----------------------------------------------------------------

const agentCols = `id, name, hostname, ip, advertise_ip, os, arch, account, accept_accounts, tags, runners, modules, meta, stats, max_parallel, registered_at, last_seen`

func scanAgent(sc interface{ Scan(...any) error }) (Agent, error) {
	var a Agent
	var accepts, tags, runners, modules, meta, stats string
	err := sc.Scan(&a.ID, &a.Name, &a.Hostname, &a.IP, &a.AdvertiseIP, &a.OS, &a.Arch, &a.Account,
		&accepts, &tags, &runners, &modules, &meta, &stats, &a.MaxParallel, &a.RegisteredAt, &a.LastSeen)
	if err != nil {
		return Agent{}, err
	}
	a.AcceptAccounts = unmarshalStrings(accepts)
	if len(a.AcceptAccounts) == 0 {
		a.AcceptAccounts = nil // keep "no policy" as absent in JSON
	}
	a.Tags = unmarshalStrings(tags)
	a.Runners = unmarshalStrings(runners)
	a.Modules = unmarshalStrings(modules)
	if json.Unmarshal([]byte(meta), &a.Meta) != nil {
		a.Meta = nil
	}
	var st HostStats
	if json.Unmarshal([]byte(stats), &st) == nil && st.CollectedAt > 0 {
		a.Stats = &st
	}
	return a, nil
}

// UpsertAgent registers an agent, keyed by name: re-registering under the same
// name updates the existing row (and keeps its id), so agent restarts never
// create duplicates.
func (s *Store) UpsertAgent(a Agent) (Agent, error) {
	now := time.Now().Unix()
	meta, _ := json.Marshal(a.Meta)
	if a.MaxParallel < 1 {
		a.MaxParallel = 1
	}
	if len(a.Runners) == 0 {
		a.Runners = []string{runnerShell}
	}
	stats := "{}"
	if a.Stats != nil {
		if b, err := json.Marshal(a.Stats); err == nil {
			stats = string(b)
		}
	}
	_, err := s.db.Exec(`
		INSERT INTO agents (id, name, hostname, ip, advertise_ip, os, arch, account, accept_accounts, tags, runners, modules, meta, stats, max_parallel, registered_at, last_seen)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(name) DO UPDATE SET
			hostname=excluded.hostname, ip=excluded.ip, advertise_ip=excluded.advertise_ip,
			os=excluded.os, arch=excluded.arch,
			account=excluded.account, accept_accounts=excluded.accept_accounts,
			tags=excluded.tags, runners=excluded.runners, modules=excluded.modules, meta=excluded.meta,
			stats=excluded.stats, max_parallel=excluded.max_parallel, last_seen=excluded.last_seen`,
		newID(), a.Name, a.Hostname, a.IP, a.AdvertiseIP, a.OS, a.Arch, a.Account, marshalStrings(a.AcceptAccounts),
		marshalStrings(a.Tags), marshalStrings(a.Runners), marshalStrings(a.Modules), string(meta), stats, a.MaxParallel, now, now)
	if err != nil {
		return Agent{}, err
	}
	return s.GetAgentByName(a.Name)
}

func (s *Store) GetAgent(id string) (Agent, error) {
	row := s.db.QueryRow(`SELECT `+agentCols+` FROM agents WHERE id = ?`, id)
	return scanAgent(row)
}

func (s *Store) GetAgentByName(name string) (Agent, error) {
	row := s.db.QueryRow(`SELECT `+agentCols+` FROM agents WHERE name = ?`, name)
	return scanAgent(row)
}

// DeleteAgent removes an agent by id or, failing that, by name — the
// uninstall flow. Its claimed/running tasks are failed first: once the row is
// gone, the sweep's join can no longer see them and they would hang forever.
// Returns the removed agent and the tasks that were failed.
func (s *Store) DeleteAgent(idOrName string) (Agent, []Task, error) {
	a, err := s.GetAgent(idOrName)
	if errors.Is(err, sql.ErrNoRows) {
		a, err = s.GetAgentByName(idOrName)
	}
	if err != nil {
		return Agent{}, nil, err
	}

	failed, err := s.FailAgentTasks(a.ID, "agent removed")
	if err != nil {
		return a, failed, err
	}
	_, err = s.db.Exec(`DELETE FROM agents WHERE id = ?`, a.ID)
	return a, failed, err
}

// FailAgentTasks fails everything one agent still has claimed or running.
// Used when a machine is removed, and when it re-registers: a freshly started
// process cannot be running anything, so whatever is still marked in flight
// died with the process that owned it.
func (s *Store) FailAgentTasks(agentID, reason string) ([]Task, error) {
	ids, err := s.queryIDs(`SELECT id FROM tasks WHERE agent_id = ? AND status IN (?, ?)`,
		agentID, statusClaimed, statusRunning)
	if err != nil {
		return nil, err
	}
	return s.failTasks(ids, reason)
}

// queryIDs runs a single-column id query.
func (s *Store) queryIDs(query string, args ...any) ([]string, error) {
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// failTasks marks the given tasks failed, skipping any that reached a terminal
// state meanwhile. Returns the ones it actually changed, for broadcasting.
func (s *Store) failTasks(ids []string, reason string) ([]Task, error) {
	failed := []Task{}
	now := time.Now().Unix()
	for _, id := range ids {
		res, err := s.db.Exec(`
			UPDATE tasks SET status = ?, error = ?, finished_at = ?
			WHERE id = ? AND status IN (?, ?)`,
			statusFailed, reason, now, id, statusClaimed, statusRunning)
		if err != nil {
			return failed, err
		}
		if n, _ := res.RowsAffected(); n == 1 {
			if t, err := s.GetTask(id); err == nil {
				failed = append(failed, t)
			}
		}
	}
	return failed, nil
}

func (s *Store) ListAgents() ([]Agent, error) {
	rows, err := s.db.Query(`SELECT ` + agentCols + ` FROM agents ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	agents := []Agent{}
	for rows.Next() {
		a, err := scanAgent(rows)
		if err != nil {
			return nil, err
		}
		agents = append(agents, a)
	}
	return agents, rows.Err()
}

// Heartbeat refreshes an agent's liveness timestamp and, when ip is
// non-empty, its observed address.
func (s *Store) Heartbeat(id, ip string) error {
	res, err := s.db.Exec(
		`UPDATE agents SET last_seen = ?, ip = CASE WHEN ? = '' THEN ip ELSE ? END WHERE id = ?`,
		time.Now().Unix(), ip, ip, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// UpdateAgentStats stores a fresh health snapshot delivered with a heartbeat.
func (s *Store) UpdateAgentStats(id string, st HostStats) error {
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`UPDATE agents SET stats = ? WHERE id = ?`, string(b), id)
	return err
}

// TaskCounts returns the number of tasks per status.
func (s *Store) TaskCounts() (map[string]int64, error) {
	rows, err := s.db.Query(`SELECT status, COUNT(*) FROM tasks GROUP BY status`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := map[string]int64{}
	for rows.Next() {
		var status string
		var n int64
		if err := rows.Scan(&status, &n); err != nil {
			return nil, err
		}
		counts[status] = n
	}
	return counts, rows.Err()
}

// TaskStats24h summarizes the last day of work for the dashboard.
type TaskStats24h struct {
	Total      int64   `json:"total"`
	Succeeded  int64   `json:"succeeded"`
	Failed     int64   `json:"failed"` // failed + timeout
	AvgSeconds float64 `json:"avg_seconds"`
}

func (s *Store) Stats24h() (TaskStats24h, error) {
	var st TaskStats24h
	cutoff := time.Now().Add(-24 * time.Hour).Unix()
	err := s.db.QueryRow(`
		SELECT COUNT(*),
		       COALESCE(SUM(status = 'succeeded'), 0),
		       COALESCE(SUM(status IN ('failed', 'timeout')), 0),
		       COALESCE(AVG(CASE WHEN status = 'succeeded' AND started_at > 0
		                         THEN finished_at - started_at END), 0)
		FROM tasks WHERE created_at > ?`, cutoff).
		Scan(&st.Total, &st.Succeeded, &st.Failed, &st.AvgSeconds)
	return st, err
}

// DBSize reports the on-disk footprint of the database (main file + WAL).
func (s *Store) DBSize() int64 {
	var total int64
	for _, suffix := range []string{"", "-wal"} {
		if fi, err := os.Stat(filepath.Join(s.cfg.DataDir, "hivemind.db"+suffix)); err == nil {
			total += fi.Size()
		}
	}
	return total
}

// CancelRequestedIDs returns ids of this agent's claimed/running tasks with a
// pending cancel request — delivered back on the heartbeat response.
func (s *Store) CancelRequestedIDs(agentID string) ([]string, error) {
	rows, err := s.db.Query(`
		SELECT id FROM tasks
		WHERE agent_id = ? AND cancel_requested = 1 AND status IN (?, ?)`,
		agentID, statusClaimed, statusRunning)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// --- Tasks -----------------------------------------------------------------

const taskCols = `t.id, t.prompt, t.runner, t.target_name, t.target_account, t.target_tags, t.workdir, t.model,
	t.permission_mode, t.timeout_sec, t.status, t.agent_id, COALESCE(a.name, ''),
	t.submitted_by, t.cancel_requested, t.run_at, t.schedule_id, t.expires_at, t.created_at, t.claimed_at, t.started_at,
	t.finished_at, t.exit_code, t.result_text, t.error`

const taskFrom = ` FROM tasks t LEFT JOIN agents a ON a.id = t.agent_id `

func scanTask(sc interface{ Scan(...any) error }) (Task, error) {
	var t Task
	var tags string
	var cancel int
	var exit sql.NullInt64
	err := sc.Scan(&t.ID, &t.Prompt, &t.Runner, &t.TargetName, &t.TargetAccount, &tags, &t.Workdir, &t.Model,
		&t.PermissionMode, &t.TimeoutSec, &t.Status, &t.AgentID, &t.AgentName,
		&t.SubmittedBy, &cancel, &t.RunAt, &t.ScheduleID, &t.ExpiresAt, &t.CreatedAt, &t.ClaimedAt, &t.StartedAt,
		&t.FinishedAt, &exit, &t.ResultText, &t.Error)
	if err != nil {
		return Task{}, err
	}
	t.TargetTags = unmarshalStrings(tags)
	t.CancelRequested = cancel == 1
	if exit.Valid {
		v := int(exit.Int64)
		t.ExitCode = &v
	}
	return t, nil
}

func (s *Store) CreateTask(t Task) (Task, error) {
	t.ID = newID()
	if t.Status != statusScheduled {
		t.Status = statusQueued
	}
	t.CreatedAt = time.Now().Unix()
	if t.Runner == "" {
		t.Runner = runnerClaude
	}
	if t.PermissionMode == "" {
		t.PermissionMode = "acceptEdits"
	}
	if t.TimeoutSec <= 0 {
		t.TimeoutSec = 3600
	}
	_, err := s.db.Exec(`
		INSERT INTO tasks (id, prompt, runner, target_name, target_account, target_tags, workdir, model,
			permission_mode, timeout_sec, status, submitted_by, run_at, schedule_id, expires_at, created_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		t.ID, t.Prompt, t.Runner, t.TargetName, t.TargetAccount, marshalStrings(t.TargetTags), t.Workdir, t.Model,
		t.PermissionMode, t.TimeoutSec, t.Status, t.SubmittedBy, t.RunAt, t.ScheduleID, t.ExpiresAt, t.CreatedAt)
	if err != nil {
		return Task{}, err
	}
	return s.GetTask(t.ID)
}

// GetTask fetches a task by full id, or by a unique id prefix (git-style).
func (s *Store) GetTask(id string) (Task, error) {
	if len(id) == 32 {
		row := s.db.QueryRow(`SELECT `+taskCols+taskFrom+`WHERE t.id = ?`, id)
		return scanTask(row)
	}
	rows, err := s.db.Query(`SELECT `+taskCols+taskFrom+`WHERE t.id LIKE ? LIMIT 2`, id+"%")
	if err != nil {
		return Task{}, err
	}
	defer rows.Close()
	var found []Task
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return Task{}, err
		}
		found = append(found, t)
	}
	if err := rows.Err(); err != nil {
		return Task{}, err
	}
	switch len(found) {
	case 1:
		return found[0], nil
	case 0:
		return Task{}, sql.ErrNoRows
	default:
		return Task{}, fmt.Errorf("ambiguous task id prefix %q", id)
	}
}

// listPromptChars is how much of a prompt a list row carries. Enough for a
// table cell; the full record is one GetTask away.
const listPromptChars = 200

// listCols is taskCols cut down for a list: a prompt excerpt and no result.
// Full rows make the dashboard's 100-row page exceed a megabyte; nothing
// reads a result out of a list.
var listCols = strings.NewReplacer(
	"t.prompt,", fmt.Sprintf("CASE WHEN length(t.prompt) > %d THEN substr(t.prompt, 1, %d) || '…' ELSE t.prompt END,",
		listPromptChars, listPromptChars),
	"t.result_text,", "'',",
).Replace(taskCols)

// ListTasks returns summaries, newest first: see listCols.
func (s *Store) ListTasks(status, agent string, limit int) ([]Task, error) {
	if limit <= 0 || limit > 1000 {
		limit = 100
	}
	q := `SELECT ` + listCols + taskFrom + `WHERE 1=1`
	args := []any{}
	if status != "" {
		q += ` AND t.status = ?`
		args = append(args, status)
	}
	if agent != "" {
		q += ` AND (t.agent_id = ? OR a.name = ?)`
		args = append(args, agent, agent)
	}
	q += ` ORDER BY t.created_at DESC, t.id DESC LIMIT ?`
	args = append(args, limit)

	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tasks := []Task{}
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		tasks = append(tasks, t)
	}
	return tasks, rows.Err()
}

// ClaimNext atomically assigns the oldest matching queued task to the agent.
// A task matches when it has no target or targets this agent by name, and the
// agent carries all of the task's target tags. Returns ok=false when nothing
// matches. SetMaxOpenConns(1) already serializes access; the guarded UPDATE
// (WHERE status='queued') is defense-in-depth against double claims.
func (s *Store) ClaimNext(agentID string) (Task, bool, error) {
	ag, err := s.GetAgent(agentID)
	if err != nil {
		return Task{}, false, err
	}
	// An expired task is not claimable even before the sweep gets to it: its
	// window has closed, and running it late is exactly what it asked not to.
	rows, err := s.db.Query(`SELECT `+taskCols+taskFrom+`
		WHERE t.status = ? AND (t.target_name = '' OR t.target_name = ?)
		AND (t.expires_at = 0 OR t.expires_at > ?)
		ORDER BY t.created_at, t.id`, statusQueued, ag.Name, time.Now().Unix())
	if err != nil {
		return Task{}, false, err
	}
	var candidates []Task
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			_ = rows.Close()
			return Task{}, false, err
		}
		candidates = append(candidates, t)
	}
	if err := rows.Close(); err != nil {
		return Task{}, false, err
	}
	if err := rows.Err(); err != nil {
		return Task{}, false, err
	}

	for _, t := range candidates {
		if !acceptsAccount(ag.AcceptAccounts, t.TargetAccount) {
			continue // this machine is guarded and the task isn't labeled for it
		}
		if !subset(t.TargetTags, ag.Tags) {
			continue
		}
		if !subset([]string{t.Runner}, ag.Runners) {
			continue // this agent can't execute the task's runner kind
		}
		res, err := s.db.Exec(`
			UPDATE tasks SET status = ?, agent_id = ?, claimed_at = ?
			WHERE id = ? AND status = ?`,
			statusClaimed, agentID, time.Now().Unix(), t.ID, statusQueued)
		if err != nil {
			return Task{}, false, err
		}
		if n, _ := res.RowsAffected(); n == 1 {
			claimed, err := s.GetTask(t.ID)
			return claimed, err == nil, err
		}
	}
	return Task{}, false, nil
}

// StartTask moves a claimed task to running.
func (s *Store) StartTask(id, agentID string) error {
	res, err := s.db.Exec(`
		UPDATE tasks SET status = ?, started_at = ?
		WHERE id = ? AND agent_id = ? AND status = ?`,
		statusRunning, time.Now().Unix(), id, agentID, statusClaimed)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errConflict
	}
	return nil
}

// CompleteTask moves a claimed/running task to a terminal status.
func (s *Store) CompleteTask(id, agentID, status string, exitCode *int, resultText, errMsg string) error {
	if !terminalStatus(status) {
		return errConflict
	}
	var exit sql.NullInt64
	if exitCode != nil {
		exit = sql.NullInt64{Int64: int64(*exitCode), Valid: true}
	}
	res, err := s.db.Exec(`
		UPDATE tasks SET status = ?, exit_code = ?, result_text = ?, error = ?, finished_at = ?
		WHERE id = ? AND agent_id = ? AND status IN (?, ?)`,
		status, exit, resultText, errMsg, time.Now().Unix(),
		id, agentID, statusClaimed, statusRunning)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errConflict
	}
	return nil
}

// CancelTask cancels a queued task outright, or flags a claimed/running one so
// its agent stops it. direct=true means the task went straight to cancelled.
func (s *Store) CancelTask(id string) (Task, bool, error) {
	t, err := s.GetTask(id)
	if err != nil {
		return Task{}, false, err
	}
	res, err := s.db.Exec(`
		UPDATE tasks SET status = ?, finished_at = ?, error = 'cancelled before start'
		WHERE id = ? AND status IN (?, ?)`,
		statusCancelled, time.Now().Unix(), t.ID, statusQueued, statusScheduled)
	if err != nil {
		return Task{}, false, err
	}
	if n, _ := res.RowsAffected(); n == 1 {
		t, err = s.GetTask(t.ID)
		return t, true, err
	}
	res, err = s.db.Exec(`
		UPDATE tasks SET cancel_requested = 1
		WHERE id = ? AND status IN (?, ?)`, t.ID, statusClaimed, statusRunning)
	if err != nil {
		return Task{}, false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Task{}, false, errConflict // already finished
	}
	t, err = s.GetTask(t.ID)
	return t, false, err
}

// FailLostTasks fails claimed/running tasks whose agent has not been seen since
// cutoff. Prompts have side effects, so lost tasks are failed, never requeued.
func (s *Store) FailLostTasks(cutoff int64) ([]Task, error) {
	ids, err := s.queryIDs(`
		SELECT t.id FROM tasks t JOIN agents a ON a.id = t.agent_id
		WHERE t.status IN (?, ?) AND a.last_seen < ?`,
		statusClaimed, statusRunning, cutoff)
	if err != nil {
		return nil, err
	}
	return s.failTasks(ids, "agent lost")
}

// RequeueStaleClaims returns claimed-but-never-started tasks (claimed before
// cutoff) to the queue — covers an agent that claimed and died before starting
// while its heartbeat still looked alive.
func (s *Store) RequeueStaleClaims(cutoff int64) ([]Task, error) {
	rows, err := s.db.Query(`
		SELECT id FROM tasks WHERE status = ? AND claimed_at < ?`,
		statusClaimed, cutoff)
	if err != nil {
		return nil, err
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	requeued := []Task{}
	for _, id := range ids {
		res, err := s.db.Exec(`
			UPDATE tasks SET status = ?, agent_id = '', claimed_at = 0
			WHERE id = ? AND status = ?`, statusQueued, id, statusClaimed)
		if err != nil {
			return requeued, err
		}
		if n, _ := res.RowsAffected(); n == 1 {
			if t, err := s.GetTask(id); err == nil {
				requeued = append(requeued, t)
			}
		}
	}
	return requeued, nil
}

// Prune deletes finished tasks (and their output) older than MaxTaskAgeDays.
func (s *Store) Prune() (int, error) {
	if s.cfg.MaxTaskAgeDays <= 0 {
		return 0, nil
	}
	cutoff := time.Now().Add(-time.Duration(s.cfg.MaxTaskAgeDays) * 24 * time.Hour).Unix()
	if _, err := s.db.Exec(`
		DELETE FROM task_output WHERE task_id IN
			(SELECT id FROM tasks WHERE finished_at > 0 AND finished_at < ?)`, cutoff); err != nil {
		return 0, err
	}
	res, err := s.db.Exec(`DELETE FROM tasks WHERE finished_at > 0 AND finished_at < ?`, cutoff)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// --- Task output -----------------------------------------------------------

// AppendOutput stores one output chunk. Duplicate seqs are ignored (idempotent
// retries). Once a task's total output exceeds the cap, a truncation marker is
// stored and further chunks are dropped. Returns whether the chunk was stored.
func (s *Store) AppendOutput(taskID string, seq int64, chunk string) (bool, error) {
	capBytes := s.cfg.MaxOutputMB << 20
	var total int64
	if err := s.db.QueryRow(
		`SELECT COALESCE(SUM(LENGTH(chunk)), 0) FROM task_output WHERE task_id = ?`,
		taskID).Scan(&total); err != nil {
		return false, err
	}
	if total >= capBytes {
		return false, nil
	}
	if total+int64(len(chunk)) > capBytes {
		// Keep what fits, then a marker. The marker pushes the total past the
		// cap, so every later chunk lands in the >= cap drop above.
		keep := capBytes - total
		if keep > int64(len(chunk)) {
			keep = int64(len(chunk))
		}
		chunk = chunk[:keep] + fmt.Sprintf("\n[hivemind: output truncated at %d MB]\n", s.cfg.MaxOutputMB)
	}
	res, err := s.db.Exec(
		`INSERT OR IGNORE INTO task_output (task_id, seq, chunk) VALUES (?,?,?)`,
		taskID, seq, chunk)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// GetOutput returns chunks with seq > after, oldest first.
func (s *Store) GetOutput(taskID string, after int64) ([]OutputChunk, error) {
	rows, err := s.db.Query(`
		SELECT seq, chunk FROM task_output
		WHERE task_id = ? AND seq > ? ORDER BY seq`, taskID, after)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	chunks := []OutputChunk{}
	for rows.Next() {
		var c OutputChunk
		if err := rows.Scan(&c.Seq, &c.Chunk); err != nil {
			return nil, err
		}
		chunks = append(chunks, c)
	}
	return chunks, rows.Err()
}

// --- schedules --------------------------------------------------------------

const schedCols = `id, name, spec, timezone, prompt, runner, target_name, target_account, target_tags,
	workdir, model, permission_mode, timeout_sec, max_delay_sec, enabled, next_at,
	last_fired_at, last_task_id, created_at`

func scanSchedule(sc interface{ Scan(...any) error }) (Schedule, error) {
	var s Schedule
	var tags string
	var enabled int
	err := sc.Scan(&s.ID, &s.Name, &s.Spec, &s.TZ, &s.Prompt, &s.Runner, &s.TargetName, &s.TargetAccount, &tags,
		&s.Workdir, &s.Model, &s.PermissionMode, &s.TimeoutSec, &s.MaxDelaySec, &enabled, &s.NextAt,
		&s.LastFiredAt, &s.LastTaskID, &s.CreatedAt)
	if err != nil {
		return Schedule{}, err
	}
	s.TargetTags = unmarshalStrings(tags)
	s.Enabled = enabled == 1
	return s, nil
}

// CreateSchedule stores a schedule and computes its first run. A name is the
// handle used everywhere else, so it must be unique.
func (s *Store) CreateSchedule(sc Schedule) (Schedule, error) {
	sc.ID = newID()
	sc.CreatedAt = time.Now().Unix()
	sc.Enabled = true
	if sc.Runner == "" {
		sc.Runner = runnerClaude
	}
	if sc.PermissionMode == "" {
		sc.PermissionMode = "acceptEdits"
	}
	if sc.TimeoutSec <= 0 {
		sc.TimeoutSec = 3600
	}
	next, err := nextRun(sc, time.Now())
	if err != nil {
		return Schedule{}, err
	}
	if !next.IsZero() {
		sc.NextAt = next.Unix()
	}
	_, err = s.db.Exec(`
		INSERT INTO schedules (id, name, spec, timezone, prompt, runner, target_name, target_account,
			target_tags, workdir, model, permission_mode, timeout_sec, max_delay_sec, enabled, next_at, created_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,1,?,?)`,
		sc.ID, sc.Name, sc.Spec, sc.TZ, sc.Prompt, sc.Runner, sc.TargetName, sc.TargetAccount,
		marshalStrings(sc.TargetTags), sc.Workdir, sc.Model, sc.PermissionMode, sc.TimeoutSec,
		sc.MaxDelaySec, sc.NextAt, sc.CreatedAt)
	if err != nil {
		return Schedule{}, err
	}
	return s.GetSchedule(sc.ID)
}

// GetSchedule fetches by id or, failing that, by name.
func (s *Store) GetSchedule(idOrName string) (Schedule, error) {
	row := s.db.QueryRow(`SELECT `+schedCols+` FROM schedules WHERE id = ? OR name = ?`, idOrName, idOrName)
	return scanSchedule(row)
}

func (s *Store) ListSchedules() ([]Schedule, error) {
	rows, err := s.db.Query(`SELECT ` + schedCols + ` FROM schedules ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Schedule{}
	for rows.Next() {
		sc, err := scanSchedule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sc)
	}
	return out, rows.Err()
}

func (s *Store) DeleteSchedule(idOrName string) error {
	res, err := s.db.Exec(`DELETE FROM schedules WHERE id = ? OR name = ?`, idOrName, idOrName)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// SetScheduleEnabled pauses or resumes a schedule. Resuming recomputes the
// next run from now, so a schedule paused over a holiday does not come back
// owing a backlog.
func (s *Store) SetScheduleEnabled(idOrName string, enabled bool) (Schedule, error) {
	sc, err := s.GetSchedule(idOrName)
	if err != nil {
		return Schedule{}, err
	}
	next := sc.NextAt
	if enabled && !sc.isWake() {
		t, err := nextRun(sc, time.Now())
		if err != nil {
			return Schedule{}, err
		}
		next = t.Unix()
	}
	flag := 0
	if enabled {
		flag = 1
	}
	if _, err := s.db.Exec(`UPDATE schedules SET enabled = ?, next_at = ? WHERE id = ?`,
		flag, next, sc.ID); err != nil {
		return Schedule{}, err
	}
	return s.GetSchedule(sc.ID)
}

// DueSchedules lists enabled clock schedules whose time has passed. @wake
// schedules never appear here — they fire from the online transition instead.
func (s *Store) DueSchedules(now int64) ([]Schedule, error) {
	rows, err := s.db.Query(`SELECT `+schedCols+`
		FROM schedules WHERE enabled = 1 AND next_at > 0 AND next_at <= ? ORDER BY next_at`, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Schedule{}
	for rows.Next() {
		sc, err := scanSchedule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sc)
	}
	return out, rows.Err()
}

// WakeSchedulesFor lists enabled @wake schedules aimed at one machine.
func (s *Store) WakeSchedulesFor(agentName string) ([]Schedule, error) {
	rows, err := s.db.Query(`SELECT `+schedCols+`
		FROM schedules WHERE enabled = 1 AND next_at = 0 AND target_name = ? ORDER BY name`, agentName)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Schedule{}
	for rows.Next() {
		sc, err := scanSchedule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sc)
	}
	return out, rows.Err()
}

// PendingRun is the not-yet-runnable task a schedule has already materialised.
// Exactly one exists per enabled schedule, which is what lets the task list
// show what is coming rather than only what has happened.
func (s *Store) PendingRun(scheduleID string) (Task, error) {
	row := s.db.QueryRow(`SELECT `+taskCols+taskFrom+`
		WHERE t.schedule_id = ? AND t.status = ? ORDER BY t.created_at DESC LIMIT 1`,
		scheduleID, statusScheduled)
	return scanTask(row)
}

// DropPendingRun removes a schedule's materialised run — when it is paused,
// edited, or deleted. Anything already queued or running is left alone: it has
// escaped the schedule's control and is now just work in flight.
func (s *Store) DropPendingRun(scheduleID string) error {
	_, err := s.db.Exec(`DELETE FROM tasks WHERE schedule_id = ? AND status = ?`,
		scheduleID, statusScheduled)
	return err
}

// DueScheduledTasks lists scheduled tasks whose clock has come. A run_at of 0
// is never due here: it is waiting for its machine to wake, not for a time.
func (s *Store) DueScheduledTasks(now int64) ([]Task, error) {
	return s.tasksWhere(`t.status = ? AND t.run_at > 0 AND t.run_at <= ?`, statusScheduled, now)
}

// WakeScheduledTasks lists scheduled tasks waiting on one machine waking up.
func (s *Store) WakeScheduledTasks(agentName string) ([]Task, error) {
	return s.tasksWhere(`t.status = ? AND t.run_at = 0 AND t.target_name = ?`, statusScheduled, agentName)
}

func (s *Store) tasksWhere(where string, args ...any) ([]Task, error) {
	rows, err := s.db.Query(`SELECT `+taskCols+taskFrom+`WHERE `+where+` ORDER BY t.created_at`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Task{}
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// ActivateScheduledTask moves a task from scheduled into the queue, which is
// the moment it becomes claimable. expiresAt is applied now rather than at
// materialisation: the max_delay window starts when the task becomes runnable,
// not when it was first written down.
//
// The status guard makes two activations of the same row — a sweep racing a
// wake event — a no-op for the loser.
func (s *Store) ActivateScheduledTask(id string, expiresAt int64) (Task, error) {
	res, err := s.db.Exec(`
		UPDATE tasks SET status = ?, run_at = 0, expires_at = ?, created_at = ?
		WHERE id = ? AND status = ?`,
		statusQueued, expiresAt, time.Now().Unix(), id, statusScheduled)
	if err != nil {
		return Task{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Task{}, errConflict
	}
	return s.GetTask(id)
}

// SkipScheduledTask retires a materialised run that is not going to happen,
// with the reason recorded. A skip stays visible in history rather than being
// deleted: "this run was dropped because the previous one was still going" is
// worth being able to see later.
func (s *Store) SkipScheduledTask(id, reason string) (Task, error) {
	res, err := s.db.Exec(`
		UPDATE tasks SET status = ?, error = ?, finished_at = ?
		WHERE id = ? AND status = ?`,
		statusCancelled, reason, time.Now().Unix(), id, statusScheduled)
	if err != nil {
		return Task{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Task{}, errConflict
	}
	return s.GetTask(id)
}

// MarkScheduleFired records a run and moves the schedule on. next is zero for
// @wake, which has no clock.
//
// The guard is optimistic concurrency on the state `prev` was read at, so two
// firings of the same occurrence — a sweep racing another sweep, or a wake
// event landing beside a clock tick — cannot both win. It deliberately does
// not compare timestamps: two deliberate runs in the same second are a real
// thing a person can ask for, and only a genuine double-fire re-reads nothing.
func (s *Store) MarkScheduleFired(prev Schedule, taskID string, firedAt int64, next time.Time) error {
	var nextAt int64
	if !next.IsZero() {
		nextAt = next.Unix()
	}
	res, err := s.db.Exec(`
		UPDATE schedules SET last_fired_at = ?, last_task_id = ?, next_at = ?
		WHERE id = ? AND next_at = ? AND last_fired_at = ?`,
		firedAt, taskID, nextAt, prev.ID, prev.NextAt, prev.LastFiredAt)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errConflict
	}
	return nil
}

// ExpireTasks cancels queued tasks whose window has closed. Nothing ran and
// nothing broke, so they are cancelled rather than failed — a missed window
// should not read as an execution failure in the day's counts.
func (s *Store) ExpireTasks(now int64) ([]Task, error) {
	ids, err := s.queryIDs(`SELECT id FROM tasks
		WHERE status = ? AND expires_at > 0 AND expires_at <= ?`, statusQueued, now)
	if err != nil {
		return nil, err
	}
	out := []Task{}
	for _, id := range ids {
		res, err := s.db.Exec(`
			UPDATE tasks SET status = ?, error = ?, finished_at = ?
			WHERE id = ? AND status = ?`,
			statusCancelled, "expired: no machine claimed it in time", now, id, statusQueued)
		if err != nil {
			return out, err
		}
		if n, _ := res.RowsAffected(); n == 1 {
			if t, err := s.GetTask(id); err == nil {
				out = append(out, t)
			}
		}
	}
	return out, nil
}
