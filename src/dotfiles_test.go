package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestParseProfiles(t *testing.T) {
	got := parseProfiles(`
# comment
[laptop]
/.bashrc
/.config/

[server]
/.bashrc
/.ssh/config

[profile-for-tags]
mac = laptop

[profile-detect]
default = server

[machine-files]
.config/dotfiles/local/app-machine.conf = .config/app/machine.conf
`)
	if len(got["laptop"]) != 2 || got["laptop"][1] != "/.config/" {
		t.Errorf("laptop = %v", got["laptop"])
	}
	if len(got["server"]) != 2 {
		t.Errorf("server = %v", got["server"])
	}
	// profileNames hides the non-profile sections from error messages.
	for _, n := range profileNames(got) {
		if reservedSections[n] {
			t.Errorf("%s was offered as a profile", n)
		}
	}
}

// With no [profile-detect] section the built-in rules apply: an SSH agent
// socket in the home directory or a graphical session selects laptop, anything
// else server.
func TestDetectProfileBuiltInRules(t *testing.T) {
	home := t.TempDir()
	t.Setenv("WAYLAND_DISPLAY", "")
	t.Setenv("DISPLAY", "")
	detect := func() string { return detectProfileFor("linux", home, defaultDetectRules) }
	if got := detect(); got != "server" {
		t.Errorf("bare machine = %q, want server", got)
	}

	t.Setenv("DISPLAY", ":0")
	if got := detect(); got != "laptop" {
		t.Errorf("graphical session = %q, want laptop", got)
	}
	t.Setenv("DISPLAY", "")

	if err := os.WriteFile(filepath.Join(home, ".example-ssh-agent.sock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := detect(); got != "laptop" {
		t.Errorf("agent socket present = %q, want laptop", got)
	}
}

func TestDetectProfileUsesTheRepoRules(t *testing.T) {
	home := t.TempDir()
	t.Setenv("DOTFILES_TEST_ROLE", "")
	profiles := parseProfiles(`
[workstation]
/.config/
[headless]
/.bashrc
[profile-detect]
os:plan9 = workstation
file:.config/app/*.marker = workstation
env:DOTFILES_TEST_ROLE = workstation
file:../outside = workstation
default = headless
`)
	rules := profiles[sectionDetect]
	if got := detectProfileFor("linux", home, rules); got != "headless" {
		t.Errorf("no rule matched = %q, want the default headless", got)
	}
	if got := detectProfileFor("plan9", home, rules); got != "workstation" {
		t.Errorf("os rule = %q, want workstation", got)
	}
	t.Setenv("DOTFILES_TEST_ROLE", "1")
	if got := detectProfileFor("linux", home, rules); got != "workstation" {
		t.Errorf("env rule = %q, want workstation", got)
	}
	t.Setenv("DOTFILES_TEST_ROLE", "")
	if err := os.MkdirAll(filepath.Join(home, ".config/app"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".config/app/x.marker"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := detectProfileFor("linux", home, rules); got != "workstation" {
		t.Errorf("file rule = %q, want workstation", got)
	}

	// A declared section replaces the built-in rules, so no match means no profile.
	t.Setenv("DISPLAY", ":0")
	only := parseProfiles("[profile-detect]\nos:plan9 = workstation\n")
	if got := detectProfile(home, only); got != "" {
		t.Errorf("declared rules without a match = %q, want none", got)
	}
}

func TestSplitLines(t *testing.T) {
	got := splitLines("a\n\n  b  \nc\n")
	if len(got) != 3 || got[1] != "b" {
		t.Errorf("splitLines = %q", got)
	}
}

// Tag rules are checked in file order and take precedence over detection.
func TestProfileForTags(t *testing.T) {
	profiles := parseProfiles(`
[laptop]
/.config/
[server]
/.ssh/config
[profile-for-tags]
os:darwin = mac
os:windows = windows
laptop = laptop
desktop = laptop
server = server
pi = server
`)
	for _, tc := range []struct {
		tags []string
		want string
	}{
		{[]string{"linux", "laptop"}, "laptop"},
		// Rule order wins, not the machine's tag order: the os:darwin rule
		// is listed first, so it beats the laptop tag.
		{[]string{"laptop", "gpu", "os:darwin"}, "mac"},
		{[]string{"os:windows", "laptop"}, "windows"},
		{[]string{"os:linux", "laptop"}, "laptop"},
		{[]string{"pi", "linux"}, "server"},
		{[]string{"desktop", "gpu"}, "laptop"},
		{[]string{"linux", "gpu"}, ""}, // no role tag: caller falls back to detection
		{nil, ""},
	} {
		if got := profileForTags(tc.tags, profiles); got != tc.want {
			t.Errorf("tags %v → %q, want %q", tc.tags, got, tc.want)
		}
	}
}

// Narrowing a profile deletes files: git removes everything the new patterns
// exclude. Every removed file must be in the backup directory.
func TestProfileNarrowingBacksUpWhatItRemoves(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	work, repo := t.TempDir(), filepath.Join(t.TempDir(), "origin.git")
	write := func(rel, body string) {
		p := filepath.Join(work, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(".bashrc", "shared\n")
	write(".config/desktop/theme.conf", "desktop only\n")
	write(".config/desktop/panel.conf", "desktop only\n")
	write(".config/dotfiles/profiles.conf",
		"[laptop]\n/.bashrc\n/.config/\n\n[server]\n/.bashrc\n/.config/dotfiles/\n")
	git := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	git(work, "init", "-q", "-b", "main")
	git(work, "add", "-A")
	git(work, "-c", "user.email=t@t", "-c", "user.name=t", "-c", "commit.gpgsign=false",
		"commit", "-qm", "init")
	git(work, "clone", "-q", "--bare", work, repo)

	home := t.TempDir()
	setHome(t, home)
	cfg := dotfilesConfig{Repo: repo}

	if err := pullDotfiles(cfg, "laptop", false); err != nil {
		t.Fatalf("laptop pull: %v", err)
	}
	theme := filepath.Join(home, ".config/desktop/theme.conf")
	if _, err := os.Stat(theme); err != nil {
		t.Fatalf("laptop profile did not check out the desktop config: %v", err)
	}

	// Switch to a narrower profile.
	if err := pullDotfiles(cfg, "server", false); err != nil {
		t.Fatalf("server pull: %v", err)
	}
	if _, err := os.Stat(theme); !os.IsNotExist(err) {
		t.Error("narrowing to server left the desktop config in place")
	}
	if _, err := os.Stat(filepath.Join(home, ".bashrc")); err != nil {
		t.Errorf("narrowing removed a file the server profile keeps: %v", err)
	}

	// Everything it removed must still be recoverable.
	var found int
	_ = filepath.Walk(filepath.Join(home, ".dotfiles-backup"),
		func(p string, info os.FileInfo, err error) error {
			if err == nil && info != nil && !info.IsDir() && strings.HasSuffix(p, ".conf") {
				found++
			}
			return nil
		})
	if found != 2 {
		t.Errorf("backed up %d of the 2 removed files", found)
	}
}

// A pull must leave HEAD on a branch with an upstream, never detached.
func TestPullLeavesHeadOnATrackingBranch(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	work, repo := t.TempDir(), filepath.Join(t.TempDir(), "origin.git")
	if err := os.WriteFile(filepath.Join(work, ".bashrc"), []byte("shared\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	git(work, "init", "-q", "-b", "main")
	git(work, "add", "-A")
	git(work, "-c", "user.email=t@t", "-c", "user.name=t", "-c", "commit.gpgsign=false",
		"commit", "-qm", "init")
	git(work, "clone", "-q", "--bare", work, repo)

	home := t.TempDir()
	setHome(t, home)
	if err := pullDotfiles(dotfilesConfig{Repo: repo}, "", false); err != nil {
		t.Fatalf("pull: %v", err)
	}

	dot := func(args ...string) string {
		t.Helper()
		full := append([]string{"--git-dir=" + filepath.Join(home, dotfilesGitDir),
			"--work-tree=" + home}, args...)
		out, err := exec.Command("git", full...).Output()
		if err != nil {
			return "ERR: " + err.Error()
		}
		return strings.TrimSpace(string(out))
	}
	if got := dot("rev-parse", "--abbrev-ref", "HEAD"); got != "main" {
		t.Errorf("HEAD is %q, want the branch \"main\" — a detached HEAD cannot be pushed from", got)
	}
	if got := dot("rev-parse", "--abbrev-ref", "--symbolic-full-name", "@{u}"); got != "origin/main" {
		t.Errorf("upstream is %q, want origin/main — without one, pull and push need arguments", got)
	}

	// A second pull must not detach it again, nor discard local work.
	if err := os.WriteFile(filepath.Join(home, ".bashrc"), []byte("shared\nmine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := pullDotfiles(dotfilesConfig{Repo: repo}, "", false); err != nil {
		t.Fatalf("second pull: %v", err)
	}
	if got := dot("rev-parse", "--abbrev-ref", "HEAD"); got != "main" {
		t.Errorf("second pull detached HEAD: %q", got)
	}
	body, _ := os.ReadFile(filepath.Join(home, ".bashrc"))
	if !strings.Contains(string(body), "mine") {
		t.Error("second pull discarded an uncommitted local edit")
	}
}

// A first checkout from a bare repo over $HOME overwrites existing files
// without complaint — git has no index yet, so it sees an empty work tree.
// Anything about to be replaced must be copied aside first.
func TestFirstPullBacksUpFilesItReplaces(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	work, repo := t.TempDir(), filepath.Join(t.TempDir(), "origin.git")
	// With a profile: the sparse checkout is what changes git's behaviour on
	// the first run.
	for rel, body := range map[string]string{
		".bashrc":                        "from the repo\n",
		".config/dotfiles/profiles.conf": "[server]\n/.bashrc\n/.config/dotfiles/\n",
	} {
		p := filepath.Join(work, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	git(work, "init", "-q", "-b", "main")
	git(work, "add", "-A")
	git(work, "-c", "user.email=t@t", "-c", "user.name=t", "-c", "commit.gpgsign=false", "commit", "-qm", "init")
	git(work, "clone", "-q", "--bare", work, repo)

	home := t.TempDir()
	setHome(t, home)
	if err := os.WriteFile(filepath.Join(home, ".bashrc"), []byte("the machine's own\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := pullDotfiles(dotfilesConfig{Repo: repo}, "server", false); err != nil {
		t.Fatalf("pull: %v", err)
	}
	now, _ := os.ReadFile(filepath.Join(home, ".bashrc"))
	if string(now) != "from the repo\n" {
		t.Errorf(".bashrc = %q, want the repo's", now)
	}
	var saved string
	_ = filepath.Walk(filepath.Join(home, ".dotfiles-backup"), func(p string, info os.FileInfo, err error) error {
		if err == nil && info != nil && !info.IsDir() && strings.HasSuffix(p, ".bashrc") {
			b, _ := os.ReadFile(p)
			saved = string(b)
		}
		return nil
	})
	if saved != "the machine's own\n" {
		t.Fatalf("the replaced .bashrc was not backed up (found %q)", saved)
	}
}

// A service loads the config file into its environment at start, so a task
// run by the agent sees stale tags. Profile choice must trust the file.
func TestRoleTagsPreferTheConfigFile(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".config/hivemind"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".config/hivemind/config"),
		[]byte("HIVEMIND_TAGS=linux,laptop\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	setHome(t, home)
	t.Setenv("HIVEMIND_TAGS", "linux") // what the running service still has
	if got := strings.Join(roleTags(), ","); got != "os:"+runtime.GOOS+",linux,laptop" {
		t.Errorf("roleTags = %q, want the OS then the file's linux,laptop", got)
	}
	if err := os.Remove(filepath.Join(home, ".config/hivemind/config")); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(roleTags(), ","); got != "os:"+runtime.GOOS+",linux" {
		t.Errorf("without a file, roleTags = %q, want the OS then the environment's", got)
	}
}

// The built-in os rules come before the socket rule.
func TestDetectProfileBuiltInRulesByOS(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, ".example-ssh-agent.sock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for goos, want := range map[string]string{"darwin": "mac", "windows": "windows", "linux": "laptop"} {
		if got := detectProfileFor(goos, home, defaultDetectRules); got != want {
			t.Errorf("%s with an agent socket = %q, want %q", goos, got, want)
		}
	}
}

// seedDotfiles builds a bare "origin" holding a two-profile repo and returns
// the work tree it was made from (for pushing later commits) and the bare path.
func seedDotfiles(t *testing.T) (work, repo string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	work, repo = t.TempDir(), filepath.Join(t.TempDir(), "origin.git")
	write := func(rel, body string) {
		p := filepath.Join(work, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(".bashrc", "shared\n")
	write(".config/desktop/theme.conf", "desktop only\n")
	write(".config/dotfiles/profiles.conf",
		"[laptop]\n/.bashrc\n/.config/\n\n[server]\n/.bashrc\n/.config/dotfiles/\n")
	testGit(t, work, "init", "-q", "-b", "main")
	testGit(t, work, "add", "-A")
	testGit(t, work, "-c", "user.email=t@t", "-c", "user.name=t", "-c", "commit.gpgsign=false",
		"commit", "-qm", "init")
	testGit(t, work, "clone", "-q", "--bare", work, repo)
	return work, repo
}

func testGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// A dry run must not touch the work tree, including through git commands that
// re-apply the live sparse patterns.
func TestDryRunTouchesNothing(t *testing.T) {
	_, repo := seedDotfiles(t)
	home := t.TempDir()
	setHome(t, home)
	cfg := dotfilesConfig{Repo: repo}
	if err := pullDotfiles(cfg, "laptop", false); err != nil {
		t.Fatalf("laptop pull: %v", err)
	}
	theme := filepath.Join(home, ".config/desktop/theme.conf")
	// The file is tracked and present, but the live sparse patterns no longer
	// select it. Any git command that re-applies the patterns removes it.
	testGit(t, home, "--git-dir="+filepath.Join(home, dotfilesGitDir), "--work-tree="+home,
		"sparse-checkout", "set", "--no-cone", "--skip-checks", "/.bashrc", "/.config/dotfiles/")
	if err := os.MkdirAll(filepath.Dir(theme), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(theme, []byte("desktop only\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// git clears skip-worktree when it notices the file is back; do it here
	// so the index is in that state.
	testGit(t, home, "--git-dir="+filepath.Join(home, dotfilesGitDir), "--work-tree="+home,
		"update-index", "--no-skip-worktree", ".config/desktop/theme.conf")

	if err := pullDotfiles(cfg, "server", true); err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if _, err := os.Stat(theme); err != nil {
		t.Errorf("dry run removed %s: %v", theme, err)
	}
	if entries, _ := os.ReadDir(filepath.Join(home, ".dotfiles-backup")); len(entries) != 0 {
		t.Errorf("dry run wrote %d backup dir(s); a dry run writes nothing", len(entries))
	}
}

// A tracked file the machine has edited blocks a fast-forward. The edited
// copy is backed up, the upstream version lands, and HEAD moves.
func TestPullReplacesEditedTrackedFileAndBacksItUp(t *testing.T) {
	work, repo := seedDotfiles(t)
	home := t.TempDir()
	setHome(t, home)
	cfg := dotfilesConfig{Repo: repo}
	if err := pullDotfiles(cfg, "laptop", false); err != nil {
		t.Fatalf("first pull: %v", err)
	}
	bashrc := filepath.Join(home, ".bashrc")
	if err := os.WriteFile(bashrc, []byte("mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, ".bashrc"), []byte("upstream v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	testGit(t, work, "-c", "user.email=t@t", "-c", "user.name=t", "-c", "commit.gpgsign=false",
		"commit", "-qam", "v2")
	testGit(t, work, "push", "-q", repo, "main")

	if err := pullDotfiles(cfg, "laptop", false); err != nil {
		t.Fatalf("second pull: %v", err)
	}
	dot := []string{"--git-dir=" + filepath.Join(home, dotfilesGitDir), "--work-tree=" + home}
	head := testGit(t, home, append(dot, "rev-parse", "HEAD")...)
	want := testGit(t, home, append(dot, "rev-parse", "origin/main")...)
	if head != want {
		t.Errorf("HEAD %s did not reach origin/main %s", head[:7], want[:7])
	}
	if got, _ := os.ReadFile(bashrc); string(got) != "upstream v2\n" {
		t.Errorf(".bashrc = %q, want the upstream version", got)
	}
	var saved string
	_ = filepath.Walk(filepath.Join(home, ".dotfiles-backup"), func(p string, info os.FileInfo, err error) error {
		if err == nil && info != nil && !info.IsDir() && filepath.Base(p) == ".bashrc" {
			b, _ := os.ReadFile(p)
			saved = string(b)
		}
		return nil
	})
	if saved != "mine\n" {
		t.Errorf("the edited .bashrc was not backed up (found %q)", saved)
	}
}

// ~/.gitconfig overrides the tracked .config/git/config; the pull moves it
// to the backup dir once the tracked one is in place.
func TestPullRetiresGitconfigThatShadowsTheTrackedOne(t *testing.T) {
	work, repo := seedDotfiles(t)
	writeSeed(t, work, trackedGitconfig, "[user]\n\tname = repo\n")
	testGit(t, work, "add", "-A")
	testGit(t, work, "-c", "user.email=t@t", "-c", "user.name=t", "-c", "commit.gpgsign=false",
		"commit", "-qm", "git config")
	testGit(t, work, "push", "-q", repo, "main")

	home := t.TempDir()
	setHome(t, home)
	legacy := filepath.Join(home, legacyGitconfig)
	if err := os.WriteFile(legacy, []byte("[user]\n\tname = old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := dotfilesConfig{Repo: repo}

	if err := pullDotfiles(cfg, "laptop", true); err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if _, err := os.Stat(legacy); err != nil {
		t.Fatalf("dry run moved ~/.gitconfig: %v", err)
	}

	if err := pullDotfiles(cfg, "laptop", false); err != nil {
		t.Fatalf("pull: %v", err)
	}
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Errorf("~/.gitconfig still present after the pull; it shadows %s", trackedGitconfig)
	}
	var saved string
	_ = filepath.Walk(filepath.Join(home, ".dotfiles-backup"), func(p string, info os.FileInfo, err error) error {
		if err == nil && info != nil && !info.IsDir() && filepath.Base(p) == legacyGitconfig {
			b, _ := os.ReadFile(p)
			saved = string(b)
		}
		return nil
	})
	if saved != "[user]\n\tname = old\n" {
		t.Errorf("old ~/.gitconfig not in the backup dir (got %q)", saved)
	}

	if err := os.WriteFile(legacy, []byte("[user]\n\tname = again\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := pullDotfiles(cfg, "laptop", true); err != nil {
		t.Fatalf("second dry run: %v", err)
	}
	if _, err := os.Stat(legacy); err != nil {
		t.Errorf("dry run moved ~/.gitconfig: %v", err)
	}

	// server profile tracks no git config: ~/.gitconfig stays
	home2 := t.TempDir()
	setHome(t, home2)
	legacy2 := filepath.Join(home2, legacyGitconfig)
	if err := os.WriteFile(legacy2, []byte("[user]\n\tname = old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := pullDotfiles(cfg, "server", false); err != nil {
		t.Fatalf("server pull: %v", err)
	}
	if _, err := os.Stat(legacy2); err != nil {
		t.Errorf("server pull moved ~/.gitconfig although the profile tracks no git config: %v", err)
	}
}

func writeSeed(t *testing.T, work, rel, body string) {
	t.Helper()
	p := filepath.Join(work, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func pushSeed(t *testing.T, work, repo string, files map[string]string) {
	t.Helper()
	for rel, body := range files {
		writeSeed(t, work, rel, body)
	}
	testGit(t, work, "add", "-A")
	testGit(t, work, "-c", "user.email=t@t", "-c", "user.name=t", "-c", "commit.gpgsign=false",
		"commit", "-qm", "more")
	testGit(t, work, "push", "-q", repo, "main")
}

// With no [machine-files] section, a template <app>-<name> in
// .config/dotfiles/local/ scaffolds .config/<app>/<name>, only where the
// profile checked out .config/<app>/, and an existing file is never replaced.
func TestMachineFilesFollowTheNamingConvention(t *testing.T) {
	work, repo := seedDotfiles(t)
	pushSeed(t, work, repo, map[string]string{
		".config/dotfiles/local/desktop-machine.conf": "plain\n",
		".config/dotfiles/local/tool-local.laptop":    "laptop variant\n",
		".config/dotfiles/local/tool-local.server":    "server variant\n",
		".config/dotfiles/local/README":               "not a template\n",
		".config/tool/config":                         "shared\n",
	})
	cfg := dotfilesConfig{Repo: repo}

	home := t.TempDir()
	setHome(t, home)
	if err := pullDotfiles(cfg, "laptop", true); err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".config")); !os.IsNotExist(err) {
		t.Error("dry run wrote into ~/.config")
	}
	if err := pullDotfiles(cfg, "laptop", false); err != nil {
		t.Fatalf("laptop pull: %v", err)
	}
	for rel, want := range map[string]string{
		".config/desktop/machine.conf": "plain\n",
		".config/tool/local":           "laptop variant\n",
	} {
		if got, _ := os.ReadFile(filepath.Join(home, rel)); string(got) != want {
			t.Errorf("%s = %q, want %q", rel, got, want)
		}
	}
	if _, err := os.Stat(filepath.Join(home, ".config/tool/local.server")); !os.IsNotExist(err) {
		t.Error("another profile's template variant was scaffolded as its own file")
	}

	mine := filepath.Join(home, ".config/tool/local")
	if err := os.WriteFile(mine, []byte("edited here\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := pullDotfiles(cfg, "laptop", false); err != nil {
		t.Fatalf("second pull: %v", err)
	}
	if got, _ := os.ReadFile(mine); string(got) != "edited here\n" {
		t.Errorf("an existing machine file was replaced: %q", got)
	}

	// The server profile checks out neither directory, so neither file is written.
	home2 := t.TempDir()
	setHome(t, home2)
	if err := pullDotfiles(cfg, "server", false); err != nil {
		t.Fatalf("server pull: %v", err)
	}
	for _, rel := range []string{".config/desktop/machine.conf", ".config/tool/local"} {
		if _, err := os.Stat(filepath.Join(home2, rel)); !os.IsNotExist(err) {
			t.Errorf("server profile scaffolded %s without the surrounding config", rel)
		}
	}
}

// A [machine-files] section replaces the naming convention.
func TestMachineFilesFollowTheRepoMapping(t *testing.T) {
	work, repo := seedDotfiles(t)
	pushSeed(t, work, repo, map[string]string{
		".config/dotfiles/profiles.conf": "[laptop]\n/.bashrc\n/.config/\n\n[server]\n/.bashrc\n/.config/dotfiles/\n\n" +
			"[machine-files]\ntemplates/display = .config/desktop/display.conf\n",
		"templates/display":                           "mapped\n",
		".config/dotfiles/local/desktop-machine.conf": "by convention\n",
	})
	home := t.TempDir()
	setHome(t, home)
	if err := pullDotfiles(dotfilesConfig{Repo: repo}, "laptop", false); err != nil {
		t.Fatalf("pull: %v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(home, ".config/desktop/display.conf")); string(got) != "mapped\n" {
		t.Errorf("mapped machine file = %q, want the template", got)
	}
	if _, err := os.Stat(filepath.Join(home, ".config/desktop/machine.conf")); !os.IsNotExist(err) {
		t.Error("the naming convention still applied with a [machine-files] section present")
	}

	pushSeed(t, work, repo, map[string]string{
		".config/dotfiles/profiles.conf": "[laptop]\n/.bashrc\n/.config/\n\n" +
			"[machine-files]\ntemplates/display = ../outside\n",
	})
	if err := pullDotfiles(dotfilesConfig{Repo: repo}, "laptop", false); err == nil {
		t.Error("a destination outside the home directory was accepted")
	}
}

// A reserved section name is not a profile.
func TestReservedSectionIsNotAProfile(t *testing.T) {
	work, repo := seedDotfiles(t)
	pushSeed(t, work, repo, map[string]string{
		".config/dotfiles/profiles.conf": "[laptop]\n/.bashrc\n\n[profile-for-tags]\nlaptop = laptop\n",
	})
	home := t.TempDir()
	setHome(t, home)
	if err := pullDotfiles(dotfilesConfig{Repo: repo}, sectionTagRules, false); err == nil {
		t.Error("a reserved section was applied as a profile")
	}
}
