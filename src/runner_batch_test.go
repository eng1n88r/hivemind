package main

import (
	"os"
	"path/filepath"
	"testing"
)

// The Windows shell runner stages the prompt as a batch file because a
// `cmd /C` command line mangles quotes and truncates at the first newline.
func TestWriteBatchScript(t *testing.T) {
	path, cleanup, err := writeBatchScript("echo \"hello world\"\nnode -e \"console.log(1+1)\"")
	if err != nil {
		t.Fatalf("writeBatchScript: %v", err)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read script: %v", err)
	}
	want := "@echo off\r\necho \"hello world\"\r\nnode -e \"console.log(1+1)\"\r\n"
	if string(body) != want {
		t.Errorf("script = %q, want %q", body, want)
	}
	if filepath.Ext(path) != ".cmd" {
		t.Errorf("extension = %q, want .cmd", filepath.Ext(path))
	}
	cleanup()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("script survived cleanup: %v", err)
	}
}
