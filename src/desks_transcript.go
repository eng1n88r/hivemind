package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"strings"
	"time"
)

const (
	deskRecentIDs  = 256
	deskPendingCap = 256
)

var (
	deskWant = [][]byte{
		[]byte(`{"parentUuid"`),
		[]byte(`{"type":"ai-title"`),
		[]byte(`{"type":"last-prompt"`),
		[]byte(`{"type":"permission-mode"`),
	}
	deskEditTools  = map[string]bool{"Edit": true, "Write": true, "MultiEdit": true, "NotebookEdit": true}
	deskAgentTools = map[string]bool{"Agent": true, "Task": true}
	deskStdoutTag  = regexp.MustCompile(`</?local-command-stdout>`)
	deskTaskID     = regexp.MustCompile(`<task-id>([^<]+)</task-id>`)
)

type deskUsage struct {
	Model        string `json:"model"`
	In           int64  `json:"in"`
	Out          int64  `json:"out"`
	Thinking     int64  `json:"thinking"`
	CacheRead    int64  `json:"cacheRead"`
	CacheWrite5m int64  `json:"cacheWrite5m"`
	CacheWrite1h int64  `json:"cacheWrite1h"`
}

func (u *deskUsage) add(v deskUsage, sign int64) {
	u.In += sign * v.In
	u.Out += sign * v.Out
	u.Thinking += sign * v.Thinking
	u.CacheRead += sign * v.CacheRead
	u.CacheWrite5m += sign * v.CacheWrite5m
	u.CacheWrite1h += sign * v.CacheWrite1h
}

type deskRecap struct {
	Text  string `json:"text"`
	At    int64  `json:"at"`
	Stale bool   `json:"stale"`
}

type deskTool struct {
	id   string
	name string
	desc string
}

type deskBg struct {
	id   string
	desc string
}

type deskStats struct {
	offset int64
	rest   []byte
	used   time.Time

	totals map[string]*deskUsage
	recent map[string]deskUsage
	ring   [deskRecentIDs]string
	ringN  int

	tools      map[string]int
	pending    []deskTool
	bg         []deskBg
	touched    []string
	touchedSet map[string]struct{}

	title       string
	lastPrompt  string
	permMode    string
	model       string
	requested   string
	effort      string
	branch      string
	cwd         string
	ctx         int64
	ctxMax      int64
	lastTs      int64
	prompts     int
	lastTool    *deskTool
	agentsTotal int
	recap       *deskRecap
}

func newDeskStats() *deskStats {
	return &deskStats{
		totals:     map[string]*deskUsage{},
		recent:     map[string]deskUsage{},
		tools:      map[string]int{},
		touchedSet: map[string]struct{}{},
	}
}

type deskRawUsage struct {
	InputTokens              int64 `json:"input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
	CacheCreation            *struct {
		Ephemeral1h int64 `json:"ephemeral_1h_input_tokens"`
	} `json:"cache_creation"`
	OutputTokensDetails *struct {
		ThinkingTokens int64 `json:"thinking_tokens"`
	} `json:"output_tokens_details"`
}

type deskMessage struct {
	ID      string          `json:"id"`
	Model   string          `json:"model"`
	Usage   *deskRawUsage   `json:"usage"`
	Content json.RawMessage `json:"content"`
}

type deskLine struct {
	Type           string          `json:"type"`
	Cwd            string          `json:"cwd"`
	IsSidechain    bool            `json:"isSidechain"`
	IsMeta         bool            `json:"isMeta"`
	AiTitle        string          `json:"aiTitle"`
	LastPrompt     json.RawMessage `json:"lastPrompt"`
	PermissionMode string          `json:"permissionMode"`
	Subtype        string          `json:"subtype"`
	Content        json.RawMessage `json:"content"`
	Timestamp      string          `json:"timestamp"`
	RequestedModel string          `json:"requestedModel"`
	Effort         string          `json:"effort"`
	GitBranch      string          `json:"gitBranch"`
	CommandRun     *struct {
		Command string `json:"command"`
	} `json:"commandRun"`
	Message    *deskMessage `json:"message"`
	Attachment *struct {
		Prompt  json.RawMessage `json:"prompt"`
		Content json.RawMessage `json:"content"`
	} `json:"attachment"`
	ToolUseResult json.RawMessage `json:"toolUseResult"`
}

type deskBlock struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	ToolUseID string          `json:"tool_use_id"`
	Input     json.RawMessage `json:"input"`
}

func deskDecode(data []byte, v any) bool {
	err := json.Unmarshal(data, v)
	if err == nil {
		return true
	}
	var te *json.UnmarshalTypeError
	return errors.As(err, &te)
}

func deskRawString(raw json.RawMessage) (string, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '"' {
		return "", false
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return "", false
	}
	return s, true
}

func deskShort(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= n {
		return s
	}
	r := []rune(s)
	if len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

func deskTail2(p string) string {
	parts := strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == '\\' })
	if len(parts) > 2 {
		parts = parts[len(parts)-2:]
	}
	return strings.Join(parts, "/")
}

func deskMillis(ts string) int64 {
	if ts == "" {
		return 0
	}
	t, err := time.Parse(time.RFC3339, ts)
	if err != nil {
		return 0
	}
	return t.UnixMilli()
}

func deskInputString(input map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := input[k].(string); ok && s != "" {
			return s
		}
	}
	return ""
}

func deskDescribeTool(name string, input map[string]any) string {
	if name == "Bash" {
		return deskShort(deskInputString(input, "description", "command"), 70)
	}
	if p := deskInputString(input, "file_path"); p != "" {
		return deskTail2(p)
	}
	switch {
	case deskAgentTools[name]:
		return deskShort(deskInputString(input, "description", "prompt"), 70)
	case name == "Grep" || name == "Glob":
		return deskShort(deskInputString(input, "pattern"), 50)
	case name == "Skill":
		return deskShort(deskInputString(input, "skill"), 50)
	case name == "WebSearch":
		return deskShort(deskInputString(input, "query"), 60)
	}
	return ""
}

func (st *deskStats) addUsage(id, model string, u *deskRawUsage) {
	next := deskUsage{Model: model, In: u.InputTokens, Out: u.OutputTokens, CacheRead: u.CacheReadInputTokens}
	if u.OutputTokensDetails != nil {
		next.Thinking = u.OutputTokensDetails.ThinkingTokens
	}
	if u.CacheCreation != nil {
		next.CacheWrite1h = u.CacheCreation.Ephemeral1h
	}
	next.CacheWrite5m = max(0, u.CacheCreationInputTokens-next.CacheWrite1h)
	prev, seen := st.recent[id]
	if seen {
		next.Out = max(next.Out, prev.Out)
		next.Thinking = max(next.Thinking, prev.Thinking)
		if t := st.totals[prev.Model]; t != nil {
			t.add(prev, -1)
		}
	} else {
		slot := st.ringN % deskRecentIDs
		if st.ringN >= deskRecentIDs {
			delete(st.recent, st.ring[slot])
		}
		st.ring[slot] = id
		st.ringN++
	}
	st.recent[id] = next
	t := st.totals[model]
	if t == nil {
		t = &deskUsage{Model: model}
		st.totals[model] = t
	}
	t.add(next, 1)
}

func (st *deskStats) dropPending(id string) {
	for i := range st.pending {
		if st.pending[i].id == id {
			st.pending = append(st.pending[:i], st.pending[i+1:]...)
			return
		}
	}
}

func (st *deskStats) setPending(t deskTool) {
	for i := range st.pending {
		if st.pending[i].id == t.id {
			st.pending[i] = t
			return
		}
	}
	if len(st.pending) >= deskPendingCap {
		st.pending = append(st.pending[:0], st.pending[1:]...)
	}
	st.pending = append(st.pending, t)
}

func (st *deskStats) setBg(id, desc string) {
	for i := range st.bg {
		if st.bg[i].id == id {
			st.bg[i].desc = desc
			return
		}
	}
	if len(st.bg) >= deskPendingCap {
		st.bg = append(st.bg[:0], st.bg[1:]...)
	}
	st.bg = append(st.bg, deskBg{id: id, desc: desc})
}

func (st *deskStats) dropBg(id string) {
	for i := range st.bg {
		if st.bg[i].id == id {
			st.bg = append(st.bg[:i], st.bg[i+1:]...)
			return
		}
	}
}

func (st *deskStats) countPrompt() {
	st.prompts++
	if st.recap != nil {
		st.recap.Stale = true
	}
}

func (st *deskStats) handleLine(buf []byte, sub bool) {
	if len(buf) < 20 {
		return
	}
	wanted := false
	for _, w := range deskWant {
		if bytes.HasPrefix(buf, w) {
			wanted = true
			break
		}
	}
	if !wanted {
		return
	}
	var o deskLine
	if !deskDecode(buf, &o) {
		return
	}
	if sub && o.Type != "assistant" {
		return
	}
	if o.Cwd != "" && !o.IsSidechain {
		st.cwd = o.Cwd
	}
	switch o.Type {
	case "ai-title":
		st.title = o.AiTitle
	case "last-prompt":
		if s, ok := deskRawString(o.LastPrompt); ok {
			st.lastPrompt = deskShort(s, 400)
		}
	case "permission-mode":
		st.permMode = o.PermissionMode
	case "system":
		st.handleSystem(&o)
	case "assistant":
		st.handleAssistant(&o, sub)
	case "attachment":
		st.handleAttachment(&o)
	case "user":
		st.handleUser(&o)
	}
}

func (st *deskStats) handleSystem(o *deskLine) {
	isRecap := (o.CommandRun != nil && o.CommandRun.Command == "recap") || o.Subtype == "away_summary"
	if !isRecap {
		return
	}
	content, ok := deskRawString(o.Content)
	if !ok {
		return
	}
	text := strings.TrimSpace(deskStdoutTag.ReplaceAllString(content, ""))
	if text != "" {
		st.recap = &deskRecap{Text: deskShort(text, 600), At: deskMillis(o.Timestamp)}
	}
}

func (st *deskStats) handleAssistant(o *deskLine, sub bool) {
	m := o.Message
	if m == nil {
		m = &deskMessage{}
	}
	if u := m.Usage; u != nil && m.ID != "" && m.Model != "" && m.Model != "<synthetic>" {
		st.addUsage(m.ID, m.Model, u)
		if !sub && !o.IsSidechain {
			st.ctx = u.InputTokens + u.CacheReadInputTokens + u.CacheCreationInputTokens + u.OutputTokens
			st.ctxMax = max(st.ctxMax, st.ctx)
			st.model = m.Model
			st.requested = o.RequestedModel
			if st.requested == "" {
				st.requested = m.Model
			}
		}
	}
	if sub {
		return
	}
	if o.Effort != "" {
		st.effort = o.Effort
	}
	if o.GitBranch != "" {
		st.branch = o.GitBranch
	}
	if ts := deskMillis(o.Timestamp); ts != 0 {
		st.lastTs = ts
	}
	var blocks []deskBlock
	if len(m.Content) == 0 || !deskDecode(m.Content, &blocks) {
		return
	}
	for _, c := range blocks {
		if c.Type != "tool_use" {
			continue
		}
		st.tools[c.Name]++
		var input map[string]any
		if len(c.Input) > 0 {
			deskDecode(c.Input, &input)
		}
		tool := deskTool{id: c.ID, name: c.Name, desc: deskDescribeTool(c.Name, input)}
		st.setPending(tool)
		st.lastTool = &tool
		if deskAgentTools[c.Name] {
			st.agentsTotal++
		}
		if deskEditTools[c.Name] {
			if p := deskInputString(input, "file_path"); p != "" {
				if _, ok := st.touchedSet[p]; !ok {
					st.touchedSet[p] = struct{}{}
					st.touched = append(st.touched, p)
				}
			}
		}
	}
}

func (st *deskStats) handleAttachment(o *deskLine) {
	if o.Attachment == nil {
		return
	}
	note, ok := deskRawString(o.Attachment.Prompt)
	if !ok || note == "" {
		note, ok = deskRawString(o.Attachment.Content)
	}
	if !ok || !strings.Contains(note, "<task-notification>") {
		return
	}
	if id := deskTaskID.FindStringSubmatch(note); id != nil && strings.Contains(note, "<status>") {
		st.dropBg(id[1])
	}
}

func (st *deskStats) handleUser(o *deskLine) {
	if ts := deskMillis(o.Timestamp); ts != 0 {
		st.lastTs = ts
	}
	if raw := bytes.TrimSpace(o.ToolUseResult); len(raw) > 0 && raw[0] == '{' {
		var launched struct {
			Status      string `json:"status"`
			AgentID     string `json:"agentId"`
			Description string `json:"description"`
		}
		if deskDecode(raw, &launched) && launched.Status == "async_launched" && launched.AgentID != "" {
			desc := launched.Description
			if desc == "" {
				desc = "subagent"
			}
			st.setBg(launched.AgentID, desc)
		}
	}
	if o.Message == nil {
		return
	}
	content := bytes.TrimSpace(o.Message.Content)
	if len(content) == 0 {
		return
	}
	if content[0] == '[' {
		var blocks []deskBlock
		deskDecode(content, &blocks)
		isResult := false
		for _, x := range blocks {
			if x.Type == "tool_result" {
				st.dropPending(x.ToolUseID)
				isResult = true
			}
		}
		if !isResult && !o.IsMeta {
			st.countPrompt()
		}
		return
	}
	if s, ok := deskRawString(content); ok && !o.IsMeta && !strings.HasPrefix(s, "<") {
		st.countPrompt()
	}
}

func (st *deskStats) read(file string, sub bool) {
	info, err := os.Stat(file)
	if err != nil {
		return
	}
	size := info.Size()
	if size < st.offset {
		used := st.used
		*st = *newDeskStats()
		st.used = used
	}
	if size == st.offset {
		return
	}
	f, err := os.Open(file)
	if err != nil {
		return
	}
	defer f.Close()
	buf := make([]byte, min(size-st.offset, 1<<20))
	pos := st.offset
	rest := st.rest
	for pos < size {
		n, err := f.ReadAt(buf[:min(int64(len(buf)), size-pos)], pos)
		if n <= 0 {
			break
		}
		pos += int64(n)
		chunk := buf[:n]
		for {
			i := bytes.IndexByte(chunk, '\n')
			if i < 0 {
				break
			}
			piece := chunk[:i]
			if rest != nil {
				piece = append(rest, piece...)
				rest = nil
			}
			st.handleLine(piece, sub)
			chunk = chunk[i+1:]
		}
		if len(chunk) > 0 {
			rest = append(rest, chunk...)
		}
		if err != nil {
			break
		}
	}
	st.offset = pos
	st.rest = rest
}
