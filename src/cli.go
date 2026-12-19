package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"text/tabwriter"
	"time"
)

// configHomes lists the homes to look for ~/.config/hivemind/config in.
//
// Under sudo, HOME is root's, but the config belongs to whoever invoked it —
// and `sudo hivemind update` is the way to replace a binary in a root-owned
// /usr/local/bin without making the machine a management node. So fall back to
// the invoking user's home, which sudo names in SUDO_USER.
func configHomes() []string {
	homes := []string{}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		homes = append(homes, home)
	}
	if name := os.Getenv("SUDO_USER"); name != "" {
		if u, err := user.Lookup(name); err == nil && u.HomeDir != "" && !slices.Contains(homes, u.HomeDir) {
			homes = append(homes, u.HomeDir)
		}
	}
	return homes
}

// configFile reads the first ~/.config/hivemind/config that exists.
func configFile() []byte {
	for _, home := range configHomes() {
		if b, err := os.ReadFile(filepath.Join(home, ".config", "hivemind", "config")); err == nil {
			return b
		}
	}
	return nil
}

// parseConfigFile reads the installer's KEY=VALUE config.
func parseConfigFile(b []byte) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if k, v, ok := strings.Cut(line, "="); ok {
			out[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	return out
}

// localAgentName is the name this machine's agent registers under, so a local
// binary update can tell it to restart onto what was just installed.
func localAgentName() string {
	if n := os.Getenv("HIVEMIND_AGENT_NAME"); n != "" {
		return n
	}
	if n := parseConfigFile(configFile())["HIVEMIND_AGENT_NAME"]; n != "" {
		return n
	}
	host, _ := os.Hostname()
	return shortHost(host)
}

// cliConfig resolves the server URL and token: env first, then
// ~/.config/hivemind/config (plain KEY=VALUE lines).
func cliConfig() (url, token string, err error) {
	url = os.Getenv("HIVEMIND_URL")
	token = os.Getenv("HIVEMIND_TOKEN")
	if url != "" && token != "" {
		return url, token, nil
	}
	cfg := parseConfigFile(configFile())
	if url == "" {
		url = cfg["HIVEMIND_URL"]
	}
	if token == "" {
		token = cfg["HIVEMIND_TOKEN"]
	}
	if url == "" || token == "" {
		return "", "", fmt.Errorf("server not configured: set HIVEMIND_URL and HIVEMIND_TOKEN " +
			"(env or ~/.config/hivemind/config)")
	}
	return url, token, nil
}

// runCLI dispatches one CLI command; the returned int is the process exit code.
func runCLI(cmd string, args []string) int {
	url, token, err := cliConfig()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	c := newClient(url, token)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	switch cmd {
	case "submit":
		return cliSubmit(ctx, c, args)
	case "agents":
		return cliAgents(ctx, c, args)
	case "tasks":
		return cliTasks(ctx, c, args)
	case "status":
		return cliStatus(ctx, c, args)
	case "result":
		return cliResult(ctx, c, args)
	case "watch":
		return cliWatch(ctx, c, args)
	case "cancel":
		return cliCancel(ctx, c, args)
	case "update":
		return cliUpdate(ctx, c, args)
	case "restart":
		return cliRestart(ctx, c, args)
	case "reinstall":
		return cliReinstall(ctx, c, args)
	case "schedule":
		return cliSchedule(ctx, c, args)

	}
	return 2
}

func fail(err error) int {
	fmt.Fprintln(os.Stderr, "hivemind:", err)
	return 1
}

func printJSON(v any) int {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
	return 0
}

func cliSubmit(ctx context.Context, c *Client, args []string) int {
	fs := flag.NewFlagSet("submit", flag.ExitOnError)
	runner := fs.String("r", "", "runner: claude (default) | shell")
	target := fs.String("t", "", "target agent name")
	account := fs.String("A", "", "account label; guarded machines only run tasks they accept")
	tags := fs.String("T", "", "comma-separated required tags")
	workdir := fs.String("d", "", "working directory on the executing machine")
	model := fs.String("m", "", "model override")
	mode := fs.String("P", "", "permission mode: default|acceptEdits|plan|bypassPermissions")
	timeout := fs.Int("timeout", 0, "timeout in seconds (default 3600)")
	at := fs.String("at", "", "hold the task until then: a duration (2h), a time (09:00), or a weekday and time (tue 09:00)")
	maxDelay := fs.Duration("max-delay", 0, "drop the task if no machine claims it within this long")
	watch := fs.Bool("w", false, "watch the task after submitting")
	jsonOut := fs.Bool("json", false, "print the created task as JSON")
	_ = fs.Parse(args)

	prompt := strings.Join(fs.Args(), " ")
	if prompt == "-" {
		b, err := io.ReadAll(os.Stdin)
		if err != nil {
			return fail(err)
		}
		prompt = string(b)
	}
	if strings.TrimSpace(prompt) == "" {
		return fail(fmt.Errorf("empty prompt — pass it as arguments or via '-' for stdin"))
	}

	var targetTags []string
	if *tags != "" {
		for _, t := range strings.Split(*tags, ",") {
			if t = strings.TrimSpace(t); t != "" {
				targetTags = append(targetTags, t)
			}
		}
	}
	hostname, _ := os.Hostname()
	var runAt int64
	if *at != "" {
		when, err := parseAt(*at, time.Now())
		if err != nil {
			return fail(err)
		}
		runAt = when.Unix()
	}
	var expires int64
	if *maxDelay > 0 {
		base := time.Now()
		if runAt > 0 {
			base = time.Unix(runAt, 0)
		}
		expires = base.Add(*maxDelay).Unix()
	}
	t, err := c.Submit(ctx, submitRequest{
		RunAt:          runAt,
		ExpiresAt:      expires,
		Prompt:         prompt,
		Runner:         *runner,
		TargetName:     *target,
		TargetAccount:  *account,
		TargetTags:     targetTags,
		Workdir:        *workdir,
		Model:          *model,
		PermissionMode: *mode,
		TimeoutSec:     *timeout,
		SubmittedBy:    shortHost(hostname),
	})
	if err != nil {
		return fail(err)
	}
	if *jsonOut {
		return printJSON(t)
	}
	fmt.Printf("task %s queued", t.ID)
	if t.TargetName != "" {
		fmt.Printf(" → %s", t.TargetName)
	}
	if t.TargetAccount != "" {
		fmt.Printf(" [account: %s]", t.TargetAccount)
	}
	if len(t.TargetTags) > 0 {
		fmt.Printf(" [tags: %s]", strings.Join(t.TargetTags, ","))
	}
	fmt.Println()
	if *watch {
		return watchTask(ctx, c, t.ID)
	}
	fmt.Printf("  hivemind watch %s\n", t.ID[:8])
	return 0
}

func cliAgents(ctx context.Context, c *Client, args []string) int {
	fs := flag.NewFlagSet("agents", flag.ExitOnError)
	jsonOut := fs.Bool("json", false, "print JSON")
	_ = fs.Parse(args)

	agents, err := c.ListAgents(ctx)
	if err != nil {
		return fail(err)
	}
	if *jsonOut {
		return printJSON(agents)
	}
	w := tabwriter.NewWriter(os.Stdout, 2, 4, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\tSTATE\tHOST\tIP\tOS/ARCH\tVERSION\tACCOUNT\tACCEPTS\tTAGS\tRUNNERS\tLAST SEEN")
	for _, a := range agents {
		state := "offline"
		if a.Online {
			state = "online"
		}
		accepts := "*"
		if len(a.AcceptAccounts) > 0 {
			accepts = strings.Join(a.AcceptAccounts, ",")
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s/%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			a.Name, state, a.Hostname, a.IP, a.OS, a.Arch, agentVersion(a), a.Account, accepts,
			strings.Join(a.Tags, ","), strings.Join(a.Runners, ","), ago(a.LastSeen))
	}
	if err := w.Flush(); err != nil {
		return fail(err)
	}
	return 0
}

// agentVersion is the build an agent reported at registration. Agents from
// before this was reported show "?".
func agentVersion(a Agent) string {
	if v := a.Meta["version"]; v != "" {
		return v
	}
	return "?"
}

// cliRestart bounces agent daemons. The machine re-executes itself, so this
// works the same whether it runs under systemd, launchd, or a scheduled task —
// and it is how a binary replaced underneath a running agent gets picked up.
//
// cliReinstall is the same command with the installer run first, for the
// things a binary swap cannot reach: the service definition, the launcher, the
// config, the Claude skill.
func cliRestart(ctx context.Context, c *Client, args []string) int {
	return restartCmd(ctx, c, args, false)
}

func cliReinstall(ctx context.Context, c *Client, args []string) int {
	return restartCmd(ctx, c, args, true)
}

func restartCmd(ctx context.Context, c *Client, args []string, doReinstall bool) int {
	verb := "restart"
	if doReinstall {
		verb = "reinstall"
	}
	fs := flag.NewFlagSet(verb, flag.ExitOnError)
	all := fs.Bool("a", false, verb+" every online machine")
	force := fs.Bool("f", false, verb+" now, losing tasks in flight")
	var show *bool
	if doReinstall {
		show = fs.Bool("print", false, "print the install command for the machine instead of running it")
	}
	_ = fs.Parse(args)

	targets := fs.Args()
	if *all {
		agents, err := c.ListAgents(ctx)
		if err != nil {
			return fail(err)
		}
		targets = nil
		for _, a := range agents {
			if a.Online {
				targets = append(targets, a.Name)
			}
		}
		if len(targets) == 0 {
			fmt.Println("no machines online")
			return 0
		}
	}
	if len(targets) == 0 {
		fmt.Fprintf(os.Stderr, "usage: hivemind %s [-f] <machine>… | -a\n", verb)
		return 2
	}

	if show != nil && *show {
		return printInstallCommands(ctx, c, targets)
	}

	req := restartReq{Force: *force, Reinstall: doReinstall}
	rc := 0
	for _, name := range targets {
		ag, err := c.RestartAgent(ctx, name, req)
		if err != nil {
			fmt.Fprintf(os.Stderr, "hivemind: %s: %v\n", name, err)
			rc = 1
			continue
		}
		switch {
		case !ag.Online:
			fmt.Printf("%s: offline — queued, but nothing will pick it up until it reconnects\n", ag.Name)
		case *force:
			fmt.Printf("%s: %sing now\n", ag.Name, verb)
		default:
			fmt.Printf("%s: %sing (waits for any task in flight)\n", ag.Name, verb)
		}
		if ag.OS == "windows" {
			fmt.Printf("%s: windows has no exec — its scheduled task brings it back within a minute\n", ag.Name)
		}
	}
	return rc
}

// printInstallCommands prints each machine's install one-liner, filled in from
// what the machine already is. For boxes `hivemind reinstall` cannot drive
// itself: one still on a build without self-update, or one whose binary needs a
// sudo password (nothing here can answer a prompt).
//
// The fields matter. The installer rewrites the machine's config from exactly
// these parameters, so a command built from an empty form does not upgrade a
// machine, it redefines it — dropping its tags and any account guard.
func printInstallCommands(ctx context.Context, c *Client, targets []string) int {
	agents, err := c.ListAgents(ctx)
	if err != nil {
		return fail(err)
	}
	byName := map[string]Agent{}
	for _, a := range agents {
		byName[a.Name] = a
	}

	base := c.base
	if u, err := url.Parse(base); err == nil && isLoopbackHost(u.Hostname()) {
		// A loopback-configured CLI is running on the server itself; the
		// machine being enrolled has to reach it over the LAN.
		if ip := localIP(); ip != "" {
			u.Host = net.JoinHostPort(ip, u.Port())
			base = u.String()
			fmt.Printf("# server address taken as %s (this CLI talks to it over loopback)\n", base)
		} else {
			fmt.Println("# ! this CLI talks to the server over loopback — replace the host with its LAN address")
		}
	}

	rc := 0
	for _, name := range targets {
		a, ok := byName[name]
		if !ok {
			fmt.Fprintf(os.Stderr, "hivemind: no such machine: %s\n", name)
			rc = 1
			continue
		}
		q := installParams(a.Name, a.Account, a.Tags, a.AcceptAccounts, a.Modules)
		q.Set("token", c.token)
		qs := strings.ReplaceAll(q.Encode(), "%2C", ",")

		state := ""
		if !a.Online {
			state = "  (offline — run this when it is back)"
		}
		fmt.Printf("\n# %s (%s/%s)%s\n", a.Name, a.OS, a.Arch, state)
		if a.OS == "windows" {
			fmt.Printf("irm \"%s/install.ps1?%s\" | iex\n", base, qs)
		} else {
			fmt.Printf("curl -fsSL \"%s/install.sh?%s\" | sh\n", base, qs)
		}
	}
	return rc
}

// cliUpdate keeps binaries current: this machine's by default, or the whole
// hive with -a. Agents poll on their own too — -a only skips the wait.
func cliUpdate(ctx context.Context, c *Client, args []string) int {
	fs := flag.NewFlagSet("update", flag.ExitOnError)
	all := fs.Bool("a", false, "tell every online agent to update now")
	check := fs.Bool("check", false, "report what an update would do, change nothing")
	_ = fs.Parse(args)

	if *all {
		n, err := c.BroadcastUpdate(ctx)
		if err != nil {
			return fail(err)
		}
		fmt.Printf("asked %d online machine(s) to update; they restart themselves when idle\n", n)
		fmt.Println("watch progress with: hivemind agents")
		return 0
	}

	info, err := c.UpdateInfo(ctx, runtime.GOOS, runtime.GOARCH)
	if err != nil {
		return fail(err)
	}
	self, err := selfHash()
	if err != nil {
		return fail(err)
	}
	if self == info.SHA256 {
		fmt.Printf("already up to date (%s)\n", version)
		return 0
	}
	if *check {
		fmt.Printf("update available: %s → %s (%s, %.1f MB)\n",
			version, info.Version, info.Path, float64(info.Size)/(1<<20))
		return 0
	}
	res, err := selfUpdate(ctx, c, info, true)
	if err != nil {
		return fail(err)
	}
	fmt.Printf("updated %s: %s → %s\n", res.Path, version, res.Version)

	// The daemon on this machine is still running the binary that was just
	// replaced, and it cannot swap that file itself — being unable to is the
	// usual reason for running this by hand. Restarting is what makes the
	// update take effect, so ask the server to tell it to.
	if name := localAgentName(); name != "" {
		if _, err := c.RestartAgent(ctx, name, restartReq{}); err == nil {
			fmt.Printf("%s: restarting onto it (waits for any task in flight)\n", name)
		} else if ae, ok := err.(*apiError); !ok || ae.Status != 404 {
			fmt.Fprintf(os.Stderr, "hivemind: could not restart %s: %v\n", name, err)
		}
	}
	return 0
}

func cliTasks(ctx context.Context, c *Client, args []string) int {
	fs := flag.NewFlagSet("tasks", flag.ExitOnError)
	status := fs.String("s", "", "filter by status")
	agent := fs.String("a", "", "filter by agent name or id")
	limit := fs.Int("n", 25, "max rows")
	jsonOut := fs.Bool("json", false, "print JSON")
	_ = fs.Parse(args)

	tasks, err := c.ListTasks(ctx, *status, *agent, *limit)
	if err != nil {
		return fail(err)
	}
	if *jsonOut {
		return printJSON(tasks)
	}
	w := tabwriter.NewWriter(os.Stdout, 2, 4, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tSTATUS\tRUNNER\tAGENT\tWHEN\tINPUT")
	for _, t := range tasks {
		agentName := t.AgentName
		if agentName == "" && t.TargetName != "" {
			agentName = "→" + t.TargetName
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n",
			t.ID[:8], t.Status, t.Runner, agentName, taskWhen(t), ellipsis(t.Prompt, 60))
	}
	if err := w.Flush(); err != nil {
		return fail(err)
	}
	return 0
}

func cliStatus(ctx context.Context, c *Client, args []string) int {
	fs := flag.NewFlagSet("status", flag.ExitOnError)
	jsonOut := fs.Bool("json", false, "print JSON")
	_ = fs.Parse(args)
	if fs.NArg() != 1 {
		return fail(fmt.Errorf("usage: hivemind status <task-id>"))
	}
	t, err := c.GetTask(ctx, fs.Arg(0))
	if err != nil {
		return fail(err)
	}
	if *jsonOut {
		return printJSON(t)
	}
	fmt.Printf("task     %s\nstatus   %s\nrunner   %s\n", t.ID, t.Status, t.Runner)
	if t.AgentName != "" {
		fmt.Printf("agent    %s\n", t.AgentName)
	}
	if t.TargetName != "" {
		fmt.Printf("target   %s\n", t.TargetName)
	}
	if t.TargetAccount != "" {
		fmt.Printf("account  %s\n", t.TargetAccount)
	}
	if len(t.TargetTags) > 0 {
		fmt.Printf("tags     %s\n", strings.Join(t.TargetTags, ","))
	}
	if t.Workdir != "" {
		fmt.Printf("workdir  %s\n", t.Workdir)
	}
	fmt.Printf("created  %s\n", time.Unix(t.CreatedAt, 0).Format(time.RFC3339))
	if t.FinishedAt > 0 {
		fmt.Printf("finished %s\n", time.Unix(t.FinishedAt, 0).Format(time.RFC3339))
	}
	if t.ExitCode != nil {
		fmt.Printf("exit     %d\n", *t.ExitCode)
	}
	if t.Error != "" {
		fmt.Printf("error    %s\n", t.Error)
	}
	if t.Status == statusScheduled {
		fmt.Printf("%-8s %s\n", "runs", taskWhen(t))
	}
	if t.ExpiresAt > 0 {
		fmt.Printf("%-8s %s\n", "expires", time.Unix(t.ExpiresAt, 0).Format("Mon 15:04"))
	}
	fmt.Printf("%-8s %s\n", inputLabel(t.Runner), ellipsis(t.Prompt, 200))
	if t.ResultText != "" {
		fmt.Printf("\n%s\n", t.ResultText)
	}
	return 0
}

func cliResult(ctx context.Context, c *Client, args []string) int {
	fs := flag.NewFlagSet("result", flag.ExitOnError)
	jsonOut := fs.Bool("json", false, "print JSON")
	_ = fs.Parse(args)
	if fs.NArg() != 1 {
		return fail(fmt.Errorf("usage: hivemind result <task-id>"))
	}
	t, err := c.GetTask(ctx, fs.Arg(0))
	if err != nil {
		return fail(err)
	}
	if *jsonOut {
		return printJSON(t)
	}
	if !terminalStatus(t.Status) {
		fmt.Fprintf(os.Stderr, "task is %s — not finished yet\n", t.Status)
		return 1
	}
	if t.ResultText != "" {
		fmt.Println(t.ResultText)
	}
	if t.Status != statusSucceeded {
		if t.Error != "" {
			fmt.Fprintf(os.Stderr, "task %s: %s\n", t.Status, t.Error)
		}
		return 1
	}
	return 0
}

func cliCancel(ctx context.Context, c *Client, args []string) int {
	if len(args) != 1 {
		return fail(fmt.Errorf("usage: hivemind cancel <task-id>"))
	}
	t, err := c.Cancel(ctx, args[0])
	if err != nil {
		return fail(err)
	}
	if t.Status == statusCancelled {
		fmt.Printf("task %s cancelled\n", t.ID[:8])
	} else {
		fmt.Printf("task %s: cancel requested (agent will stop it)\n", t.ID[:8])
	}
	return 0
}

func cliWatch(ctx context.Context, c *Client, args []string) int {
	fs := flag.NewFlagSet("watch", flag.ExitOnError)
	raw := fs.Bool("raw", false, "print raw stream-json lines instead of readable output")
	_ = fs.Parse(args)
	if fs.NArg() != 1 {
		return fail(fmt.Errorf("usage: hivemind watch <task-id>"))
	}
	return watchTaskOpts(ctx, c, fs.Arg(0), *raw)
}

func watchTask(ctx context.Context, c *Client, id string) int {
	return watchTaskOpts(ctx, c, id, false)
}

// watchTaskOpts streams a task's output until it reaches a terminal status.
// Exit code mirrors the task outcome. Order matters: subscribe to SSE first,
// then backfill, deduping by seq — so nothing is missed in between.
func watchTaskOpts(ctx context.Context, c *Client, id string, raw bool) int {
	t, err := c.GetTask(ctx, id)
	if err != nil {
		return fail(err)
	}
	id = t.ID // resolved from prefix

	var mu sync.Mutex
	lastSeq := int64(0)
	done := make(chan Task, 1)
	printChunk := func(chunk string) {
		if raw {
			fmt.Print(chunk)
			return
		}
		sc := bufio.NewScanner(strings.NewReader(chunk))
		sc.Buffer(make([]byte, 64<<10), scanBufMax)
		for sc.Scan() {
			if line, ok := prettyStreamLine(sc.Text()); ok {
				fmt.Println(line)
			}
		}
	}

	if terminalStatus(t.Status) {
		chunks, _, err := c.GetOutput(ctx, id, 0)
		if err != nil {
			return fail(err)
		}
		for _, ch := range chunks {
			printChunk(ch.Chunk)
		}
		return watchSummary(t)
	}

	watchCtx, cancelWatch := context.WithCancel(ctx)
	defer cancelWatch()
	go c.EventsLoop(watchCtx, func(ev Event) {
		switch ev.Type {
		case evTaskOutput:
			if ev.TaskID != id {
				return
			}
			mu.Lock()
			if ev.Seq > lastSeq {
				lastSeq = ev.Seq
				printChunk(ev.Chunk)
			}
			mu.Unlock()
		case evTaskDone:
			if ev.Task != nil && ev.Task.ID == id {
				select {
				case done <- *ev.Task:
				default:
				}
			}
		}
	})

	// Backfill after subscribing; SSE events with seq <= lastSeq are deduped.
	chunks, next, err := c.GetOutput(ctx, id, 0)
	if err != nil {
		return fail(err)
	}
	mu.Lock()
	for _, ch := range chunks {
		printChunk(ch.Chunk)
	}
	if next > lastSeq {
		lastSeq = next
	}
	mu.Unlock()

	// The task may have finished between GetTask and the SSE subscribe.
	if t, err := c.GetTask(ctx, id); err == nil && terminalStatus(t.Status) {
		select {
		case done <- t:
		default:
		}
	}

	// Poll fallback in case the SSE done event is dropped.
	poll := time.NewTicker(10 * time.Second)
	defer poll.Stop()
	for {
		select {
		case <-ctx.Done():
			fmt.Fprintln(os.Stderr, "\nwatch interrupted (task keeps running; hivemind cancel to stop it)")
			return 130
		case t := <-done:
			// Flush any output the SSE stream dropped.
			mu.Lock()
			after := lastSeq
			mu.Unlock()
			if chunks, _, err := c.GetOutput(ctx, id, after); err == nil {
				for _, ch := range chunks {
					printChunk(ch.Chunk)
				}
			}
			return watchSummary(t)
		case <-poll.C:
			if t, err := c.GetTask(ctx, id); err == nil && terminalStatus(t.Status) {
				select {
				case done <- t:
				default:
				}
			}
		}
	}
}

func watchSummary(t Task) int {
	fmt.Fprintf(os.Stderr, "\n[%s", t.Status)
	if t.ExitCode != nil {
		fmt.Fprintf(os.Stderr, ", exit %d", *t.ExitCode)
	}
	if t.Error != "" {
		fmt.Fprintf(os.Stderr, ": %s", t.Error)
	}
	fmt.Fprintln(os.Stderr, "]")
	if t.Status == statusSucceeded {
		return 0
	}
	return 1
}

// --- formatting helpers ----------------------------------------------------

// taskWhen is the column that answers "when?" — how long ago it was submitted
// for anything already in the queue, and when it will run for anything still
// waiting, which is the only useful thing to say about a scheduled task.
func taskWhen(t Task) string {
	if t.Status != statusScheduled {
		return ago(t.CreatedAt)
	}
	if t.RunAt == 0 {
		if t.TargetName != "" {
			return "when " + t.TargetName + " wakes"
		}
		return "on wake"
	}
	return "in " + until(t.RunAt)
}

// until is the mirror of ago: a rough distance into the future.
func until(unix int64) string {
	d := time.Until(time.Unix(unix, 0))
	if d < 0 {
		return "any moment"
	}
	// Rounded, not truncated: a wait of 1h59m is "in 2h", not "in 1h".
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Round(time.Minute).Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Round(time.Hour).Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Round(24*time.Hour).Hours()/24))
	}
}

// parseAt reads the -at value: a duration from now ("2h"), a time today or
// tomorrow ("09:00"), or a weekday and time ("tue 09:00"). It reuses the
// schedule specs so one-off and recurring runs are described the same way.
func parseAt(v string, now time.Time) (time.Time, error) {
	v = strings.TrimSpace(v)
	if d, err := time.ParseDuration(v); err == nil {
		if d <= 0 {
			return time.Time{}, fmt.Errorf("-at duration must be positive, got %s", d)
		}
		return now.Add(d), nil
	}
	when, err := nextRun(Schedule{Spec: v}, now)
	if err != nil || when.IsZero() {
		return time.Time{}, fmt.Errorf("-at wants a duration (2h), a time (09:00), or a weekday and time (tue 09:00)")
	}
	return when, nil
}

// inputLabel names a task's submitted text for the runner that will execute
// it. Only the claude runner receives a prompt; the shell runner receives a
// command. The wire field stays "prompt" either way.
func inputLabel(runner string) string {
	if runner == runnerShell {
		return "command"
	}
	return "prompt"
}

func ago(unix int64) string {
	if unix == 0 {
		return "-"
	}
	d := time.Since(time.Unix(unix, 0))
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds ago", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	}
}

func ellipsis(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= max {
		return s
	}
	return s[:max-1] + "…"
}

// cliSchedule manages recurring tasks. The queue already holds a task until
// its machine wakes, so a schedule only has to decide when to create one.
func cliSchedule(ctx context.Context, c *Client, args []string) int {
	sub := ""
	if len(args) > 0 {
		sub, args = args[0], args[1:]
	}
	switch sub {
	case "add":
		return cliScheduleAdd(ctx, c, args)
	case "ls", "list", "":
		return cliScheduleList(ctx, c, args)
	case "rm", "remove":
		return cliScheduleSet(ctx, c, args, "rm")
	case "pause":
		return cliScheduleSet(ctx, c, args, "pause")
	case "resume":
		return cliScheduleSet(ctx, c, args, "resume")
	case "run":
		return cliScheduleSet(ctx, c, args, "run")
	}
	fmt.Fprintln(os.Stderr, "usage: hivemind schedule add|ls|rm|pause|resume|run")
	return 2
}

func cliScheduleAdd(ctx context.Context, c *Client, args []string) int {
	fs := flag.NewFlagSet("schedule add", flag.ExitOnError)
	name := fs.String("n", "", "schedule name (required, unique)")
	spec := fs.String("s", "", "when: @wake | @hourly | @daily | @weekly | '@every 30m' | 07:30 | 'mon 09:00'")
	tz := fs.String("tz", "", "IANA timezone for the spec (default: the server's)")
	maxDelay := fs.Duration("max-delay", 0, "drop the run if no machine claims it within this long")
	runner := fs.String("r", runnerClaude, "runner: claude | shell")
	target := fs.String("t", "", "target agent name")
	account := fs.String("A", "", "account label")
	tags := fs.String("T", "", "comma-separated required tags")
	dir := fs.String("d", "", "working directory on the executing machine")
	model := fs.String("m", "", "model override")
	mode := fs.String("P", "", "permission mode")
	timeout := fs.Int("timeout", 3600, "task timeout in seconds")
	jsonOut := fs.Bool("json", false, "print the created schedule as JSON")
	_ = fs.Parse(args)

	prompt := strings.Join(fs.Args(), " ")
	if *name == "" || *spec == "" || strings.TrimSpace(prompt) == "" {
		fmt.Fprintln(os.Stderr, "usage: hivemind schedule add -n <name> -s <when> [flags] <prompt>")
		fs.PrintDefaults()
		return 2
	}
	sc, err := c.CreateSchedule(ctx, Schedule{
		Name: *name, Spec: *spec, TZ: *tz, Prompt: prompt, Runner: *runner,
		TargetName: *target, TargetAccount: *account, TargetTags: splitCSV(*tags),
		Workdir: *dir, Model: *model, PermissionMode: *mode, TimeoutSec: *timeout,
		MaxDelaySec: int((*maxDelay).Seconds()),
	})
	if err != nil {
		return fail(err)
	}
	if *jsonOut {
		return printJSON(sc)
	}
	fmt.Printf("schedule %s created — %s\n", sc.Name, describeNext(sc))
	return 0
}

func cliScheduleList(ctx context.Context, c *Client, args []string) int {
	fs := flag.NewFlagSet("schedule ls", flag.ExitOnError)
	jsonOut := fs.Bool("json", false, "print JSON")
	_ = fs.Parse(args)

	scheds, err := c.ListSchedules(ctx)
	if err != nil {
		return fail(err)
	}
	if *jsonOut {
		return printJSON(scheds)
	}
	if len(scheds) == 0 {
		fmt.Println("no schedules — add one with: hivemind schedule add -n nightly -s @daily -t rpi4 -r shell \"df -h /\"")
		return 0
	}
	w := tabwriter.NewWriter(os.Stdout, 2, 4, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\tWHEN\tSTATE\tRUNNER\tTARGET\tNEXT\tLAST RUN\tINPUT")
	for _, s := range scheds {
		state := "active"
		if !s.Enabled {
			state = "paused"
		}
		target := s.TargetName
		if target == "" {
			target = "any"
			if len(s.TargetTags) > 0 {
				target = strings.Join(s.TargetTags, ",")
			}
		}
		last := "never"
		if s.LastFiredAt > 0 {
			last = ago(s.LastFiredAt)
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			s.Name, s.Spec, state, s.Runner, target, describeNext(s), last, ellipsis(s.Prompt, 40))
	}
	if err := w.Flush(); err != nil {
		return fail(err)
	}
	return 0
}

// describeNext says when a schedule runs next, in the words that fit its kind.
func describeNext(s Schedule) string {
	if !s.Enabled {
		return "paused"
	}
	if s.isWake() {
		return "when " + s.TargetName + " next wakes"
	}
	if s.NextAt == 0 {
		return "-"
	}
	return time.Unix(s.NextAt, 0).Format("Mon 15:04")
}

func cliScheduleSet(ctx context.Context, c *Client, args []string, action string) int {
	if len(args) == 0 {
		fmt.Fprintf(os.Stderr, "usage: hivemind schedule %s <name>\n", action)
		return 2
	}
	name := args[0]
	switch action {
	case "rm":
		if err := c.DeleteSchedule(ctx, name); err != nil {
			return fail(err)
		}
		fmt.Printf("schedule %s removed\n", name)
		return 0
	case "run":
		sc, err := c.PatchSchedule(ctx, name, nil, true)
		if err != nil {
			return fail(err)
		}
		if sc.LastTaskID == "" {
			fmt.Printf("schedule %s: nothing queued (its previous run is still going)\n", name)
			return 0
		}
		fmt.Printf("schedule %s → task %s\n", name, sc.LastTaskID)
		return 0
	}
	enabled := action == "resume"
	sc, err := c.PatchSchedule(ctx, name, &enabled, false)
	if err != nil {
		return fail(err)
	}
	fmt.Printf("schedule %s %sd — %s\n", sc.Name, action, describeNext(sc))
	return 0
}

// cliConfigCmd manages the dotfiles checkout on machines. `pull` acts on the
// machine it runs on; `-a` or `-t` asks other machines to do the same, which
// brings a new machine or the whole hive up to date in one step.
func cliConfigCmd(args []string) int {
	sub := ""
	if len(args) > 0 {
		sub, args = args[0], args[1:]
	}
	if sub != "pull" {
		fmt.Fprintln(os.Stderr, "usage: hivemind config pull [-n] [-profile name] [-t machine | -a]")
		return 2
	}

	fs := flag.NewFlagSet("config pull", flag.ExitOnError)
	dryRun := fs.Bool("n", false, "show what would change, change nothing")
	profile := fs.String("profile", "", "use this profile from the repo's profiles.conf instead of the selected one")
	target := fs.String("t", "", "run it on this machine instead of here")
	all := fs.Bool("a", false, "run it on every online machine")
	_ = fs.Parse(args)

	// Acting on this machine needs no server: a box being set up for the first
	// time may not be enrolled in the hive yet, and this is how you set it up.
	if *target == "" && !*all {
		if err := pullDotfiles(loadDotfilesConfig(), *profile, *dryRun); err != nil {
			return fail(err)
		}
		return 0
	}

	url, token, err := cliConfig()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	c := newClient(url, token)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	targets := []string{*target}
	if *all {
		agents, err := c.ListAgents(ctx)
		if err != nil {
			return fail(err)
		}
		targets = nil
		for _, a := range agents {
			if a.Online {
				targets = append(targets, a.Name)
			}
		}
	}

	// Dispatch it as a normal task, so the output and any failure land in the
	// task log like everything else rather than in a bespoke channel.
	cmd := "hivemind config pull"
	if *dryRun {
		cmd += " -n"
	}
	if *profile != "" {
		cmd += " -profile " + *profile
	}
	rc := 0
	for _, name := range targets {
		t, err := c.Submit(ctx, submitRequest{
			Prompt: cmd, Runner: runnerShell, TargetName: name, SubmittedBy: "config pull",
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "hivemind: %s: %v\n", name, err)
			rc = 1
			continue
		}
		fmt.Printf("%s: %s\n", name, t.ID[:8])
	}
	if rc == 0 && len(targets) > 0 {
		fmt.Println("watch with: hivemind tasks -s running")
	}
	return rc
}
