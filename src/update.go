package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// Self-update: the server bundles the agent binary for every platform in
// BIN_DIR, and machines pull their own from it. A fix landing on the server
// reaches the whole hive without touching each box.
//
// The comparison is by sha256, not version string: it converges in one hop and
// cannot loop when two builds share a version (an untagged `dev`, say).
const (
	updateCheckInterval = 15 * time.Minute
	exitUpdated         = 70 // agent exit code after a swap; the supervisor restarts us
	smokeTestTimeout    = 20 * time.Second
	reinstallTimeout    = 10 * time.Minute // the installer downloads the binary again
)

// updateInfo describes the binary the server bundles for one os/arch.
type updateInfo struct {
	Version string `json:"version"` // the server's own build, not the file's
	SHA256  string `json:"sha256"`  // the decision
	Size    int64  `json:"size"`
	Path    string `json:"path"` // "/bin/hivemind-linux-amd64"
}

// updateResult is what a completed swap installed. Version is read out of the
// new binary itself: the server reports the version it was built at, which is
// only the same thing when BIN_DIR was published alongside it.
type updateResult struct {
	Path    string
	Version string
}

// selfHash is the sha256 of the binary this process is running. Resolve it at
// startup: once something replaces the file, the running process is still the
// old code, and on Linux os.Executable() stops naming a readable file.
func selfHash() (string, error) {
	exe, err := selfPath()
	if err != nil {
		return "", err
	}
	return fileSHA256(exe)
}

// selfPath is the running binary, symlinks resolved — updating the target of
// /usr/local/bin/hivemind is right, replacing the link itself is not.
func selfPath() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("locate own binary: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		return resolved, nil
	}
	return exe, nil
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// selfUpdate downloads the server's binary for this platform and swaps it over
// the running executable. It returns the path now holding the new build.
// Restarting is the caller's business: the daemon re-execs, the CLI just exits.
// allowPrompt lets sudo ask for a password, which only the CLI may permit: the
// daemon has nobody to answer, and a prompt there would hang the update.
//
// Nothing is swapped until the download matches the advertised sha256 and the
// staged file can run `version` — a bad binary here takes the machine out of
// the hive, and it would have to be reinstalled by hand.
func selfUpdate(ctx context.Context, c *Client, info updateInfo, allowPrompt bool) (updateResult, error) {
	exe, err := selfPath()
	if err != nil {
		return updateResult{}, err
	}

	staged, err := stageBinary(ctx, c, info, filepath.Dir(exe))
	if err != nil {
		return updateResult{}, err
	}
	defer func() { _ = os.Remove(staged) }() // no-op once the swap renames it away

	newVersion, err := smokeTest(ctx, staged)
	if err != nil {
		return updateResult{}, fmt.Errorf("staged binary rejected: %w", err)
	}
	if err := swapBinary(staged, exe, allowPrompt); err != nil {
		return updateResult{}, err
	}
	return updateResult{Path: exe, Version: newVersion}, nil
}

// stageBinary downloads into dir when it is writable so the swap is an atomic
// rename, and into the temp dir otherwise — the /usr/local/bin case, where the
// swap needs sudo and crosses filesystems anyway.
func stageBinary(ctx context.Context, c *Client, info updateInfo, dir string) (string, error) {
	f, err := os.CreateTemp(dir, ".hivemind-update-*")
	if err != nil {
		if f, err = os.CreateTemp("", ".hivemind-update-*"); err != nil {
			return "", fmt.Errorf("stage update: %w", err)
		}
	}
	path := f.Name()
	fail := func(err error) (string, error) {
		_ = f.Close() // may already be closed; the file is going away either way
		_ = os.Remove(path)
		return "", err
	}

	h := sha256.New()
	n, err := c.Download(ctx, info.Path, io.MultiWriter(f, h))
	if err != nil {
		return fail(fmt.Errorf("download %s: %w", info.Path, err))
	}
	if err := f.Chmod(0o755); err != nil && runtime.GOOS != "windows" {
		return fail(fmt.Errorf("stage update: %w", err))
	}
	if err := f.Close(); err != nil {
		return fail(fmt.Errorf("stage update: %w", err))
	}
	if sum := hex.EncodeToString(h.Sum(nil)); sum != info.SHA256 {
		return fail(fmt.Errorf("checksum mismatch: got %s, want %s (%d bytes)", sum, info.SHA256, n))
	}
	return path, nil
}

// smokeTest runs the staged binary's own `version`: the cheapest proof that it
// is executable on this machine and not truncated or built for another arch.
// The version it prints is the only trustworthy name for what is about to be
// installed, so it comes back for the caller to report.
func smokeTest(ctx context.Context, path string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, smokeTestTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, "version").CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	got := strings.TrimSpace(string(out))
	if !strings.HasPrefix(got, "hivemind ") {
		return "", fmt.Errorf("unexpected `version` output: %q", ellipsis(got, 60))
	}
	return strings.TrimPrefix(got, "hivemind "), nil
}

// swapBinary moves staged onto dst. A rename is enough on Unix even while the
// old binary runs — the process holds the inode, not the name. Windows will
// not overwrite a running .exe but will rename it, so the live one is moved
// aside and cleaned up by the next start (see cleanupOldBinary).
func swapBinary(staged, dst string, allowPrompt bool) error {
	if runtime.GOOS == "windows" {
		removeOldBinaries(dst)
		old := asideName(dst)
		if err := os.Rename(dst, old); err != nil {
			return fmt.Errorf("move running binary aside: %w", err)
		}
		if err := os.Rename(staged, dst); err != nil {
			_ = os.Rename(old, dst) // put the working binary back
			return fmt.Errorf("install update: %w", err)
		}
		return nil
	}
	renameErr := os.Rename(staged, dst)
	if renameErr == nil {
		return nil
	}
	// A root-owned /usr/local/bin with the agent running as a normal user.
	// install(1) unlinks the destination first, so the running binary is safe.
	switch err := sudoInstall(staged, dst, allowPrompt); {
	case err == nil:
		return nil
	case errors.Is(err, errSudoUnavailable):
		return swapErr(dst, renameErr) // report why the plain rename failed
	default:
		return fmt.Errorf("install update via sudo: %w", err)
	}
}

// errSudoUnavailable means root could not be reached without someone to answer
// a prompt — not that sudo itself failed.
var errSudoUnavailable = errors.New("sudo unavailable non-interactively")

// sudoInstall replaces dst as root. It prefers sudo that needs no password;
// failing that it lets sudo ask, but only when the caller permits a prompt and
// a terminal is actually attached. Prompting anywhere else hangs forever.
func sudoInstall(staged, dst string, allowPrompt bool) error {
	if _, err := exec.LookPath("sudo"); err != nil {
		return errSudoUnavailable
	}
	if passwordlessSudo() {
		out, err := exec.Command("sudo", "-n", "install", "-m", "0755", staged, dst).CombinedOutput()
		if err != nil {
			return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
		}
		return nil
	}
	if !allowPrompt || !hasTerminal() {
		return errSudoUnavailable
	}
	fmt.Fprintf(os.Stderr, "hivemind: %s is root-owned — sudo may ask for your password\n", dst)
	cmd := exec.Command("sudo", "install", "-m", "0755", staged, dst)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

// hasTerminal reports whether a person could answer a prompt.
//
// Testing stdio for a character device is not enough: /dev/null is one too,
// and that is precisely what a systemd service or a cron job gets handed. The
// real question is whether this process has a controlling terminal, which is
// what opening /dev/tty answers. It simply fails to open on Windows, where
// there is no sudo to prompt anyway.
func hasTerminal() bool {
	f, err := os.Open("/dev/tty")
	if err != nil {
		return false
	}
	_ = f.Close()
	return true
}

// swapErr describes a failed replace. It reports the bare errno: the staged
// file's name is random, and an error string that changed every poll would
// defeat the caller's log-it-once dedup on a machine that keeps failing —
// exactly the machine whose log has to stay readable. A cross-device link is
// the ordinary case here: an unwritable target directory sent the download to
// the temp dir, on another filesystem.
func swapErr(dst string, err error) error {
	var le *os.LinkError
	if errors.As(err, &le) {
		err = le.Err
	}
	return fmt.Errorf("cannot replace %s (%v) — that directory needs root; run `hivemind update` "+
		"in a terminal on that machine, where sudo can ask for a password", dst, err)
}

// passwordlessSudo reports whether sudo runs without a prompt — the
// management-node setup. Nothing here can answer a password prompt.
func passwordlessSudo() bool {
	return exec.Command("sudo", "-n", "true").Run() == nil
}

// cleanupOldBinary removes the previous .exe left behind by a Windows swap.
// Called at startup, when nothing holds it open any more.
func cleanupOldBinary() {
	if runtime.GOOS != "windows" {
		return
	}
	if exe, err := selfPath(); err == nil {
		removeOldBinaries(exe)
	}
}

func asideName(dst string) string {
	for i := 0; ; i++ {
		name := dst + ".old"
		if i > 0 {
			name = fmt.Sprintf("%s.old%d", dst, i)
		}
		if _, err := os.Lstat(name); os.IsNotExist(err) {
			return name
		}
	}
}

func removeOldBinaries(dst string) {
	matches, err := filepath.Glob(dst + ".old*")
	if err != nil {
		return
	}
	for _, m := range matches {
		_ = os.Remove(m)
	}
}

// --- reinstall --------------------------------------------------------------

// reinstall re-runs the server's installer on this machine. A binary swap
// cannot touch the things around the binary — the service definition, the
// launcher, the config, the Claude skill — and this can.
//
// It fetches the script over the authenticated client rather than shelling out
// to curl: the installer takes the token as a query parameter, and a command
// line carrying it would be readable by every user on the box via ps.
//
// The script runs in upgrade mode, which refreshes everything but never stops
// or starts the service. That is what makes this safe to run from inside the
// agent: nothing in the script can kill the process executing it. Restarting
// is the caller's job afterwards, through the same path an update uses.
func reinstall(ctx context.Context, c *Client, cfg AgentConfig) error {
	script, err := installerScript(ctx, c, cfg)
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(script) }()

	shell, args := "sh", []string{script}
	if runtime.GOOS == "windows" {
		shell, args = "powershell", []string{"-NoProfile", "-ExecutionPolicy", "Bypass", "-File", script}
	}
	cmd := exec.CommandContext(ctx, shell, args...)
	cmd.Dir = os.TempDir()
	out, err := cmd.CombinedOutput()
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line != "" {
			log.Printf("reinstall| %s", line)
		}
	}
	if err != nil {
		return fmt.Errorf("installer failed: %w", err)
	}
	return nil
}

// installerScript downloads the personalised installer to a private temp file.
// The identity comes from this agent's own config, so a reinstall cannot
// quietly redefine the machine — re-running the installer by hand with empty
// fields rewrites the config and would drop tags and the account guard.
func installerScript(ctx context.Context, c *Client, cfg AgentConfig) (string, error) {
	name := "install.sh"
	if runtime.GOOS == "windows" {
		name = "install.ps1"
	}
	q := installParams(cfg.Name, cfg.Account, cfg.Tags, cfg.AcceptAccounts, cfg.Modules)
	q.Set("token", c.token)
	q.Set("upgrade", "1")

	f, err := os.CreateTemp("", "hivemind-reinstall-*."+strings.TrimPrefix(filepath.Ext(name), "."))
	if err != nil {
		return "", fmt.Errorf("stage installer: %w", err)
	}
	path := f.Name()
	if _, err := c.Download(ctx, "/"+name+"?"+q.Encode(), f); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return "", fmt.Errorf("fetch %s: %w", name, err)
	}
	if err := f.Chmod(0o700); err != nil && runtime.GOOS != "windows" {
		_ = f.Close()
		_ = os.Remove(path)
		return "", fmt.Errorf("stage installer: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(path)
		return "", fmt.Errorf("stage installer: %w", err)
	}
	return path, nil
}

// installParams is a machine's identity as installer query parameters. The
// installer rewrites the config from exactly these, so anything omitted here is
// dropped from the machine — its tags, or its account guard. Both callers (an
// agent reinstalling itself, and the CLI printing a command for a machine that
// cannot) build them the same way.
func installParams(name, account string, tags, accept, modules []string) url.Values {
	q := url.Values{}
	q.Set("name", name)
	if account != "" && account != "personal" {
		q.Set("account", account)
	}
	if len(tags) > 0 {
		q.Set("tags", strings.Join(tags, ","))
	}
	if len(accept) > 0 {
		q.Set("accept", strings.Join(accept, ","))
	}
	if len(modules) > 0 {
		q.Set("modules", strings.Join(modules, ","))
	}
	return q
}
