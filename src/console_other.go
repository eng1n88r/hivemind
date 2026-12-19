//go:build !windows

package main

// hideConsole is a Windows concern: no other platform starts a service by
// opening a console window.
func hideConsole() {}
