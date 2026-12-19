package main

import "testing"

// Only the claude runner receives a prompt; a shell task receives a command.
// The wire field is called "prompt" for both, which is what made the old
// column heading wrong.
func TestInputLabel(t *testing.T) {
	for runner, want := range map[string]string{
		runnerShell:  "command",
		runnerClaude: "prompt",
		"":           "prompt", // empty defaults to claude, as executeTask does
	} {
		if got := inputLabel(runner); got != want {
			t.Errorf("inputLabel(%q) = %q, want %q", runner, got, want)
		}
	}
}
