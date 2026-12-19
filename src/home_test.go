package main

import "testing"

// setHome points every home-directory lookup at dir for the rest of the test.
// os.UserHomeDir reads HOME on Unix but USERPROFILE on Windows, so a test that
// set only HOME redirected nothing there: the dotfiles tests then ran real
// pulls against the developer's own ~/.dotfiles.git, cycled its profile, and
// deleted files from the real home. SUDO_USER is cleared for the same reason
// -- configHomes follows it into another user's home.
func setHome(t *testing.T, dir string) {
	t.Helper()
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	t.Setenv("SUDO_USER", "")
}
