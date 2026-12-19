package main

import (
	"os"
	"path/filepath"
	"testing"
)

// The Windows service starts the binary directly and passes it no environment,
// so the agent has to configure itself from the installer's config file. That
// is what makes a hidden .vbs/.cmd wrapper unnecessary.
func TestAgentConfigReadsTheConfigFile(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".config", "hivemind")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	body := "# comment\nHIVEMIND_URL=http://h:7833\nHIVEMIND_TOKEN=tok\n" +
		"HIVEMIND_AGENT_NAME=box\nHIVEMIND_TAGS=alpha,beta\nHIVEMIND_ACCOUNT=work\n" +
		"HIVEMIND_ACCEPT_ACCOUNTS=work\nHIVEMIND_MAX_PARALLEL=3\nHIVEMIND_AUTOUPDATE=0\n"
	if err := os.WriteFile(filepath.Join(dir, "config"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	setHome(t, home)
	for _, k := range []string{
		"HIVEMIND_URL", "HIVEMIND_TOKEN", "HIVEMIND_AGENT_NAME", "HIVEMIND_TAGS",
		"HIVEMIND_ACCOUNT", "HIVEMIND_ACCEPT_ACCOUNTS", "HIVEMIND_MAX_PARALLEL", "HIVEMIND_AUTOUPDATE",
	} {
		t.Setenv(k, "")
	}

	cfg := loadAgentConfig()
	if cfg.URL != "http://h:7833" || cfg.Token != "tok" || cfg.Name != "box" {
		t.Fatalf("identity not read from the file: %+v", cfg)
	}
	if len(cfg.Tags) != 2 || cfg.Tags[0] != "alpha" {
		t.Errorf("tags = %v", cfg.Tags)
	}
	if cfg.Account != "work" || len(cfg.AcceptAccounts) != 1 {
		t.Errorf("account guard lost: account=%q accept=%v", cfg.Account, cfg.AcceptAccounts)
	}
	if cfg.MaxParallel != 3 {
		t.Errorf("max_parallel = %d, want 3", cfg.MaxParallel)
	}
	if cfg.AutoUpdate {
		t.Error("autoupdate should be off, as the file says")
	}

	// The environment still wins: a machine deliberately configured by env
	// vars must not be redirected by a config file left lying around.
	t.Setenv("HIVEMIND_AGENT_NAME", "from-env")
	t.Setenv("HIVEMIND_URL", "http://other:1")
	cfg = loadAgentConfig()
	if cfg.Name != "from-env" || cfg.URL != "http://other:1" {
		t.Errorf("the config file overrode the environment: %+v", cfg)
	}
	if cfg.Token != "tok" {
		t.Errorf("unset keys should still come from the file, got token %q", cfg.Token)
	}
}

// A machine with no config file at all still runs on environment alone.
func TestAgentConfigWithoutAFile(t *testing.T) {
	setHome(t, t.TempDir())
	t.Setenv("HIVEMIND_URL", "http://h:7833")
	t.Setenv("HIVEMIND_TOKEN", "tok")
	t.Setenv("HIVEMIND_AGENT_NAME", "")
	t.Setenv("HIVEMIND_MAX_PARALLEL", "")

	cfg := loadAgentConfig()
	if cfg.URL != "http://h:7833" {
		t.Errorf("url = %q", cfg.URL)
	}
	if cfg.MaxParallel != 1 {
		t.Errorf("max_parallel = %d, want the default 1", cfg.MaxParallel)
	}
	if !cfg.AutoUpdate {
		t.Error("autoupdate should default on")
	}
	if cfg.Name == "" {
		t.Error("name should fall back to the short hostname")
	}
}
