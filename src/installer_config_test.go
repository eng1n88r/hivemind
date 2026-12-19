package main

import (
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"testing"
)

type installBox struct {
	t       *testing.T
	srv     *httptest.Server
	home    string
	toolbox string
	sysDir  string
}

func newInstallBox(t *testing.T, srv *httptest.Server) *installBox {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("needs sh")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	b := &installBox{t: t, srv: srv, home: filepath.Join(root, "home"),
		toolbox: filepath.Join(root, "toolbox"), sysDir: filepath.Join(root, "sys")}
	for _, d := range []string{b.home, b.toolbox, b.sysDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, tool := range []string{"mkdir", "mv"} {
		path, err := exec.LookPath(tool)
		if err != nil {
			t.Skipf("%s not available", tool)
		}
		if err := os.Symlink(path, filepath.Join(b.toolbox, tool)); err != nil {
			t.Fatal(err)
		}
	}
	return b
}

func (b *installBox) fake(dir, name string) string {
	b.t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		b.t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		b.t.Fatal(err)
	}
	return path
}

func (b *installBox) configPath() string {
	return filepath.Join(b.home, ".config", "hivemind", "config")
}

func (b *installBox) writeConfig(content string) {
	b.t.Helper()
	if err := os.MkdirAll(filepath.Dir(b.configPath()), 0o755); err != nil {
		b.t.Fatal(err)
	}
	if err := os.WriteFile(b.configPath(), []byte(content), 0o600); err != nil {
		b.t.Fatal(err)
	}
}

func (b *installBox) config() string {
	b.t.Helper()
	data, err := os.ReadFile(b.configPath())
	if err != nil {
		b.t.Fatal(err)
	}
	return string(data)
}

func testShell() string {
	if sh := os.Getenv("HIVEMIND_TEST_SH"); sh != "" {
		return sh
	}
	return "/bin/sh"
}

type installRun struct {
	out   string
	vars  map[string]string
	lines []string
}

func (r installRun) has(line string) bool {
	for _, l := range r.lines {
		if l == line {
			return true
		}
	}
	return false
}

func (r installRun) value(key string) (string, int) {
	val, n := "", 0
	for _, l := range r.lines {
		if strings.HasPrefix(l, key+"=") {
			val = strings.TrimPrefix(l, key+"=")
			n++
		}
	}
	return val, n
}

func installScriptParts(t *testing.T, body string) (prelude, block string) {
	t.Helper()
	start := strings.Index(body, "\nURL=")
	end := strings.Index(body, "\nos=$(uname")
	from := strings.Index(body, "# --- 2. tools and config")
	to := strings.Index(body, "# --- 3. service")
	if start < 0 || end < start || from < end || to < from {
		t.Fatal("install.sh layout changed: prelude or tools-and-config section not found")
	}
	return body[start:end], body[from:to]
}

func (b *installBox) run(query string, pathDirs ...string) installRun {
	b.t.Helper()
	code, body := get(b.t, b.srv.URL+"/install.sh?token=testtoken&name=box"+query, nil)
	if code != 200 {
		b.t.Fatalf("install.sh: %d", code)
	}
	prelude, block := installScriptParts(b.t, body)
	script := "set -eu\n" + prelude + "\nSYSTEM_BIN_DIRS='" + b.sysDir + "'\n" + block +
		"\nprintf 'VAR claude=%s\\nVAR herdr=%s\\nVAR git=%s\\nVAR extra=%s\\nVAR carried=%s\\nVAR other=%s\\n'" +
		" \"$claude_note\" \"$herdr_note\" \"$git_note\" \"$extra_path\" \"$carried\" \"$other_lines\"\n"
	cmd := exec.Command(testShell(), "-c", script)
	cmd.Dir = b.home
	cmd.Env = []string{"HOME=" + b.home, "PATH=" + strings.Join(append(pathDirs, b.toolbox), ":")}
	out, err := cmd.CombinedOutput()
	if err != nil {
		b.t.Fatalf("tools-and-config section failed: %v\n%s", err, out)
	}
	r := installRun{out: string(out), vars: map[string]string{}}
	for _, l := range strings.Split(r.out, "\n") {
		if kv, ok := strings.CutPrefix(l, "VAR "); ok {
			k, v, _ := strings.Cut(kv, "=")
			r.vars[k] = v
		}
	}
	r.lines = strings.Split(strings.TrimRight(b.config(), "\n"), "\n")
	if strings.Contains(r.out, "testtoken") {
		b.t.Errorf("installer output contains the token:\n%s", r.out)
	}
	if _, err := os.Stat(b.configPath() + ".new"); err == nil {
		b.t.Error("temporary config file left behind")
	}
	if st, err := os.Stat(b.configPath()); err != nil || st.Mode().Perm() != 0o600 {
		b.t.Errorf("config mode: %v, want 0600", st.Mode().Perm())
	}
	return r
}

func TestInstallShFindsToolsOnPath(t *testing.T) {
	_, srv, _ := newTestServer(t)
	b := newInstallBox(t, srv)
	bin := filepath.Join(b.home, "tools")
	claude, herdr, git := b.fake(bin, "claude"), b.fake(bin, "herdr"), b.fake(bin, "git")

	r := b.run("&modules=desks", bin)
	for _, want := range []string{
		"HIVEMIND_CLAUDE_BIN=" + claude, "HIVEMIND_HERDR_BIN=" + herdr, "HIVEMIND_PATH=" + bin, "HIVEMIND_MODULES=desks",
	} {
		if !r.has(want) {
			t.Errorf("config missing %q:\n%s", want, strings.Join(r.lines, "\n"))
		}
	}
	if r.vars["git"] != git {
		t.Errorf("git = %q, want %q", r.vars["git"], git)
	}
	if strings.Contains(r.out, "note:") {
		t.Errorf("a note was printed although every tool was found:\n%s", r.out)
	}
}

func TestInstallShFindsToolsOffPath(t *testing.T) {
	_, srv, _ := newTestServer(t)
	b := newInstallBox(t, srv)
	herdr := b.fake(filepath.Join(b.home, ".local", "bin"), "herdr")
	claude := b.fake(filepath.Join(b.home, ".npm-global", "bin"), "claude")
	git := b.fake(b.sysDir, "git")
	b.fake(filepath.Join(b.home, ".cargo", "bin"), "herdr")

	r := b.run("&modules=desks")
	if !r.has("HIVEMIND_CLAUDE_BIN="+claude) || !r.has("HIVEMIND_HERDR_BIN="+herdr) {
		t.Errorf("tools under the home directory not found:\n%s", strings.Join(r.lines, "\n"))
	}
	wantPath := strings.Join([]string{filepath.Dir(claude), filepath.Dir(herdr), filepath.Dir(git)}, ":")
	if got, n := r.value("HIVEMIND_PATH"); got != wantPath || n != 1 {
		t.Errorf("HIVEMIND_PATH = %q (%d lines), want %q", got, n, wantPath)
	}

	other := b.fake(filepath.Join(b.home, "elsewhere"), "herdr")
	r = b.run("&modules=desks", filepath.Dir(other))
	if !r.has("HIVEMIND_HERDR_BIN=" + herdr) {
		t.Errorf("a working configured herdr was replaced by one found on PATH:\n%s", strings.Join(r.lines, "\n"))
	}
}

func TestInstallShToolsNotFound(t *testing.T) {
	_, srv, _ := newTestServer(t)
	b := newInstallBox(t, srv)

	r := b.run("")
	for _, key := range []string{"HIVEMIND_CLAUDE_BIN", "HIVEMIND_HERDR_BIN", "HIVEMIND_PATH", "HIVEMIND_MODULES"} {
		if _, n := r.value(key); n != 0 {
			t.Errorf("%s written although nothing was found or asked for", key)
		}
	}
	for _, tool := range []string{"claude", "herdr", "git"} {
		if r.vars[tool] != "not found" {
			t.Errorf("%s note = %q, want not found", tool, r.vars[tool])
		}
	}
	if strings.Contains(r.out, "note:") {
		t.Errorf("desks notes printed without the desks module:\n%s", r.out)
	}

	r = b.run("&modules=other,desks")
	if !strings.Contains(r.out, "herdr was not found") || !strings.Contains(r.out, "git was not found") {
		t.Errorf("desks module without herdr and git must say what is affected:\n%s", r.out)
	}

	spaced := b.fake(filepath.Join(b.home, "my tools"), "herdr")
	r = b.run("", filepath.Dir(spaced))
	if _, n := r.value("HIVEMIND_HERDR_BIN"); n != 0 || !strings.Contains(r.vars["herdr"], "not written") {
		t.Errorf("a path the config cannot hold was written or not reported: %q", r.vars["herdr"])
	}
}

func TestInstallShKeepsExistingSettings(t *testing.T) {
	_, srv, _ := newTestServer(t)
	b := newInstallBox(t, srv)
	b.writeConfig(strings.Join([]string{
		"# machine notes",
		"HIVEMIND_URL=http://old.invalid:1",
		"HIVEMIND_TOKEN=oldtoken",
		"HIVEMIND_AGENT_NAME=oldname",
		"HIVEMIND_ACCOUNT=work",
		"HIVEMIND_TAGS=old,tags",
		"HIVEMIND_ACCEPT_ACCOUNTS=work",
		"HIVEMIND_MODULES=desks",
		"HIVEMIND_WORKDIR=/srv/work",
		"",
		"export HIVEMIND_IP=10.0.0.9",
		"HIVEMIND_MAX_PARALLEL=3",
		"OTHER_TOOL_KEY=abc=def",
		"HIVEMIND_AUTOUPDATE=0",
		"HIVEMIND_ALLOW_DANGEROUS=1",
		"HIVEMIND_CLAUDE_CONFIG_DIR=/srv/claude",
		"HIVEMIND_RUNNERS=shell",
		"HIVEMIND_DOTFILES_REPO=git@example.com:me/dotfiles.git",
	}, "\n") + "\n")

	r := b.run("&tags=new")
	want := []string{
		"HIVEMIND_URL=" + srv.URL,
		"HIVEMIND_TOKEN=testtoken",
		"HIVEMIND_AGENT_NAME=box",
		"HIVEMIND_TAGS=new",
		"HIVEMIND_DOTFILES_REPO=git@example.com:me/dotfiles.git",
		"# machine notes",
		"HIVEMIND_WORKDIR=/srv/work",
		"export HIVEMIND_IP=10.0.0.9",
		"HIVEMIND_MAX_PARALLEL=3",
		"OTHER_TOOL_KEY=abc=def",
		"HIVEMIND_AUTOUPDATE=0",
		"HIVEMIND_ALLOW_DANGEROUS=1",
		"HIVEMIND_CLAUDE_CONFIG_DIR=/srv/claude",
		"HIVEMIND_RUNNERS=shell",
	}
	if got := strings.Join(r.lines, "\n"); got != strings.Join(want, "\n") {
		t.Errorf("config after reinstall:\n%s\n\nwant:\n%s", got, strings.Join(want, "\n"))
	}
	wantCarried := "HIVEMIND_WORKDIR HIVEMIND_IP HIVEMIND_MAX_PARALLEL OTHER_TOOL_KEY HIVEMIND_AUTOUPDATE HIVEMIND_ALLOW_DANGEROUS HIVEMIND_CLAUDE_CONFIG_DIR HIVEMIND_RUNNERS"
	if r.vars["carried"] != wantCarried || r.vars["other"] != "1" {
		t.Errorf("carried = %q other = %q", r.vars["carried"], r.vars["other"])
	}
	if strings.Contains(r.out, "oldtoken") || strings.Contains(r.out, "/srv/work") {
		t.Errorf("installer output shows config values:\n%s", r.out)
	}

	first := b.config()
	b.run("&tags=new")
	if second := b.config(); second != first {
		t.Errorf("second run changed the config:\n%s\n\nfirst:\n%s", second, first)
	}

	parsed := parseConfigFile([]byte(first))
	if parsed["HIVEMIND_WORKDIR"] != "/srv/work" || parsed["HIVEMIND_TAGS"] != "new" || parsed["HIVEMIND_MODULES"] != "" {
		t.Errorf("agent's reading of the config: %v", parsed)
	}
}

func TestInstallShServerDotfilesRepoWins(t *testing.T) {
	_, srv := newTestServerWith(t, func(cfg *ServerConfig) { cfg.DotfilesRepo = "git@example.com:hive/dotfiles.git" })
	b := newInstallBox(t, srv)
	b.writeConfig("HIVEMIND_DOTFILES_REPO=git@example.com:me/dotfiles.git\nHIVEMIND_WORKDIR=/srv/work\n")
	r := b.run("")
	if got, n := r.value("HIVEMIND_DOTFILES_REPO"); got != "git@example.com:hive/dotfiles.git" || n != 1 {
		t.Errorf("HIVEMIND_DOTFILES_REPO = %q (%d lines)", got, n)
	}
	if !r.has("HIVEMIND_WORKDIR=/srv/work") {
		t.Error("unrelated setting lost")
	}
}

func TestInstallShToolPathRules(t *testing.T) {
	_, srv, _ := newTestServer(t)
	b := newInstallBox(t, srv)
	custom := b.fake(filepath.Join(b.home, "custom"), "herdr-wrapper")
	pathBin := filepath.Join(b.home, "tools")
	b.fake(pathBin, "herdr")
	claude := b.fake(pathBin, "claude")
	gone := filepath.Join(b.home, "gone", "claude")
	b.writeConfig("HIVEMIND_HERDR_BIN=" + custom + "\nHIVEMIND_CLAUDE_BIN=" + gone + "\n")

	r := b.run("", pathBin)
	if got, n := r.value("HIVEMIND_HERDR_BIN"); got != custom || n != 1 {
		t.Errorf("a configured herdr that still exists must be kept: %q (%d lines)", got, n)
	}
	if got, n := r.value("HIVEMIND_CLAUDE_BIN"); got != claude || n != 1 {
		t.Errorf("a configured claude that is gone must be replaced by the one found: %q (%d lines)", got, n)
	}
	if !strings.Contains(r.vars["herdr"], "kept") {
		t.Errorf("herdr note = %q", r.vars["herdr"])
	}

	b.writeConfig("HIVEMIND_CLAUDE_BIN=" + gone + "\nHIVEMIND_HERDR_BIN=herdr\n")
	r = b.run("")
	if _, n := r.value("HIVEMIND_CLAUDE_BIN"); n != 0 || !strings.Contains(r.vars["claude"], "no longer exists") {
		t.Errorf("a stale claude path with nothing found must be dropped and reported: %q", r.vars["claude"])
	}
	if _, n := r.value("HIVEMIND_HERDR_BIN"); n != 0 {
		t.Error("a bare tool name that does not resolve must not be kept")
	}

	b.writeConfig("HIVEMIND_HERDR_BIN=herdr\n")
	r = b.run("", pathBin)
	if got, _ := r.value("HIVEMIND_HERDR_BIN"); got != "herdr" {
		t.Errorf("a bare tool name that resolves on PATH must be kept as written: %q", got)
	}
}

func TestInstallShBarePathReinstallKeepsTools(t *testing.T) {
	_, srv, _ := newTestServer(t)
	b := newInstallBox(t, srv)
	odd := filepath.Join(b.home, "opt", "odd", "bin")
	herdr, claude, git := b.fake(odd, "herdr"), b.fake(odd, "claude"), b.fake(filepath.Join(b.home, "opt", "git", "bin"), "git")
	b.writeConfig("HIVEMIND_WORKDIR=/srv/work\n")

	full := b.run("&modules=desks&tags=linux", odd, filepath.Dir(git))
	first := b.config()
	if !full.has("HIVEMIND_HERDR_BIN="+herdr) || !full.has("HIVEMIND_CLAUDE_BIN="+claude) ||
		!full.has("HIVEMIND_PATH="+odd+":"+filepath.Dir(git)) {
		t.Fatalf("first install:\n%s", first)
	}

	bare := b.run("&modules=desks&tags=linux&upgrade=1")
	if second := b.config(); second != first {
		t.Errorf("a reinstall with a bare PATH changed the config:\n%s\n\nbefore:\n%s", second, first)
	}
	if bare.vars["git"] != git {
		t.Errorf("git on the bare PATH = %q, want %q (found through the saved HIVEMIND_PATH)", bare.vars["git"], git)
	}
	if strings.Contains(bare.out, "note:") {
		t.Errorf("bare-PATH reinstall reported missing tools:\n%s", bare.out)
	}

	for i := 0; i < 2; i++ {
		b.run("&modules=desks&tags=linux", odd, filepath.Dir(git))
	}
	if again := b.config(); again != first {
		t.Errorf("repeated installs changed the config:\n%s", again)
	}
	seen := map[string]int{}
	for _, l := range strings.Split(strings.TrimSpace(first), "\n") {
		k, _, _ := strings.Cut(l, "=")
		seen[k]++
	}
	for k, n := range seen {
		if n != 1 {
			t.Errorf("%s appears %d times", k, n)
		}
	}

	if err := os.Remove(herdr); err != nil {
		t.Fatal(err)
	}
	r := b.run("&modules=desks&tags=linux&upgrade=1")
	if _, n := r.value("HIVEMIND_HERDR_BIN"); n != 0 || !strings.Contains(r.out, "herdr was not found") {
		t.Errorf("a removed herdr must be dropped and reported:\n%s", r.out)
	}
	if !r.has("HIVEMIND_CLAUDE_BIN="+claude) || !r.has("HIVEMIND_WORKDIR=/srv/work") {
		t.Errorf("unrelated settings lost:\n%s", b.config())
	}
}

func TestInstallShIsValidShell(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs sh")
	}
	_, srv, _ := newTestServer(t)
	for _, query := range []string{"", "&modules=desks&tags=a,b&account=work&accept=work", "&upgrade=1", "&uninstall=1"} {
		_, body := get(t, srv.URL+"/install.sh?token=testtoken&name=box"+query, nil)
		cmd := exec.Command(testShell(), "-n")
		cmd.Stdin = strings.NewReader(body)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("sh -n with %q: %v\n%s", query, err, out)
		}
	}
	_, body := get(t, srv.URL+"/install.sh?token=testtoken&name=box", nil)
	for _, want := range []string{
		`Environment="PATH=${extra_path:+$extra_path:}/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"`,
		`export PATH="${extra_path:+$extra_path:}/usr/local/bin:/opt/homebrew/bin:\$HOME/.local/bin:\$PATH"`,
		`summary "yes"`, `summary "not visible yet"`, `summary "not checked`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("install.sh missing %q", want)
		}
	}
}

func TestInstallShSummary(t *testing.T) {
	_, srv, _ := newTestServer(t)
	b := newInstallBox(t, srv)
	bin := filepath.Join(b.home, "tools")
	herdr := b.fake(bin, "herdr")
	hivemind := filepath.Join(bin, "hivemind")
	if err := os.WriteFile(hivemind, []byte("#!/bin/sh\necho 'hivemind v9.9.9'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	b.writeConfig("HIVEMIND_WORKDIR=/srv/work\n# note\n")

	_, body := get(t, srv.URL+"/install.sh?token=testtoken&name=box&modules=desks&upgrade=1", nil)
	prelude, block := installScriptParts(t, body)
	from := strings.Index(body, "# --- 5. verify and summary")
	if from < 0 {
		t.Fatal("summary section not found")
	}
	script := "set -eu\n" + prelude + "\nSYSTEM_BIN_DIRS='" + b.sysDir + "'\n" + block +
		"\nbin_dir='" + bin + "'\nservice_note='systemd hivemind-agent (unit refreshed)'\n" + body[from:]
	cmd := exec.Command(testShell(), "-c", script)
	cmd.Dir = b.home
	cmd.Env = []string{"HOME=" + b.home, "PATH=" + bin + ":" + b.toolbox}
	raw, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("summary: %v\n%s", err, raw)
	}
	out := string(raw)
	for _, want := range []string{
		"  binary      " + hivemind + " (v9.9.9)",
		"  service     systemd hivemind-agent (unit refreshed)",
		"  claude      not found",
		"  herdr       " + herdr,
		"  git         not found",
		"  modules     desks",
		"  kept        HIVEMIND_WORKDIR (+1 other line(s))",
		"  registered  not checked (the agent restarts itself now)",
		"git was not found - the desks module will not show repository state",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("summary missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "testtoken") || strings.Contains(out, "/srv/work") {
		t.Errorf("summary shows the token or a config value:\n%s", out)
	}
}

func scriptList(t *testing.T, script, pattern string) []string {
	t.Helper()
	m := regexp.MustCompile(pattern).FindStringSubmatch(script)
	if m == nil {
		t.Fatalf("pattern %q not found", pattern)
	}
	keys := regexp.MustCompile(`HIVEMIND_[A-Z_]+`).FindAllString(m[1], -1)
	sort.Strings(keys)
	return keys
}

func TestInstallScriptsAgreeOnConfigRules(t *testing.T) {
	shOwned := scriptList(t, installSh, `(?m)^OWNED_KEYS="([^"]+)"`)
	psOwned := scriptList(t, installPs1, `(?s)\$OwnedKeys = @\((.*?)\)`)
	shTools := scriptList(t, installSh, `(?m)^TOOL_KEYS="([^"]+)"`)
	psTools := scriptList(t, installPs1, `(?s)\$ToolKeys = @\((.*?)\)`)
	if strings.Join(shOwned, " ") != strings.Join(psOwned, " ") || len(shOwned) != 7 {
		t.Errorf("owned keys differ:\n sh  %v\n ps1 %v", shOwned, psOwned)
	}
	if strings.Join(shTools, " ") != strings.Join(psTools, " ") || len(shTools) != 3 {
		t.Errorf("tool keys differ:\n sh  %v\n ps1 %v", shTools, psTools)
	}

	for _, want := range []string{
		`"HIVEMIND_CLAUDE_BIN=$($Claude.Value)"`, `"HIVEMIND_HERDR_BIN=$($Herdr.Value)"`, `"HIVEMIND_PATH=$($ExtraDirs -join ';')"`,
		`$Managed = $OwnedKeys + $ToolKeys + @("HIVEMIND_DOTFILES_REPO")`,
		`".local\bin"`, `"npm"`, `"scoop\shims"`, `"Microsoft\WinGet\Links"`, `"Programs"`,
		`Write-Summary "yes"`, `Write-Summary "not visible yet"`, `Write-Summary "not checked`,
	} {
		if !strings.Contains(installPs1, want) {
			t.Errorf("install.ps1 missing %q", want)
		}
	}
	for _, shared := range []string{
		"herdr was not found - the desks module shows sessions, but prompt actions (answer, recap) will not work",
		"git was not found - the desks module will not show repository state",
		"(kept from the existing config)", "no longer exists)",
		"  binary      ", "  service     ", "  claude      ", "  herdr       ", "  git         ", "  modules     ", "  kept        ", "  registered  ",
	} {
		if !strings.Contains(installSh, shared) || !strings.Contains(installPs1, shared) {
			t.Errorf("both scripts must print %q", shared)
		}
	}
	for _, pair := range [][2]string{{"{", "}"}, {"(", ")"}, {"[", "]"}} {
		if a, b := strings.Count(installPs1, pair[0]), strings.Count(installPs1, pair[1]); a != b {
			t.Errorf("install.ps1 has %d %q and %d %q", a, pair[0], b, pair[1])
		}
	}
	for _, script := range []string{installSh, installPs1} {
		if strings.Contains(script, "Write-Host \"==> config: $Token") || strings.Contains(script, "echo \"$TOKEN\"") {
			t.Error("a script prints the token")
		}
	}
}

func TestExtendPath(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	missing := filepath.Join(a, "missing")
	sep := string(os.PathListSeparator)

	got, changed := extendPath(a, b+sep+missing+sep+a+sep+"relative"+sep+b)
	if !changed || got != a+sep+b {
		t.Errorf("extendPath = %q (%v), want %q", got, changed, a+sep+b)
	}
	if got, changed := extendPath(a+sep+b, b); changed || got != a+sep+b {
		t.Errorf("a directory already on PATH was added again: %q", got)
	}
	if got, changed := extendPath(a, ""); changed || got != a {
		t.Errorf("empty HIVEMIND_PATH changed PATH: %q", got)
	}
	if got, changed := extendPath("", b); !changed || got != b {
		t.Errorf("empty PATH: %q", got)
	}
}
