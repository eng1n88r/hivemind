package main

import (
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
)

// The agent skill ships inside the binary so every machine that gets the hive
// client can teach its Claude Code with one command — no repo checkout needed.
//
//go:embed skill/SKILL.md
var skillMD []byte

// runSkill handles `hivemind skill <install|show>`; returns the exit code.
func runSkill(args []string) int {
	sub := "install"
	if len(args) > 0 {
		sub = args[0]
	}
	switch sub {
	case "install":
		path, err := installSkill()
		if err != nil {
			fmt.Fprintln(os.Stderr, "hivemind:", err)
			return 1
		}
		fmt.Printf("agent skill installed: %s\n", path)
		fmt.Println("Claude Code sessions on this machine now know how to drive the hive.")
		return 0
	case "show":
		if _, err := os.Stdout.Write(skillMD); err != nil {
			fmt.Fprintln(os.Stderr, "hivemind:", err)
			return 1
		}
		return 0
	default:
		fmt.Fprintf(os.Stderr, "usage: hivemind skill [install|show]\n")
		return 2
	}
}

// installSkill writes the embedded skill to ~/.claude/skills/hivemind/SKILL.md,
// where Claude Code discovers personal skills.
func installSkill() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home dir: %w", err)
	}
	dir := filepath.Join(home, ".claude", "skills", "hivemind")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("create skill dir: %w", err)
	}
	path := filepath.Join(dir, "SKILL.md")
	if err := os.WriteFile(path, skillMD, 0o644); err != nil {
		return "", fmt.Errorf("write skill: %w", err)
	}
	return path, nil
}
