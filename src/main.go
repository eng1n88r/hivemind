package main

import (
	"fmt"
	"log"
	"os"
	"strconv"
)

// version is stamped at build time via -ldflags "-X main.version=…"
// (see Makefile); "dev" means an unstamped go build/run.
var version = "dev"

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	switch cmd := os.Args[1]; cmd {
	case "serve":
		runServe()
	case "agent":
		runAgent(os.Args[2:])
	case "submit", "agents", "tasks", "status", "result", "watch", "cancel", "update", "restart", "reinstall", "schedule":
		os.Exit(runCLI(cmd, os.Args[2:]))
	case "config":
		os.Exit(cliConfigCmd(os.Args[2:]))
	case "skill":
		os.Exit(runSkill(os.Args[2:]))
	case "setup-management":
		os.Exit(runManage(os.Args[2:]))
	case "version", "--version", "-v":
		fmt.Println("hivemind " + version)
	case "help", "--help", "-h":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "hivemind: unknown command %q\n\n", cmd)
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `hivemind — LAN command center for Claude Code agents

Usage:
  hivemind serve                    Run the command-center server
  hivemind agent                    Run the worker daemon on this machine

  hivemind submit [flags] <prompt>  Submit a task ("-" reads the prompt from stdin)
      -r runner      claude (default) | shell — shell runs the prompt as a command
      -t name        target a specific agent by name
      -A account     label the task; guarded machines only run labels they accept
      -T tags        comma-separated tags the agent must have
      -d dir         working directory on the executing machine
      -m model       model override
      -P mode        permission mode: default|acceptEdits|plan|bypassPermissions
      -timeout sec   task timeout in seconds (default 3600)
      -at when       hold it until then: 2h | 09:00 | "tue 09:00" (shows as "scheduled")
      -max-delay d   drop it if no machine claims it within this long
      -w             watch the task after submitting
  hivemind agents                   List registered agents
  hivemind tasks [-s status] [-a agent] [-n limit]
                                    List tasks
  hivemind status <task-id>         Show one task
  hivemind result <task-id>         Print the task's final result (exit 1 on failure)
  hivemind watch <task-id>          Stream a task's output live
  hivemind cancel <task-id>         Cancel a task
  hivemind update [-a] [-check]     Update this machine's binary from the server
                                    (-a: tell every online machine to update now)
  hivemind restart [-f] <machine>…  Restart a machine's agent daemon (-a: all online)
  hivemind reinstall <machine>…     Re-run the installer there, then restart: refreshes the
                                    service definition, launcher, config and skill too
      -print         print that machine's install command instead (identity filled in)
  hivemind schedule add|ls|rm|pause|resume|run
                                    Recurring tasks. -s @wake fires when a machine next comes
                                    online (for laptops); also @hourly/@daily/@every 30m/07:30
  hivemind config pull [-n] [-a | -t machine] [-profile laptop|mac|windows|server]
                                    Check out this machine's dotfiles (clones on first run)
  hivemind skill install            Install the Claude Code agent skill on this machine
                                    (writes ~/.claude/skills/hivemind/SKILL.md; "skill show" prints it)
  sudo hivemind setup-management    Let hive tasks run privileged commands on this node:
                                    passwordless sudo for the agent user + allow bypassPermissions

Server env:  PORT, DATA_DIR, HIVEMIND_TOKEN (required), MAX_TASK_AGE_DAYS, MAX_OUTPUT_MB,
             DOTFILES_REPO (baked into installers so config pull works on a new machine)
Agent env:   HIVEMIND_URL, HIVEMIND_TOKEN (required), HIVEMIND_AGENT_NAME, HIVEMIND_ACCOUNT,
             HIVEMIND_TAGS, HIVEMIND_ACCEPT_ACCOUNTS, HIVEMIND_RUNNERS, HIVEMIND_WORKDIR, HIVEMIND_MAX_PARALLEL,
             HIVEMIND_CLAUDE_BIN, HIVEMIND_CLAUDE_CONFIG_DIR, HIVEMIND_ALLOW_DANGEROUS,
             HIVEMIND_AUTOUPDATE (0 pins this machine to its current binary),
             HIVEMIND_DOTFILES_REPO, HIVEMIND_DOTFILES_PROFILE
CLI env:     HIVEMIND_URL, HIVEMIND_TOKEN (or ~/.config/hivemind/config with KEY=VALUE lines)
`)
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func envInt(key string, def int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
		log.Printf("warning: %s is not an integer, using default %d", key, def)
	}
	return def
}
