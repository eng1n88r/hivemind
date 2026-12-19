package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	deskAheadBehind = regexp.MustCompile(`\+(\d+) -(\d+)`)
	deskInsertions  = regexp.MustCompile(`(\d+) insertion`)
	deskDeletions   = regexp.MustCompile(`(\d+) deletion`)
)

type deskFile struct {
	St     string `json:"st"`
	Staged bool   `json:"staged"`
	Path   string `json:"path"`
}

type deskCommit struct {
	Hash    string `json:"hash"`
	Subject string `json:"subject"`
}

type deskLastCommit struct {
	Hash    string `json:"hash"`
	Subject string `json:"subject"`
	At      int64  `json:"at"`
}

type deskGit struct {
	root       string
	branch     string
	upstream   string
	ahead      int
	behind     int
	staged     int
	untracked  int
	add        int
	del        int
	files      []deskFile
	unpushed   []deskCommit
	lastCommit *deskLastCommit
}

var deskGitFilterKey = regexp.MustCompile(`^filter\.(.+)\.[a-z]+$`)

func deskGitBase() []string {
	return []string{
		"--no-pager",
		"-c", "core.fsmonitor=",
		"-c", "core.hooksPath=" + os.DevNull,
		"-c", "core.pager=cat",
		"-c", "log.showSignature=false",
		"-c", "status.submoduleSummary=false",
		"-c", "credential.helper=",
		"-c", "protocol.allow=never",
		"-c", "safe.bareRepository=explicit",
	}
}

func deskGitEnv() []string {
	drop := map[string]bool{"GIT_EXTERNAL_DIFF": true, "GIT_DIR": true, "GIT_WORK_TREE": true, "GIT_INDEX_FILE": true, "GIT_CONFIG_PARAMETERS": true, "GIT_CONFIG_COUNT": true}
	env := make([]string, 0, len(os.Environ())+6)
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if !drop[strings.ToUpper(name)] {
			env = append(env, kv)
		}
	}
	return append(env,
		"GIT_OPTIONAL_LOCKS=0",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_NO_LAZY_FETCH=1",
		"GIT_ALLOW_PROTOCOL=",
		"GIT_PAGER=cat",
		"GIT_ASKPASS=",
		"SSH_ASKPASS=",
	)
}

func deskGitRun(ctx context.Context, dir string, overrides []string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	full := append(deskGitBase(), overrides...)
	full = append(full, "-C", dir)
	cmd := exec.CommandContext(ctx, "git", append(full, args...)...)
	cmd.Env = deskGitEnv()
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	return string(out), err
}

func deskGitFilterOverrides(ctx context.Context, root string) ([]string, bool) {
	out, err := deskGitRun(ctx, root, nil, "config", "--includes", "-z", "--name-only", "--get-regexp", `^filter\..*\.(clean|smudge|process|required)$`)
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 {
			return nil, true
		}
		return nil, false
	}
	seen := map[string]bool{}
	var overrides []string
	for _, key := range strings.Split(out, "\x00") {
		if key == "" {
			continue
		}
		m := deskGitFilterKey.FindStringSubmatch(key)
		if m == nil || strings.Contains(m[1], "=") || deskHasControl(m[1]) {
			return nil, false
		}
		if seen[m[1]] {
			continue
		}
		seen[m[1]] = true
		overrides = append(overrides,
			"-c", "filter."+m[1]+".clean=",
			"-c", "filter."+m[1]+".smudge=",
			"-c", "filter."+m[1]+".process=",
			"-c", "filter."+m[1]+".required=false",
		)
	}
	return overrides, true
}

func deskParseStatus(g *deskGit, out string) {
	for _, line := range strings.Split(out, "\n") {
		switch {
		case line == "":
		case strings.HasPrefix(line, "# branch.head "):
			g.branch = line[14:]
		case strings.HasPrefix(line, "# branch.upstream "):
			g.upstream = line[18:]
		case strings.HasPrefix(line, "# branch.ab "):
			if m := deskAheadBehind.FindStringSubmatch(line); m != nil {
				g.ahead, _ = strconv.Atoi(m[1])
				g.behind, _ = strconv.Atoi(m[2])
			}
		case line[0] == '?':
			g.untracked++
			if len(line) > 2 {
				g.files = append(g.files, deskFile{St: "?", Path: line[2:]})
			}
		case line[0] == '1' || line[0] == '2' || line[0] == 'u':
			skip := map[byte]int{'1': 8, '2': 9, 'u': 10}[line[0]]
			f := strings.Split(line, " ")
			if len(f) <= skip || len(f[1]) < 2 {
				continue
			}
			xy := f[1]
			p, _, _ := strings.Cut(strings.Join(f[skip:], " "), "\t")
			if xy[0] != '.' {
				g.staged++
			}
			st := string(xy[0])
			if line[0] == 'u' {
				st = "U"
			} else if xy[1] != '.' {
				st = string(xy[1])
			}
			g.files = append(g.files, deskFile{St: st, Staged: xy[0] != '.' && xy[1] == '.', Path: p})
		}
	}
}

func deskLoadGit(ctx context.Context, cwd string) *deskGit {
	out, err := deskGitRun(ctx, cwd, nil, "rev-parse", "--show-toplevel")
	root := strings.TrimSpace(out)
	if err != nil || root == "" {
		return nil
	}
	safe, ok := deskGitFilterOverrides(ctx, root)
	if !ok {
		return nil
	}
	g := &deskGit{root: root, files: []deskFile{}, unpushed: []deskCommit{}}
	status, _ := deskGitRun(ctx, root, safe, "status", "--porcelain=v2", "--branch", "--ignore-submodules=all")
	deskParseStatus(g, status)
	shortstat, _ := deskGitRun(ctx, root, safe, "diff", "--no-ext-diff", "--no-textconv", "--no-color", "--ignore-submodules=all", "--shortstat", "HEAD")
	if m := deskInsertions.FindStringSubmatch(shortstat); m != nil {
		g.add, _ = strconv.Atoi(m[1])
	}
	if m := deskDeletions.FindStringSubmatch(shortstat); m != nil {
		g.del, _ = strconv.Atoi(m[1])
	}
	last, _ := deskGitRun(ctx, root, safe, "log", "--no-show-signature", "-1", "--format=%h%x09%s%x09%ct")
	if last = strings.TrimSpace(last); last != "" {
		lc := &deskLastCommit{Hash: last}
		if i := strings.IndexByte(last, '\t'); i >= 0 {
			lc.Hash = last[:i]
			lc.Subject = last[i+1:]
			if j := strings.LastIndexByte(lc.Subject, '\t'); j >= 0 {
				if secs, err := strconv.ParseInt(lc.Subject[j+1:], 10, 64); err == nil {
					lc.At = secs * 1000
				}
				lc.Subject = lc.Subject[:j]
			}
		}
		g.lastCommit = lc
	}
	if g.upstream != "" {
		log, _ := deskGitRun(ctx, root, safe, "log", "--no-show-signature", "--format=%h%x09%s", "-n", "30", "@{upstream}..HEAD")
		for _, l := range strings.Split(log, "\n") {
			if l == "" {
				continue
			}
			hash, subject, _ := strings.Cut(l, "\t")
			g.unpushed = append(g.unpushed, deskCommit{Hash: hash, Subject: subject})
		}
	}
	return g
}

type deskPane struct {
	agent       string
	session     string
	title       string
	cwd         string
	status      string
	paneID      string
	workspaceID string
}

func deskLoose(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if s, ok := deskRawString(raw); ok {
		return s
	}
	if string(raw) == "null" {
		return ""
	}
	return string(raw)
}

func deskListPanes(ctx context.Context, bin string) ([]deskPane, bool) {
	path, ok := deskFindBin(bin)
	if !ok {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "agent", "list")
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil {
		return nil, false
	}
	var resp struct {
		Result struct {
			Agents []struct {
				Agent        string `json:"agent"`
				AgentSession *struct {
					Value string `json:"value"`
				} `json:"agent_session"`
				Title       string          `json:"terminal_title_stripped"`
				Cwd         string          `json:"cwd"`
				Status      string          `json:"agent_status"`
				PaneID      json.RawMessage `json:"pane_id"`
				WorkspaceID json.RawMessage `json:"workspace_id"`
			} `json:"agents"`
		} `json:"result"`
	}
	if !deskDecode(out, &resp) {
		return nil, false
	}
	var panes []deskPane
	for _, a := range resp.Result.Agents {
		if a.Agent != "claude" {
			continue
		}
		p := deskPane{agent: a.Agent, title: a.Title, cwd: a.Cwd, status: a.Status, paneID: deskLoose(a.PaneID), workspaceID: deskLoose(a.WorkspaceID)}
		if a.AgentSession != nil {
			p.session = a.AgentSession.Value
		}
		panes = append(panes, p)
	}
	return panes, true
}

func deskPaneFor(reg *deskReg, title string, panes []deskPane) *deskPane {
	for i := range panes {
		if panes[i].session != "" && panes[i].session == reg.SessionID {
			return &panes[i]
		}
	}
	if p := deskPaneByTitle(reg.Name, reg.Cwd, panes); p != nil {
		return p
	}
	return deskPaneByTitle(title, reg.Cwd, panes)
}

func deskPaneAmong(reg *deskReg, title string, panes []deskPane, regs []deskReg) *deskPane {
	if p := deskPaneFor(reg, title, panes); p != nil {
		return p
	}
	sessions := 0
	for i := range regs {
		if regs[i].Cwd == reg.Cwd {
			sessions++
		}
	}
	if sessions != 1 {
		return nil
	}
	var found *deskPane
	for i := range panes {
		if panes[i].session == "" && panes[i].cwd == reg.Cwd {
			if found != nil {
				return nil
			}
			found = &panes[i]
		}
	}
	return found
}

func deskPaneByTitle(title, cwd string, panes []deskPane) *deskPane {
	if title == "" {
		return nil
	}
	var found *deskPane
	for i := range panes {
		if panes[i].session == "" && panes[i].title == title && panes[i].cwd == cwd {
			if found != nil {
				return nil
			}
			found = &panes[i]
		}
	}
	return found
}

func deskFindBin(bin string) (string, bool) {
	if path, err := exec.LookPath(bin); err == nil {
		return path, true
	}
	if strings.ContainsAny(bin, `/\`) {
		return "", false
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", false
	}
	for _, dir := range []string{".local/bin", "bin", ".cargo/bin"} {
		path := filepath.Join(home, dir, bin)
		if st, err := os.Stat(path); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return path, true
		}
	}
	return "", false
}

func deskHerdr(ctx context.Context, bin string, args ...string) (string, error) {
	if path, ok := deskFindBin(bin); ok {
		bin = path
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.WaitDelay = time.Second
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", errors.New(deskShort(msg, 160))
	}
	return string(out), nil
}
