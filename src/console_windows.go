//go:build windows

package main

import (
	"log"
	"os"
	"path/filepath"
	"syscall"
	"unsafe"
)

// maxAgentLogBytes caps the log the service writes. The .cmd wrapper this
// replaced appended forever; a laptop running for months should not fill a
// disk with it.
const maxAgentLogBytes = 8 << 20

const swHide = 0

// hideConsole hides the console window this process was given, so the agent
// can be started at logon without one appearing.
//
// The scheduled task now starts the agent under `conhost --headless`, which
// allocates a console with no window: GetConsoleWindow returns 0 and there is
// nothing to hide. The flag stays because redirectLogToFile is the other half
// of its job, and because a task registered by an older installer still starts
// the .exe directly, with a real window to hide.
//
// It replaces a hidden .vbs run through wscript, whose only job was the same
// thing, and which is also exactly the shape of malware persistence, so
// antivirus software can quarantine it and stop the agent from starting.
//
// It hides the window rather than calling FreeConsole. Freeing the console
// detaches the process from it, and a process launched by Task Scheduler does
// not survive that. Hiding leaves everything attached and merely invisible.
//
// It also refuses to act when the console is shared. Someone running
// `hivemind agent -hide-console` from their own terminal must not have that
// terminal hidden out from under them; the flag is meant for the scheduled
// task, where the console belongs to us alone.
func hideConsole() {
	redirectLogToFile()

	kernel32 := syscall.NewLazyDLL("kernel32.dll")
	getConsoleWindow := kernel32.NewProc("GetConsoleWindow")
	getProcessList := kernel32.NewProc("GetConsoleProcessList")

	var pids [4]uint32
	n, _, _ := getProcessList.Call(uintptr(unsafe.Pointer(&pids[0])), uintptr(len(pids)))
	if n != 1 {
		log.Printf("leaving the console alone: %d processes share it", n)
		return
	}
	hwnd, _, _ := getConsoleWindow.Call()
	if hwnd == 0 {
		return // no console to hide, which is fine
	}
	showWindow := syscall.NewLazyDLL("user32.dll").NewProc("ShowWindow")
	_, _, _ = showWindow.Call(hwnd, swHide)
}

// redirectLogToFile gives the log somewhere readable once the window is gone.
func redirectLogToFile() {
	exe, err := selfPath()
	if err != nil {
		return
	}
	path := filepath.Join(filepath.Dir(exe), "agent.log")
	if st, err := os.Stat(path); err == nil && st.Size() > maxAgentLogBytes {
		_ = os.Remove(path)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	log.SetOutput(f)
	os.Stdout, os.Stderr = f, f
}
