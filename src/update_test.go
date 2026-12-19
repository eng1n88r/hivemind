package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

// binDirServer is the full stack with a BIN_DIR holding one stand-in binary
// for this platform, so the update endpoints can be driven end to end.
func binDirServer(t *testing.T, body string) (*Client, string, string) {
	t.Helper()
	name := binaryName(runtime.GOOS, runtime.GOARCH)
	if name == "" {
		t.Skipf("no release platform for %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	binDir := t.TempDir()
	path := filepath.Join(binDir, name)
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := ServerConfig{DataDir: t.TempDir(), Token: "testtoken", MaxTaskAgeDays: 30, MaxOutputMB: 10, BinDir: binDir}
	store, err := NewStore(cfg)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	srv := httptest.NewServer(newApp(cfg, store).routes())
	t.Cleanup(func() { srv.Close(); store.Close() })
	sum := sha256.Sum256([]byte(body))
	return newClient(srv.URL, "testtoken"), path, hex.EncodeToString(sum[:])
}

func TestUpdateInfoReportsBundledBinary(t *testing.T) {
	c, path, want := binDirServer(t, "#!/bin/sh\necho 'hivemind v9'\n")

	info, err := c.UpdateInfo(context.Background(), runtime.GOOS, runtime.GOARCH)
	if err != nil {
		t.Fatalf("UpdateInfo: %v", err)
	}
	if info.SHA256 != want {
		t.Errorf("sha256 = %s, want %s", info.SHA256, want)
	}
	if st, _ := os.Stat(path); info.Size != st.Size() {
		t.Errorf("size = %d, want %d", info.Size, st.Size())
	}
	if info.Path != "/bin/"+filepath.Base(path) {
		t.Errorf("path = %s", info.Path)
	}

	// A rebuilt BIN_DIR must invalidate the cached hash, not serve the old one.
	if err := os.WriteFile(path, []byte("#!/bin/sh\necho 'hivemind v10'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	again, err := c.UpdateInfo(context.Background(), runtime.GOOS, runtime.GOARCH)
	if err != nil {
		t.Fatal(err)
	}
	if again.SHA256 == info.SHA256 {
		t.Error("hash cache served a stale sum after the binary changed")
	}
}

func TestUpdateInfoUnknownPlatform(t *testing.T) {
	c, _, _ := binDirServer(t, "x")
	_, err := c.UpdateInfo(context.Background(), "plan9", "mips")
	ae, ok := err.(*apiError)
	if !ok || ae.Status != 404 {
		t.Fatalf("err = %v, want 404", err)
	}
}

func TestStageBinaryVerifiesChecksum(t *testing.T) {
	c, _, sum := binDirServer(t, "#!/bin/sh\necho 'hivemind v9'\n")
	info, err := c.UpdateInfo(context.Background(), runtime.GOOS, runtime.GOARCH)
	if err != nil {
		t.Fatal(err)
	}

	staged, err := stageBinary(context.Background(), c, info, t.TempDir())
	if err != nil {
		t.Fatalf("stageBinary: %v", err)
	}
	got, err := fileSHA256(staged)
	if err != nil || got != sum {
		t.Fatalf("staged sha = %s (%v), want %s", got, err, sum)
	}
	os.Remove(staged)

	// A binary that does not match what the server advertised is never kept.
	dir := t.TempDir()
	info.SHA256 = "00" + info.SHA256[2:]
	if _, err := stageBinary(context.Background(), c, info, dir); err == nil {
		t.Fatal("stageBinary accepted a mismatched checksum")
	}
	left, _ := os.ReadDir(dir)
	if len(left) != 0 {
		t.Errorf("rejected download left %d file(s) behind", len(left))
	}
}

// A binary that cannot run must never reach the install path — a broken swap
// takes the machine out of the hive until someone reinstalls it by hand.
func TestSmokeTestRejectsBadBinary(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell-script stand-ins are not executable on windows")
	}
	dir := t.TempDir()
	good := filepath.Join(dir, "good")
	if err := os.WriteFile(good, []byte("#!/bin/sh\necho 'hivemind v9'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := smokeTest(context.Background(), good)
	if err != nil {
		t.Errorf("smokeTest rejected a working binary: %v", err)
	}
	// The version comes from the new binary, not from what the server claims.
	if got != "v9" {
		t.Errorf("version = %q, want %q", got, "v9")
	}

	for name, body := range map[string]string{
		"nonzero exit": "#!/bin/sh\nexit 1\n",
		"wrong output": "#!/bin/sh\necho nope\n",
		"truncated":    "not a binary at all",
	} {
		path := filepath.Join(dir, "bad")
		if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := smokeTest(context.Background(), path); err == nil {
			t.Errorf("smokeTest accepted %s", name)
		}
	}
}

func TestSwapBinaryReplacesInPlace(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "hivemind")
	staged := filepath.Join(dir, ".staged")
	if err := os.WriteFile(dst, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staged, []byte("new"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := swapBinary(staged, dst, false); err != nil {
		t.Fatalf("swapBinary: %v", err)
	}
	got, err := os.ReadFile(dst)
	if err != nil || string(got) != "new" {
		t.Fatalf("dst = %q (%v), want %q", got, err, "new")
	}
	if _, err := os.Stat(staged); !os.IsNotExist(err) {
		t.Error("staged file survived the swap")
	}
}

// The broadcast is what `hivemind update -a` sends; agents treat it as a nudge
// to check now rather than at their next poll.
func TestBroadcastUpdateReachesAgents(t *testing.T) {
	app, _, c := newTestServer(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if _, err := c.Register(ctx, Agent{Name: "box", Runners: []string{"shell"}}); err != nil {
		t.Fatal(err)
	}

	events := make(chan Event, 16)
	go c.Events(ctx, func(ev Event) { events <- ev })
	waitFor(t, "SSE subscriber", func() bool { return app.hub.Count() > 0 })

	n, err := c.BroadcastUpdate(ctx)
	if err != nil {
		t.Fatalf("BroadcastUpdate: %v", err)
	}
	if n != 1 {
		t.Errorf("notified = %d, want 1 online agent", n)
	}
	for {
		select {
		case ev := <-events:
			if ev.Type == evAgentUpdate {
				return
			}
		case <-ctx.Done():
			t.Fatal("no agent.update event")
		}
	}
}

// A restart request must survive a dead SSE stream: the heartbeat is the
// channel that actually guarantees delivery, exactly as for cancel.
func TestRestartDeliveredViaHeartbeat(t *testing.T) {
	_, _, c := newTestServer(t)
	ctx := context.Background()

	ag, err := c.Register(ctx, Agent{Name: "box", Runners: []string{"shell"}})
	if err != nil {
		t.Fatal(err)
	}
	beat, err := c.Heartbeat(ctx, ag.ID, nil, nil)
	if err != nil || beat.Restart != nil {
		t.Fatalf("unrequested restart: %+v %v", beat, err)
	}

	// By name, not just id — that is how the CLI addresses machines.
	if _, err := c.RestartAgent(ctx, "box", restartReq{Force: true}); err != nil {
		t.Fatalf("RestartAgent: %v", err)
	}
	beat, err = c.Heartbeat(ctx, ag.ID, nil, nil)
	if err != nil || beat.Restart == nil || !beat.Restart.Force {
		t.Fatalf("restart not delivered: %+v %v", beat, err)
	}
	if beat.Restart.Reinstall {
		t.Error("a plain restart arrived asking for a reinstall")
	}
	// Consumed once — a second beat must not restart the agent again.
	if beat, err = c.Heartbeat(ctx, ag.ID, nil, nil); err != nil || beat.Restart != nil {
		t.Fatalf("restart redelivered: %+v %v", beat, err)
	}
}

func TestRestartUnknownAgent(t *testing.T) {
	_, _, c := newTestServer(t)
	_, err := c.RestartAgent(context.Background(), "nosuchbox", restartReq{})
	if ae, ok := err.(*apiError); !ok || ae.Status != 404 {
		t.Fatalf("err = %v, want 404", err)
	}
}

// The SSE fast path is addressed to one machine; others must ignore it.
func TestRestartEventTargetsOneAgent(t *testing.T) {
	app, _, c := newTestServer(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	ag, err := c.Register(ctx, Agent{Name: "box", Runners: []string{"shell"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Register(ctx, Agent{Name: "other", Runners: []string{"shell"}}); err != nil {
		t.Fatal(err)
	}

	events := make(chan Event, 16)
	go c.Events(ctx, func(ev Event) { events <- ev })
	waitFor(t, "SSE subscriber", func() bool { return app.hub.Count() > 0 })

	if _, err := c.RestartAgent(ctx, "box", restartReq{}); err != nil {
		t.Fatal(err)
	}
	for {
		select {
		case ev := <-events:
			if ev.Type != evAgentRestart {
				continue
			}
			if ev.AgentID != ag.ID {
				t.Fatalf("restart addressed to %q, want %q", ev.AgentID, ag.ID)
			}
			if ev.Restart == nil || ev.Restart.Force {
				t.Errorf("restart payload = %+v, want unforced", ev.Restart)
			}
			return
		case <-ctx.Done():
			t.Fatal("no agent.restart event")
		}
	}
}

// A forced restart comes back too fast for the offline sweep (45s) to notice,
// so registration is what has to reconcile: a fresh process owns nothing.
func TestRegisterFailsOrphanedTasks(t *testing.T) {
	_, _, c := newTestServer(t)
	ctx := context.Background()

	reg := Agent{Name: "box", Runners: []string{"shell"}}
	ag, err := c.Register(ctx, reg)
	if err != nil {
		t.Fatal(err)
	}
	task, err := c.Submit(ctx, submitRequest{Prompt: "uptime", Runner: "shell", SubmittedBy: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Claim(ctx, ag.ID); err != nil {
		t.Fatal(err)
	}
	if err := c.StartTask(ctx, task.ID, ag.ID); err != nil {
		t.Fatal(err)
	}

	// The agent restarts and registers again — same row, same id.
	again, err := c.Register(ctx, reg)
	if err != nil {
		t.Fatal(err)
	}
	if again.ID != ag.ID {
		t.Fatalf("re-registration changed the id: %s → %s", ag.ID, again.ID)
	}

	got, err := c.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != statusFailed {
		t.Fatalf("orphaned task is %q, want %q — it would hang forever", got.Status, statusFailed)
	}
	if got.Error != "agent restarted" {
		t.Errorf("error = %q, want %q", got.Error, "agent restarted")
	}
}

// Reinstall must carry the machine's own identity into the installer URL.
// Re-running the installer with empty fields rewrites ~/.config/hivemind/config
// from scratch, which would drop tags and, on a guarded machine, the account
// guard.
func TestReinstallPreservesIdentity(t *testing.T) {
	var gotQuery url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.Query()
		_, _ = w.Write([]byte("#!/bin/sh\necho installed\n"))
	}))
	t.Cleanup(srv.Close)

	cfg := AgentConfig{
		Name:           "guarded-box",
		Account:        "work",
		Tags:           []string{"windows", "gpu"},
		AcceptAccounts: []string{"work"},
	}
	path, err := installerScript(context.Background(), newClient(srv.URL, "tok"), cfg)
	if err != nil {
		t.Fatalf("installerScript: %v", err)
	}
	defer os.Remove(path)

	for k, want := range map[string]string{
		"name":    "guarded-box",
		"account": "work",
		"tags":    "windows,gpu",
		"accept":  "work",
		"upgrade": "1",
		"token":   "tok",
	} {
		if got := gotQuery.Get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	body, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(body), "echo installed") {
		t.Fatalf("staged script = %q (%v)", body, err)
	}
}

// The reinstall route sets the flag; a plain restart must not.
func TestReinstallRouteFlagsTheRequest(t *testing.T) {
	_, _, c := newTestServer(t)
	ctx := context.Background()

	ag, err := c.Register(ctx, Agent{Name: "box", Runners: []string{"shell"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.RestartAgent(ctx, "box", restartReq{Reinstall: true}); err != nil {
		t.Fatalf("reinstall: %v", err)
	}
	beat, err := c.Heartbeat(ctx, ag.ID, nil, nil)
	if err != nil || beat.Restart == nil || !beat.Restart.Reinstall {
		t.Fatalf("reinstall not delivered: %+v %v", beat, err)
	}
}

// upgrade=1 must reach the served script, and it must be the mode that never
// stops or starts the service — that is what makes it safe to run from inside
// the agent it is upgrading.
func TestInstallerUpgradeModeLeavesTheServiceAlone(t *testing.T) {
	binDir := t.TempDir()
	cfg := ServerConfig{DataDir: t.TempDir(), Token: "testtoken", MaxTaskAgeDays: 30, MaxOutputMB: 10, BinDir: binDir}
	store, err := NewStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(newApp(cfg, store).routes())
	t.Cleanup(func() { srv.Close(); store.Close() })

	for _, script := range []string{"install.sh", "install.ps1"} {
		resp, err := http.Get(srv.URL + "/" + script + "?token=testtoken&upgrade=1&name=box")
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("%s: %d", script, resp.StatusCode)
		}
		got := string(body)
		if strings.Contains(got, "__UPGRADE__") {
			t.Errorf("%s: upgrade placeholder not substituted", script)
		}
		if !strings.Contains(got, `UPGRADE="1"`) && !strings.Contains(got, `Upgrade = "1"`) {
			t.Errorf("%s: upgrade flag not baked in", script)
		}
	}
}

// SSE delivers a restart without consuming the server's pending entry — only
// the heartbeat fallback does. Registering after the restart must clear it, or
// the next beat asks the machine to restart all over again.
func TestRestartNotRedeliveredAfterRegister(t *testing.T) {
	_, _, c := newTestServer(t)
	ctx := context.Background()

	reg := Agent{Name: "box", Runners: []string{"shell"}}
	ag, err := c.Register(ctx, reg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.RestartAgent(ctx, "box", restartReq{Reinstall: true}); err != nil {
		t.Fatal(err)
	}
	// The agent acted on the SSE event and came back.
	if _, err := c.Register(ctx, reg); err != nil {
		t.Fatal(err)
	}
	beat, err := c.Heartbeat(ctx, ag.ID, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if beat.Restart != nil {
		t.Fatalf("restart redelivered after the agent came back: %+v", beat.Restart)
	}
}

// The installer rewrites a machine's config from these parameters alone, so
// anything missing here is silently removed from the machine.
func TestInstallParamsCarryIdentity(t *testing.T) {
	q := installParams("guarded-box", "work", []string{"windows", "gpu"}, []string{"work"}, nil)
	for k, want := range map[string]string{
		"name": "guarded-box", "account": "work", "tags": "windows,gpu", "accept": "work",
	} {
		if got := q.Get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}

	// personal is the agent default, so it stays out of the URL — but an empty
	// tag or accept list must never be sent as an empty value, which would
	// read as "clear them".
	q = installParams("box", "personal", nil, nil, nil)
	for _, k := range []string{"account", "tags", "accept"} {
		if _, ok := q[k]; ok {
			t.Errorf("%s present for a default machine: %q", k, q.Get(k))
		}
	}
	if q.Get("name") != "box" {
		t.Errorf("name = %q", q.Get("name"))
	}
}

func TestIsLoopbackHost(t *testing.T) {
	for host, want := range map[string]bool{
		"localhost": true, "127.0.0.1": true, "::1": true,
		"192.0.2.10": false, "hivemind-host": false,
	} {
		if got := isLoopbackHost(host); got != want {
			t.Errorf("isLoopbackHost(%q) = %v, want %v", host, got, want)
		}
	}
}

// A machine whose binary it cannot replace fails on every poll, and the agent
// logs a repeat only when the message changes. The staged file's name is
// random, so it must not reach the error — or the dedup never fires and the
// log fills up on exactly the machine that needs reading.
func TestSwapFailureMessageIsStable(t *testing.T) {
	msgs := map[string]bool{}
	for i := 0; i < 3; i++ {
		staged := fmt.Sprintf("/tmp/.hivemind-update-%d", i*918273645)
		err := swapErr("/usr/local/bin/hivemind", &os.LinkError{
			Op: "rename", Old: staged, New: "/usr/local/bin/hivemind",
			Err: syscall.EXDEV,
		})
		if strings.Contains(err.Error(), staged) {
			t.Fatalf("error names the staged file, so it changes every poll: %v", err)
		}
		if !strings.Contains(err.Error(), "/usr/local/bin/hivemind") {
			t.Errorf("error does not say which binary is stuck: %v", err)
		}
		msgs[err.Error()] = true
	}
	if len(msgs) != 1 {
		t.Fatalf("error text varies between attempts: %v", msgs)
	}
}

// `sudo hivemind update` is the way to replace a binary in a root-owned
// /usr/local/bin without turning the machine into a management node. sudo
// resets HOME to root's, so the config has to be found under the user who
// invoked it or the command fails with "server not configured".
func TestConfigHomesFollowsSudoUser(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("sudo is not a thing on windows")
	}
	mine, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home dir")
	}
	t.Setenv("SUDO_USER", "")
	if got := configHomes(); len(got) != 1 || got[0] != mine {
		t.Fatalf("without sudo: %v, want [%s]", got, mine)
	}

	t.Setenv("SUDO_USER", "root")
	got := configHomes()
	if len(got) != 2 || got[0] != mine {
		t.Fatalf("under sudo: %v, want [%s, root's home]", got, mine)
	}

	// The invoking user's home must not be listed twice when it is our own.
	t.Setenv("SUDO_USER", currentUsername(t))
	if got := configHomes(); len(got) != 1 {
		t.Errorf("duplicate home when SUDO_USER is the current user: %v", got)
	}
}

func currentUsername(t *testing.T) string {
	t.Helper()
	u, err := user.Current()
	if err != nil {
		t.Skip("cannot resolve current user")
	}
	return u.Username
}

func TestParseConfigFile(t *testing.T) {
	got := parseConfigFile([]byte("# a comment\nHIVEMIND_URL=http://h:7833\n\nHIVEMIND_AGENT_NAME = box \nnokey\n"))
	if got["HIVEMIND_URL"] != "http://h:7833" {
		t.Errorf("url = %q", got["HIVEMIND_URL"])
	}
	if got["HIVEMIND_AGENT_NAME"] != "box" {
		t.Errorf("name = %q, want trimmed %q", got["HIVEMIND_AGENT_NAME"], "box")
	}
	if len(got) != 2 {
		t.Errorf("parsed %d keys, want 2: %v", len(got), got)
	}
}

// The daemon must never reach a password prompt: it has nobody to answer, and
// sudo would block until the update's context died, every poll, forever.
//
// The fake sudo here refuses -n (so the password path is the only one left)
// and hangs if actually invoked interactively — so a regression shows up as a
// timeout, which is exactly the failure being guarded against.
func TestSudoInstallNeverPromptsWithoutATerminal(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no sudo on windows")
	}
	dir := t.TempDir()
	fake := filepath.Join(dir, "sudo")
	script := "#!/bin/sh\n" +
		"case \"$1\" in -n) exit 1 ;; esac\n" + // never passwordless
		"sleep 300\n" // a prompt nobody answers
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	staged := filepath.Join(dir, "staged")
	if err := os.WriteFile(staged, []byte("new"), 0o755); err != nil {
		t.Fatal(err)
	}

	// go test detaches stdio, so hasTerminal() is false — a daemon under
	// systemd is in the same position. Neither caller may block.
	for _, allowPrompt := range []bool{false, true} {
		done := make(chan error, 1)
		go func() { done <- sudoInstall(staged, filepath.Join(dir, "dst"), allowPrompt) }()
		select {
		case err := <-done:
			if !errors.Is(err, errSudoUnavailable) {
				t.Errorf("allowPrompt=%v: err = %v, want errSudoUnavailable", allowPrompt, err)
			}
		case <-time.After(15 * time.Second):
			t.Fatalf("allowPrompt=%v: sudoInstall blocked — it is waiting on a prompt", allowPrompt)
		}
	}
}

// And the daemon's own call site must pass allowPrompt=false, whatever the
// machine looks like.
func TestAgentUpdateNeverAllowsAPrompt(t *testing.T) {
	src, err := os.ReadFile("agent.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), "selfUpdate(ctx, w.client, info, false)") {
		t.Error("the agent's selfUpdate call must pass allowPrompt=false")
	}
}

// A machine that declares its address keeps it. The heartbeat arrives from
// whichever interface won the route, and on a multihomed box that is not the
// address anyone should be using — so it must not overwrite the declared one.
func TestAdvertisedIPSurvivesHeartbeats(t *testing.T) {
	_, _, c := newTestServer(t)
	ctx := context.Background()

	ag, err := c.Register(ctx, Agent{
		Name: "pi", Runners: []string{"shell"},
		IP: "192.0.2.52", AdvertiseIP: "192.0.2.51",
	})
	if err != nil {
		t.Fatal(err)
	}
	if ag.IP != "192.0.2.51" {
		t.Fatalf("registered ip = %q, want the declared 192.0.2.51", ag.IP)
	}

	// The value has to be stored, or the heartbeat cannot know to leave it be.
	if ag.AdvertiseIP != "192.0.2.51" {
		t.Errorf("advertise_ip = %q, want it persisted", ag.AdvertiseIP)
	}

	if _, err := c.Heartbeat(ctx, ag.ID, nil, nil); err != nil {
		t.Fatal(err)
	}
	agents, err := c.ListAgents(ctx)
	if err != nil || len(agents) != 1 {
		t.Fatalf("list: %v", err)
	}
	if agents[0].IP != "192.0.2.51" {
		t.Errorf("after a heartbeat ip = %q, want the declared address to survive", agents[0].IP)
	}
}

// Without a declared address the observed one is still used, as before.
func TestObservedIPUsedWhenNoneDeclared(t *testing.T) {
	_, _, c := newTestServer(t)
	ag, err := c.Register(context.Background(), Agent{Name: "box", Runners: []string{"shell"}})
	if err != nil {
		t.Fatal(err)
	}
	if ag.IP == "" {
		t.Error("no ip recorded at all")
	}
	if ag.AdvertiseIP != "" {
		t.Errorf("advertise_ip = %q, want empty", ag.AdvertiseIP)
	}
}

func TestAsideNameSkipsABinaryThatCouldNotBeRemoved(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "hivemind.exe")
	if got := asideName(dst); got != dst+".old" {
		t.Fatalf("first aside name = %q", got)
	}
	for _, n := range []string{".old", ".old1"} {
		if err := os.WriteFile(dst+n, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if got := asideName(dst); got != dst+".old2" {
		t.Fatalf("aside name with two leftovers = %q, want .old2", got)
	}
	removeOldBinaries(dst)
	if got := asideName(dst); got != dst+".old" {
		t.Fatalf("after cleanup aside name = %q", got)
	}
}
