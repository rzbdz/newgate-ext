package confighook

import (
	"os"
	"path/filepath"
	"testing"
)

// "Installed" must mean **this machine**, not "the PATH of whichever process asks".
//
// The 2026-12-07 scene: the daemon was started by a remote ssh command, inherited
// sshd's default PATH (exactly /etc/environment), and the web console greyed
// "not installed" on clients that sat in ~/.local/bin all along. The fix added a
// second half to the lookup (per-user dirs, see realBin), and these tests pin the
// three properties that make it safe: a per-user dir counts without being on PATH,
// a tool's own ExtraDirs count, and anything that leads back to newgate itself
// (our shim, a copy of it) never counts.

// isolate points HOME, NEWGATE_HOME and PATH at temp dirs so the machine's real
// installs cannot make these assertions green for the wrong reason.
func isolate(t *testing.T) (home, newgateHome string) {
	t.Helper()
	root := t.TempDir()
	home = filepath.Join(root, "home")
	newgateHome = filepath.Join(root, "ng")
	for _, d := range []string{home, newgateHome, filepath.Join(root, "empty-path")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("NEWGATE_HOME", newgateHome)
	t.Setenv("PATH", filepath.Join(root, "empty-path"))
	t.Setenv("NPM_CONFIG_PREFIX", "")
	t.Setenv("npm_config_prefix", "")
	t.Setenv("NVM_DIR", filepath.Join(home, "no-such-nvm"))
	return home, newgateHome
}

func writeExec(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestInstalledFindsAPerUserDirWithoutItBeingOnPath(t *testing.T) {
	home, _ := isolate(t)
	writeExec(t, filepath.Join(home, ".local", "bin", "tool"))

	a := &Agent{ID: "tool", Bin: []string{"tool"}}
	if !a.OnPath() {
		t.Fatal("~/.local/bin/tool exists, so the tool is on this machine even though PATH does not list that dir")
	}
}

func TestInstalledHonorsTheDescriptorsOwnExtraDirs(t *testing.T) {
	home, _ := isolate(t)
	writeExec(t, filepath.Join(home, ".tool", "bin", "tool"))

	if a := (&Agent{ID: "tool", Bin: []string{"tool"}}); a.OnPath() {
		t.Fatal("without ExtraDirs the private directory is not a guess the generic lookup makes")
	}
	a := &Agent{ID: "tool", Bin: []string{"tool"}, ExtraDirs: []string{".tool/bin"}}
	if !a.OnPath() {
		t.Fatal("the tool's own install dir should count")
	}
}

func TestTheShimAndItsCopiesNeverCountAsInstalled(t *testing.T) {
	_, newgateHome := isolate(t)

	// Our own shim dir: a link named after the tool pointing at newgate.
	shim := filepath.Join(newgateHome, "bin")
	if err := os.MkdirAll(shim, 0o755); err != nil {
		t.Fatal(err)
	}
	self := filepath.Join(t.TempDir(), "newgate")
	writeExec(t, self)
	if err := os.Symlink(self, filepath.Join(shim, "tool")); err != nil {
		t.Fatal(err)
	}
	// The shim dir is not on PATH here, so this also covers "a copy elsewhere":
	// a link left in a per-user dir that still resolves to newgate.
	home := os.Getenv("HOME")
	copyDir := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(copyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(self, filepath.Join(copyDir, "tool")); err != nil {
		t.Fatal(err)
	}

	if a := (&Agent{ID: "tool", Bin: []string{"tool"}}); a.OnPath() {
		t.Fatal("a link that resolves to newgate is our takeover, not an installed tool")
	}
}

func TestRealBinReturnsTheResolvedPath(t *testing.T) {
	home, _ := isolate(t)
	want := filepath.Join(home, ".local", "bin", "tool")
	writeExec(t, want)

	a := &Agent{ID: "tool", Bin: []string{"tool"}}
	if got := a.RealBin(); got != want {
		t.Fatalf("RealBin = %q, want %q (one lookup must answer both 'installed' and 'launch this')", got, want)
	}
}
