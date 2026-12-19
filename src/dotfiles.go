package main

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

// Dotfiles: a bare git repo whose work tree is $HOME, pulled per machine.
//
//	profiles      — a sparse checkout per kind of machine
//	identity      — ~/.ssh/config.d/ is never tracked; it is scaffolded once
//	machine files — per-machine files scaffolded once from templates
//
// Private keys are not in the repo and never pass through hivemind.
const (
	dotfilesGitDir = ".dotfiles.git"
	identityFile   = ".ssh/config.d/00-identity.conf"
	// Paths inside the dotfiles repo; none of them names hivemind.
	profilesPath       = ".config/dotfiles/profiles.conf"
	identityDir        = ".config/dotfiles/identity"
	machineTemplateDir = ".config/dotfiles/local"
	dotfilesTimeout    = 5 * time.Minute

	sectionTagRules     = "profile-for-tags"
	sectionDetect       = "profile-detect"
	sectionMachineFiles = "machine-files"
)

var reservedSections = map[string]bool{
	sectionTagRules:     true,
	sectionDetect:       true,
	sectionMachineFiles: true,
}

var defaultDetectRules = []string{
	"os:darwin = mac",
	"os:windows = windows",
	"file:.*-ssh-agent.sock = laptop",
	"env:WAYLAND_DISPLAY = laptop",
	"env:DISPLAY = laptop",
	"default = server",
}

// dotfilesConfig is what a machine needs to know to pull its config.
type dotfilesConfig struct {
	Repo    string // git remote, e.g. git@github.com:you/dotfiles.git
	Profile string // "" = detect
}

func loadDotfilesConfig() dotfilesConfig {
	file := parseConfigFile(configFile())
	get := func(k string) string {
		if v := os.Getenv(k); v != "" {
			return v
		}
		return file[k]
	}
	return dotfilesConfig{
		Repo:    get("HIVEMIND_DOTFILES_REPO"),
		Profile: get("HIVEMIND_DOTFILES_PROFILE"),
	}
}

// profileForTags maps a machine's tags to a profile using the repo's
// [profile-for-tags] rules. The first rule, in file order, whose tag the
// machine has wins; the machine's own tag order does not matter.
func profileForTags(tags []string, profiles map[string][]string) string {
	has := map[string]bool{}
	for _, t := range tags {
		has[strings.TrimSpace(t)] = true
	}
	for _, line := range profiles[sectionTagRules] {
		k, v, ok := strings.Cut(line, "=")
		if ok && has[strings.TrimSpace(k)] {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// detectProfile is the fallback for a machine no tag rule matched. It
// evaluates the repo's [profile-detect] rules in order, or the built-in rules
// when the repo declares none, and returns "" when no rule matches.
func detectProfile(home string, profiles map[string][]string) string {
	rules, ok := profiles[sectionDetect]
	if !ok {
		rules = defaultDetectRules
	}
	return detectProfileFor(runtime.GOOS, home, rules)
}

func detectProfileFor(goos, home string, rules []string) string {
	for _, line := range rules {
		cond, profile, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		if detectRuleMatches(goos, home, strings.TrimSpace(cond)) {
			return strings.TrimSpace(profile)
		}
	}
	return ""
}

func detectRuleMatches(goos, home, cond string) bool {
	if cond == "default" {
		return true
	}
	kind, arg, _ := strings.Cut(cond, ":")
	arg = strings.TrimSpace(arg)
	if arg == "" {
		return false
	}
	switch kind {
	case "os":
		return arg == goos
	case "env":
		return os.Getenv(arg) != ""
	case "file":
		if !filepath.IsLocal(filepath.FromSlash(arg)) {
			return false
		}
		found, err := filepath.Glob(filepath.Join(home, filepath.FromSlash(arg)))
		return err == nil && len(found) > 0
	}
	return false
}

// roleTags are this machine's tags for choosing a profile: os:<GOOS> first,
// then the config file's HIVEMIND_TAGS, else the environment's. The file wins
// because a running service holds the tags as they were when it started.
func roleTags() []string {
	tags := []string{"os:" + runtime.GOOS}
	if v := parseConfigFile(configFile())["HIVEMIND_TAGS"]; v != "" {
		return append(tags, splitCSV(v)...)
	}
	return append(tags, splitCSV(os.Getenv("HIVEMIND_TAGS"))...)
}

// dotGit runs a git command against the bare repo with $HOME as its work tree.
func dotGit(home string, args ...string) *exec.Cmd {
	full := append([]string{
		"--git-dir=" + filepath.Join(home, dotfilesGitDir),
		"--work-tree=" + home,
	}, args...)
	cmd := exec.Command("git", full...)
	cmd.Dir = home
	return cmd
}

// parseProfiles reads profiles.conf into section → lines: sparse patterns
// for a profile section, rules for a reserved section.
func parseProfiles(body string) map[string][]string {
	out := map[string][]string{}
	section := ""
	sc := bufio.NewScanner(strings.NewReader(body))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.Trim(line, "[]")
			if _, ok := out[section]; !ok {
				out[section] = nil
			}
			continue
		}
		if section != "" {
			out[section] = append(out[section], line)
		}
	}
	return out
}

// pullDotfiles brings this machine's tracked config up to date. It clones on
// first run, so a new machine needs this command and nothing else.
func pullDotfiles(cfg dotfilesConfig, profile string, dryRun bool) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	gitDir := filepath.Join(home, dotfilesGitDir)

	if _, err := os.Stat(gitDir); os.IsNotExist(err) {
		if cfg.Repo == "" {
			return fmt.Errorf("no dotfiles repo configured: set HIVEMIND_DOTFILES_REPO " +
				"in ~/.config/hivemind/config (env also works)")
		}
		fmt.Printf("cloning %s\n", cfg.Repo)
		if dryRun {
			fmt.Println("(dry run — stopping here; there is nothing to compare against yet)")
			return nil
		}
		out, err := exec.Command("git", "clone", "--bare", cfg.Repo, gitDir).CombinedOutput()
		if err != nil {
			return fmt.Errorf("clone: %w: %s\n\nIf this is a private repo, this machine "+
				"needs its own key first — see %s in the repo", err, strings.TrimSpace(string(out)), identityDir)
		}
		// Tracked files only; $HOME is full of everything else.
		_ = dotGit(home, "config", "status.showUntrackedFiles", "no").Run()
	}

	if err := ensureFetchable(home); err != nil {
		return err
	}
	if out, err := dotGit(home, "fetch", "--quiet", "origin").CombinedOutput(); err != nil {
		return fmt.Errorf("fetch: %w: %s", err, strings.TrimSpace(string(out)))
	}
	// Records refs/remotes/origin/HEAD, so the code below can talk about "the
	// default branch" without hardcoding its name.
	_ = dotGit(home, "remote", "set-head", "origin", "-a").Run()

	declared := declaredProfiles(home)
	source := "requested"
	if profile == "" {
		profile, source = cfg.Profile, "HIVEMIND_DOTFILES_PROFILE"
	}
	if profile == "" {
		profile, source = profileForTags(roleTags(), declared), "tags"
	}
	if profile == "" {
		profile, source = detectProfile(home, declared), "detected"
	}
	if profile == "" {
		return fmt.Errorf("no [%s] rule in %s matched this machine: add a \"default = <profile>\" rule "+
			"or pass -profile", sectionDetect, profilesPath)
	}
	fmt.Printf("profile: %s (%s)\n", profile, source)
	if err := applyProfile(home, profile, declared, dryRun); err != nil {
		return err
	}

	// A bare clone has no index at all, so there is nothing yet to diff
	// against: the first checkout is what creates one.
	tracked, err := inProfile(home)
	if err != nil {
		return err
	}
	if len(tracked) == 0 {
		if dryRun {
			fmt.Printf("first run — would check out the %s profile\n", profile)
			return scaffoldLocal(home, profile, declared, dryRun)
		}
		// With no index yet, git treats the work tree as empty and a first
		// checkout overwrites existing files without refusing. Copy aside
		// anything the profile is about to replace before git runs.
		if err := backupExisting(home); err != nil {
			return err
		}
		if err := checkoutWithBackup(home); err != nil {
			return err
		}
		if tracked, err = inProfile(home); err != nil {
			return err
		}
		fmt.Printf("checked out %d file(s)\n", len(tracked))
		return scaffoldLocal(home, profile, declared, dryRun)
	}

	changed, err := incomingChanges(home)
	if err != nil {
		return err
	}
	if len(changed) == 0 {
		fmt.Println("already up to date")
	} else {
		for _, f := range changed {
			fmt.Printf("  %s\n", f)
		}
		if dryRun {
			fmt.Printf("%d file(s) would change — rerun without -n to apply\n", len(changed))
			return nil
		}
		if err := checkoutWithBackup(home); err != nil {
			return err
		}
		// Report what happened, not what was planned: an incoming file that
		// still differs from origin was not updated, whatever the list said.
		left, err := differingFromOrigin(home, changed)
		if err != nil {
			return err
		}
		fmt.Printf("updated %d file(s)\n", len(changed)-len(left))
		if len(left) > 0 {
			for _, f := range left {
				fmt.Printf("  ! %s\n", f)
			}
			return fmt.Errorf("%d file(s) still differ from origin after the pull", len(left))
		}
	}
	// Edits to files origin did not touch are this machine's own and stay.
	// Name them, so a divergence is visible instead of silently persisting.
	if edits, err := localEdits(home); err == nil && len(edits) > 0 {
		fmt.Printf("%d local edit(s) kept:\n", len(edits))
		for _, f := range edits {
			fmt.Printf("  ~ %s\n", f)
		}
	}

	return scaffoldLocal(home, profile, declared, dryRun)
}

// scaffoldLocal writes the files a machine owns rather than the repo — its ssh
// identity and its per-machine files — when they are missing. Both the first
// run and later runs end here.
func scaffoldLocal(home, profile string, profiles map[string][]string, dryRun bool) error {
	if err := ensureIdentity(home, profile, dryRun); err != nil {
		return err
	}
	if err := ensureMachineFiles(home, profile, profiles, dryRun); err != nil {
		return err
	}
	return retireShadowingGitconfig(home, dryRun)
}

const legacyGitconfig = ".gitconfig"
const trackedGitconfig = ".config/git/config"

// retireShadowingGitconfig moves ~/.gitconfig to the backup dir once the
// tracked .config/git/config is checked out: git reads ~/.gitconfig last, so
// it overrides every key the tracked file sets.
func retireShadowingGitconfig(home string, dryRun bool) error {
	legacy := filepath.Join(home, legacyGitconfig)
	if _, err := os.Stat(legacy); err != nil {
		return nil
	}
	tracked, err := inProfile(home)
	if err != nil || !tracked[trackedGitconfig] {
		return err
	}
	if dryRun {
		fmt.Printf("would move ~/%s aside — it shadows the tracked %s\n", legacyGitconfig, trackedGitconfig)
		return nil
	}
	stamp := time.Now().Format("20060102-150405")
	dst := filepath.Join(home, ".dotfiles-backup", stamp, legacyGitconfig)
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	if err := os.Rename(legacy, dst); err != nil {
		return fmt.Errorf("move %s aside: %w", legacyGitconfig, err)
	}
	fmt.Printf("moved ~/%s to ~/.dotfiles-backup/%s/ — it shadowed the tracked %s\n",
		legacyGitconfig, stamp, trackedGitconfig)
	fmt.Printf("  anything in it that is this machine's own belongs in an untracked file the tracked config includes\n")
	return nil
}

// machineFile is a per-machine file scaffolded once from a template in the
// repo. A template may have per-profile variants (template.<profile>); the
// plain name is the fallback.
type machineFile struct{ template, dest string }

// machineFiles returns the repo's [machine-files] mappings. With no such
// section, every template <app>-<name> in machineTemplateDir maps to
// .config/<app>/<name>.
func machineFiles(home, profile string, profiles map[string][]string) ([]machineFile, error) {
	if lines, ok := profiles[sectionMachineFiles]; ok {
		files := []machineFile{}
		for _, line := range lines {
			tmpl, dest, ok := strings.Cut(line, "=")
			tmpl, dest = strings.TrimSpace(tmpl), strings.TrimSpace(dest)
			if !ok || tmpl == "" || dest == "" {
				return nil, fmt.Errorf("[%s] in %s: %q is not \"template = destination\"",
					sectionMachineFiles, profilesPath, line)
			}
			if !filepath.IsLocal(filepath.FromSlash(dest)) {
				return nil, fmt.Errorf("[%s] in %s: destination %q must be a relative path inside the home directory",
					sectionMachineFiles, profilesPath, dest)
			}
			files = append(files, machineFile{tmpl, dest})
		}
		return files, nil
	}

	out, err := dotGit(home, "ls-tree", "origin/HEAD:"+machineTemplateDir).Output()
	if err != nil {
		return nil, nil
	}
	suffixes := []string{"." + profile}
	for _, name := range profileNames(profiles) {
		suffixes = append(suffixes, "."+name)
	}
	seen := map[string]bool{}
	files := []machineFile{}
	for _, line := range splitLines(string(out)) {
		meta, name, ok := strings.Cut(line, "\t")
		if !ok || !strings.Contains(meta, " blob ") {
			continue
		}
		for _, suffix := range suffixes {
			if trimmed := strings.TrimSuffix(name, suffix); trimmed != name {
				name = trimmed
				break
			}
		}
		app, file, ok := strings.Cut(name, "-")
		if !ok || app == "" || file == "" || seen[name] {
			continue
		}
		seen[name] = true
		files = append(files, machineFile{machineTemplateDir + "/" + name, ".config/" + app + "/" + file})
	}
	sort.Slice(files, func(a, b int) bool { return files[a].dest < files[b].dest })
	return files, nil
}

// ensureMachineFiles writes any missing per-machine file from its template. An
// existing one is never touched: it is the machine's own, not the repo's.
func ensureMachineFiles(home, profile string, profiles map[string][]string, dryRun bool) error {
	files, err := machineFiles(home, profile, profiles)
	if err != nil {
		return err
	}
	for _, m := range files {
		dst := filepath.Join(home, filepath.FromSlash(m.dest))
		if _, err := os.Stat(dst); err == nil {
			continue
		}
		// Only where the destination directory exists, which means the
		// profile checked out the config this file belongs to.
		if _, err := os.Stat(filepath.Dir(dst)); err != nil {
			continue
		}
		body, err := dotGit(home, "show", "origin/HEAD:"+m.template+"."+profile).Output()
		if err != nil {
			if body, err = dotGit(home, "show", "origin/HEAD:"+m.template).Output(); err != nil {
				continue // the repo does not carry this template
			}
		}
		if dryRun {
			fmt.Printf("would write %s from its template\n", m.dest)
			continue
		}
		if err := os.WriteFile(dst, body, 0o644); err != nil {
			return err
		}
		fmt.Printf("wrote %s — this machine's own settings go there\n", m.dest)
	}
	return nil
}

// ensureFetchable gives the repo a fetch refspec.
//
// `git clone --bare` sets none, so `git fetch` would update nothing. The
// refspec puts the remote's branches under refs/remotes/origin/. Idempotent.
func ensureFetchable(home string) error {
	out, _ := dotGit(home, "config", "--get-all", "remote.origin.fetch").Output()
	if strings.Contains(string(out), "refs/remotes/origin/") {
		return nil
	}
	if err := dotGit(home, "config", "--replace-all", "remote.origin.fetch",
		"+refs/heads/*:refs/remotes/origin/*").Run(); err != nil {
		return fmt.Errorf("set fetch refspec: %w", err)
	}
	return nil
}

// declaredProfiles reads the repo's profile declarations, if it has any.
func declaredProfiles(home string) map[string][]string {
	body, err := dotGit(home, "show", "origin/HEAD:"+profilesPath).Output()
	if err != nil {
		return nil
	}
	return parseProfiles(string(body))
}

// applyProfile narrows the checkout to what this kind of machine should carry.
//
// Narrowing deletes: git removes every file the new patterns exclude, without
// warning. Anything about to be dropped is named and copied aside first.
func applyProfile(home, profile string, profiles map[string][]string, dryRun bool) error {
	if profiles == nil {
		// No profiles declared: take everything, which is what that means.
		return nil
	}
	patterns, ok := profiles[profile]
	if !ok || reservedSections[profile] {
		return fmt.Errorf("profile %q is not declared in %s (have: %s)",
			profile, profilesPath, strings.Join(profileNames(profiles), ", "))
	}

	before, _ := inProfile(home) // empty on a first run, which drops nothing

	if dryRun {
		// Nothing past this line may run on a dry run: `sparse-checkout init`
		// re-applies the live patterns and can delete files. check-ignore
		// answers what the patterns select without touching the work tree.
		_, err := reportDrops(home, before, patterns, true)
		return err
	}
	dropped, err := reportDrops(home, before, patterns, false)
	if err != nil {
		return err
	}
	if err := dotGit(home, "sparse-checkout", "init", "--no-cone").Run(); err != nil {
		return fmt.Errorf("sparse-checkout init: %w", err)
	}
	args := append([]string{"sparse-checkout", "set", "--no-cone"}, patterns...)
	if out, err := dotGit(home, args...).CombinedOutput(); err != nil {
		return fmt.Errorf("sparse-checkout set: %w: %s", err, strings.TrimSpace(string(out)))
	}
	// git does not delete a file with local edits, whatever the patterns say:
	// it keeps it and warns. Name those instead of counting them as removed.
	kept := []string{}
	for _, f := range dropped {
		if _, err := os.Stat(filepath.Join(home, f)); err == nil {
			kept = append(kept, f)
		}
	}
	if len(kept) > 0 {
		sort.Strings(kept)
		fmt.Printf("%d of those left in place — edited on this machine, so git kept them:\n", len(kept))
		for _, f := range kept {
			fmt.Printf("  ! %s\n", f)
		}
	}
	return nil
}

// reportDrops names the tracked files this profile would remove, and unless
// this is a dry run, copies them into ~/.dotfiles-backup first.
func reportDrops(home string, before map[string]bool, patterns []string, dryRun bool) ([]string, error) {
	if len(before) == 0 {
		return nil, nil
	}
	keep, err := matchPatterns(home, patterns)
	if err != nil {
		return nil, err
	}
	dropped := []string{}
	for f := range before {
		if !keep[f] {
			dropped = append(dropped, f)
		}
	}
	if len(dropped) == 0 {
		return nil, nil
	}
	sort.Strings(dropped)
	for _, f := range dropped {
		fmt.Printf("  - %s\n", f)
	}
	if dryRun {
		fmt.Printf("%d file(s) would be REMOVED by this profile\n", len(dropped))
		return dropped, nil
	}
	stamp := time.Now().Format("20060102-150405")
	backup := filepath.Join(home, ".dotfiles-backup", stamp)
	for _, f := range dropped {
		src, dst := filepath.Join(home, f), filepath.Join(backup, f)
		data, err := os.ReadFile(src)
		if err != nil {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return nil, err
		}
		if err := os.WriteFile(dst, data, 0o600); err != nil {
			return nil, err
		}
	}
	fmt.Printf("%d file(s) removed by this profile — copies in ~/.dotfiles-backup/%s/\n",
		len(dropped), stamp)
	return dropped, nil
}

// matchPatterns asks git which tracked paths a set of sparse patterns selects,
// rather than reimplementing gitignore matching.
func matchPatterns(home string, patterns []string) (map[string]bool, error) {
	all, err := dotGit(home, "ls-tree", "-r", "--name-only", "origin/HEAD").Output()
	if err != nil {
		return nil, fmt.Errorf("list tracked files: %w", err)
	}
	f, err := os.CreateTemp("", "hivemind-sparse-*")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	_, werr := f.WriteString(strings.Join(patterns, "\n") + "\n")
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		return nil, werr
	}

	// check-ignore has no --exclude-from, so the patterns are handed over as
	// the excludes file. Sparse patterns are gitignore syntax with the sense
	// inverted, so a path reported as "ignored" here is one the profile keeps.
	cmd := dotGit(home, "-c", "core.excludesFile="+f.Name(),
		"check-ignore", "--no-index", "--stdin")
	cmd.Stdin = strings.NewReader(string(all))
	out, _ := cmd.Output() // exit 1 simply means nothing matched
	keep := map[string]bool{}
	for _, p := range splitLines(string(out)) {
		keep[p] = true
	}
	return keep, nil
}

func profileNames(p map[string][]string) []string {
	names := []string{}
	for k := range p {
		if !reservedSections[k] {
			names = append(names, k)
		}
	}
	return names
}

// inProfile is the set of tracked paths this machine's profile actually wants.
//
// `ls-files -v` flags everything the sparse checkout is skipping with "S", so
// this is the authoritative answer to "which files are mine" — the profile
// patterns themselves are git's business to interpret, not ours to re-implement.
func inProfile(home string) (map[string]bool, error) {
	out, err := dotGit(home, "ls-files", "-v").Output()
	if err != nil {
		return nil, fmt.Errorf("list tracked files: %w", err)
	}
	keep := map[string]bool{}
	for _, line := range splitLines(string(out)) {
		if len(line) < 3 || line[0] == 'S' { // S = skipped by sparse-checkout
			continue
		}
		keep[strings.TrimSpace(line[1:])] = true
	}
	return keep, nil
}

// incomingChanges lists the files this profile keeps that origin has changed
// since the commit this machine is on: what a pull will bring in. A first
// checkout has no HEAD yet, so everything the profile selects is incoming.
func incomingChanges(home string) ([]string, error) {
	keep, err := inProfile(home)
	if err != nil {
		return nil, err
	}
	out, derr := dotGit(home, "diff", "--name-only", "HEAD", "origin/HEAD").Output()
	if derr != nil {
		listed, lerr := dotGit(home, "ls-tree", "-r", "--name-only", "origin/HEAD").Output()
		if lerr != nil {
			return nil, fmt.Errorf("diff against origin: %w", derr)
		}
		out = listed
	}
	changed := []string{}
	for _, f := range splitLines(string(out)) {
		if keep[f] {
			changed = append(changed, f)
		}
	}
	return changed, nil
}

// differingFromOrigin narrows files to those whose working copy still does
// not match origin -- after a pull, the ones that did not land.
func differingFromOrigin(home string, files []string) ([]string, error) {
	if len(files) == 0 {
		return nil, nil
	}
	args := append([]string{"diff", "--name-only", "origin/HEAD", "--"}, files...)
	out, err := dotGit(home, args...).Output()
	if err != nil {
		return nil, fmt.Errorf("diff against origin: %w", err)
	}
	return splitLines(string(out)), nil
}

// localEdits lists the files this profile keeps that differ from HEAD: work
// done on this machine and not committed.
func localEdits(home string) ([]string, error) {
	keep, err := inProfile(home)
	if err != nil {
		return nil, err
	}
	out, err := dotGit(home, "diff", "--name-only", "HEAD").Output()
	if err != nil {
		return nil, fmt.Errorf("diff against HEAD: %w", err)
	}
	edits := []string{}
	for _, f := range splitLines(string(out)) {
		if keep[f] {
			edits = append(edits, f)
		}
	}
	return edits, nil
}

func splitLines(s string) []string {
	out := []string{}
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

// backupExisting copies every file the checkout is about to write that already
// exists in $HOME into ~/.dotfiles-backup/<stamp>/, and says so.
func backupExisting(home string) error {
	patterns, _ := dotGit(home, "sparse-checkout", "list").Output()
	var keep map[string]bool
	if strings.TrimSpace(string(patterns)) != "" {
		var err error
		if keep, err = matchPatterns(home, splitLines(string(patterns))); err != nil {
			return err
		}
	} else {
		all, err := dotGit(home, "ls-tree", "-r", "--name-only", "origin/HEAD").Output()
		if err != nil {
			return fmt.Errorf("list tracked files: %w", err)
		}
		keep = map[string]bool{}
		for _, f := range splitLines(string(all)) {
			keep[f] = true
		}
	}
	stamp := time.Now().Format("20060102-150405")
	backup := filepath.Join(home, ".dotfiles-backup", stamp)
	moved := 0
	for f := range keep {
		data, err := os.ReadFile(filepath.Join(home, f))
		if err != nil {
			continue // not there, or a directory: nothing to lose
		}
		dst := filepath.Join(backup, f)
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(dst, data, 0o600); err != nil {
			return err
		}
		moved++
	}
	if moved > 0 {
		fmt.Printf("%d existing file(s) copied to ~/.dotfiles-backup/%s/ before being replaced\n", moved, stamp)
	}
	return nil
}

// checkoutWithBackup applies the remote state, moving aside any untracked file
// standing in the way. A first run on a machine that already has a .bashrc
// should not fail, and should not silently destroy it either.
func checkoutWithBackup(home string) error {
	branch, err := ensureBranch(home)
	if err != nil {
		return err
	}
	// No pathspec: an explicit one overrides the sparse checkout and would
	// check out files outside the profile.
	out, err := dotGit(home, "checkout", branch).CombinedOutput()
	if err == nil {
		return nil
	}
	stamp := time.Now().Format("20060102-150405")
	backup := filepath.Join(home, ".dotfiles-backup", stamp)
	moved := 0
	for _, line := range splitLines(string(out)) {
		f := strings.TrimSpace(line)
		if !strings.HasPrefix(f, ".") || strings.Contains(f, " ") {
			continue // not a path line from git's "would be overwritten" list
		}
		src := filepath.Join(home, f)
		if _, serr := os.Stat(src); serr != nil {
			continue
		}
		dst := filepath.Join(backup, f)
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return err
		}
		if err := os.Rename(src, dst); err != nil {
			return err
		}
		moved++
	}
	if moved == 0 {
		return fmt.Errorf("checkout: %w: %s", err, strings.TrimSpace(string(out)))
	}
	fmt.Printf("moved %d existing file(s) to ~/.dotfiles-backup/%s/\n", moved, stamp)
	branch, berr := ensureBranch(home)
	if berr != nil {
		return berr
	}
	if out, err := dotGit(home, "checkout", branch).CombinedOutput(); err != nil {
		return fmt.Errorf("checkout: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// ensureBranch puts HEAD on a local branch tracking the remote's default, and
// fast-forwards it.
//
// Checking out origin/HEAD directly would detach HEAD, and a detached HEAD
// cannot pull or push. Fast-forward only: unpushed local commits are kept.
func ensureBranch(home string) (string, error) {
	head, err := dotGit(home, "symbolic-ref", "--short", "refs/remotes/origin/HEAD").Output()
	if err != nil {
		return "", fmt.Errorf("find the remote's default branch: %w", err)
	}
	remote := strings.TrimSpace(string(head)) // e.g. "origin/main"
	branch := strings.TrimPrefix(remote, "origin/")

	// Always: without an upstream, git pull and git push need arguments.
	defer func() {
		_, _ = dotGit(home, "branch", "--set-upstream-to="+remote, branch).CombinedOutput()
	}()

	if cur, err := dotGit(home, "rev-parse", "--abbrev-ref", "HEAD").Output(); err == nil &&
		strings.TrimSpace(string(cur)) == branch {
		// Already on it: catch up, and leave local commits alone.
		return branch, fastForward(home, remote)
	}
	// Create or move the branch onto the remote tip, then check it out. This
	// keeps working-tree modifications: the tree it points at is unchanged.
	if out, err := dotGit(home, "branch", "-f", branch, remote).CombinedOutput(); err != nil {
		return "", fmt.Errorf("point %s at %s: %w: %s", branch, remote, err, strings.TrimSpace(string(out)))
	}
	return branch, nil
}

// fastForward moves the current branch to remote.
//
// A tracked file edited on this machine blocks that: git refuses to overwrite
// it. The edited copy goes to ~/.dotfiles-backup, the committed version takes
// its place, and the fast-forward is retried once; any other failure is
// returned.
func fastForward(home, remote string) error {
	out, err := dotGit(home, "merge", "--ff-only", remote).CombinedOutput()
	if err == nil {
		return nil
	}
	blocked := overwrittenPaths(string(out))
	if len(blocked) == 0 {
		return fmt.Errorf("fast-forward to %s: %w: %s", remote, err, strings.TrimSpace(string(out)))
	}
	stamp := time.Now().Format("20060102-150405")
	backup := filepath.Join(home, ".dotfiles-backup", stamp)
	for _, f := range blocked {
		data, rerr := os.ReadFile(filepath.Join(home, f))
		if rerr != nil {
			continue
		}
		dst := filepath.Join(backup, f)
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(dst, data, 0o600); err != nil {
			return err
		}
	}
	fmt.Printf("%d edited file(s) copied to ~/.dotfiles-backup/%s/ before being replaced:\n",
		len(blocked), stamp)
	for _, f := range blocked {
		fmt.Printf("  ~ %s\n", f)
	}
	if out, err := dotGit(home, append([]string{"checkout", "--"}, blocked...)...).CombinedOutput(); err != nil {
		return fmt.Errorf("replace edited files: %w: %s", err, strings.TrimSpace(string(out)))
	}
	if out, err := dotGit(home, "merge", "--ff-only", remote).CombinedOutput(); err != nil {
		return fmt.Errorf("fast-forward to %s: %w: %s", remote, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// overwrittenPaths pulls the file list out of git's refusal to merge:
//
//	error: Your local changes to the following files would be overwritten by merge:
//		.bashrc
//	Please commit your changes or stash them before you merge.
func overwrittenPaths(out string) []string {
	paths := []string{}
	in := false
	for _, line := range strings.Split(out, "\n") {
		switch {
		case strings.Contains(line, "would be overwritten by"):
			in = true
		case in && strings.HasPrefix(line, "\t"):
			paths = append(paths, strings.TrimSpace(line))
		case in && strings.TrimSpace(line) != "":
			in = false
		}
	}
	return paths
}

// ensureIdentity scaffolds ~/.ssh/config.d/00-identity.conf from the profile's
// template, and never touches one that already exists. That file says which
// key or agent authenticates this machine, so the shared repo must not set it.
func ensureIdentity(home, profile string, dryRun bool) error {
	dst := filepath.Join(home, identityFile)
	if _, err := os.Stat(dst); err == nil {
		return nil
	}
	body, err := dotGit(home, "show", "origin/HEAD:"+identityDir+"/"+profile+".conf").Output()
	if err != nil {
		return nil // no template for this profile; nothing to scaffold
	}
	if dryRun {
		fmt.Printf("would write %s from the %s template\n", identityFile, profile)
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(dst, body, 0o600); err != nil {
		return err
	}
	fmt.Printf("wrote %s from the %s template\n", identityFile, profile)
	fmt.Println("  ! review it: it names the key or agent this machine authenticates with")
	return nil
}
