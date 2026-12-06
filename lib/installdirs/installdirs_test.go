package installdirs

import (
	"os"
	"path/filepath"
	"testing"
)

// The whole point of this package is that "installed" does not depend on the
// caller's PATH (see the package doc and the 2026-12-07 scene). These tests pin the
// two properties that make it safe to consult unconditionally: only existing
// directories are returned, and the npm prefix the user configured is honored.

func TestOnlyExistingDirsAreReturned(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("NPM_CONFIG_PREFIX", "")
	t.Setenv("npm_config_prefix", "")
	t.Setenv("NVM_DIR", filepath.Join(home, "no-such-nvm"))
	// Seal PATH: the machine running the test usually has a real node in ~/.local/bin,
	// and npm's global bin would then be derived from it (see npmGlobalBin) -- that is
	// correct behaviour, but it defeats "an empty home yields nothing".
	emptyPath := t.TempDir()
	t.Setenv("PATH", emptyPath)

	// Nothing installed: an empty home yields nothing, and crucially no error.
	if got := UserBinDirs(); len(got) != 0 {
		t.Fatalf("an empty home should yield no dirs, got %v", got)
	}

	localBin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(localBin, 0o755); err != nil {
		t.Fatal(err)
	}
	// A **file** of the same name is not a directory and must not be handed out.
	if err := os.WriteFile(filepath.Join(home, ".bun"), []byte("not a dir"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := UserBinDirs()
	if len(got) != 1 || got[0] != localBin {
		t.Fatalf("expected only %s, got %v", localBin, got)
	}
}

func TestNpmPrefixAndNodeVersionsAreIncluded(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", t.TempDir()) // sealed; the npm prefix below is what we assert on

	prefix := filepath.Join(home, "npm-prefix")
	nvm := filepath.Join(home, "custom-nvm")
	t.Setenv("NPM_CONFIG_PREFIX", prefix)
	t.Setenv("npm_config_prefix", "")
	t.Setenv("NVM_DIR", nvm)

	nvmBin := filepath.Join(nvm, "versions", "node", "v22.1.0", "bin")
	for _, d := range []string{filepath.Join(prefix, "bin"), nvmBin} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	got := UserBinDirs()
	want := map[string]bool{filepath.Join(prefix, "bin"): false, nvmBin: false}
	for _, d := range got {
		if _, ok := want[d]; ok {
			want[d] = true
		}
	}
	for d, seen := range want {
		if !seen {
			t.Errorf("%s should be in the lookup, got %v", d, got)
		}
	}
	// Stable order: a page that jumps its rows around is the thing the UI avoids too.
	if len(got) > 1 && got[0] != filepath.Join(prefix, "bin") {
		t.Errorf("the npm prefix comes before the node versions, got %v", got)
	}
}

func TestDuplicatesAreRemoved(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", t.TempDir()) // sealed; only the paths set up here matter
	// An npm prefix that is also a node version's bin (the common nvm setup): it must
	// appear once, not twice.
	bin := filepath.Join(home, ".nvm", "versions", "node", "v22.1.0", "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NPM_CONFIG_PREFIX", filepath.Join(home, ".nvm", "versions", "node", "v22.1.0"))
	t.Setenv("npm_config_prefix", "")
	t.Setenv("NVM_DIR", filepath.Join(home, ".nvm"))

	seen := map[string]int{}
	for _, d := range UserBinDirs() {
		seen[d]++
	}
	if seen[bin] != 1 {
		t.Fatalf("%s should appear exactly once, got %d (%v)", bin, seen[bin], UserBinDirs())
	}
}

// TestNpmGlobalBinIsDerivedFromNode: the layout that made opencode invisible on this
// machine (2026-12-07) -- node at <prefix>/bin/node, npm's default prefix being the
// directory above node's bin, no npmrc and no environment variable naming it. The
// derivation must follow the node symlink to where node really lives.
func TestNpmGlobalBinIsDerivedFromNode(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("NPM_CONFIG_PREFIX", "")
	t.Setenv("npm_config_prefix", "")
	t.Setenv("NVM_DIR", filepath.Join(home, "no-such-nvm"))

	nodePrefixBin := filepath.Join(home, ".hermes", "node", "bin")
	localBin := filepath.Join(home, ".local", "bin")
	for _, d := range []string{nodePrefixBin, localBin} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeExec(t, filepath.Join(nodePrefixBin, "node"))
	// The user's shell finds node through ~/.local/bin, a symlink into the real prefix.
	if err := os.Symlink(filepath.Join(nodePrefixBin, "node"), filepath.Join(localBin, "node")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", localBin)

	got := UserBinDirs()
	if !contains(got, nodePrefixBin) {
		t.Fatalf("npm's global bin (next to the real node) should be in the lookup, got %v", got)
	}
}

// TestNpmrcPrefixWins: an explicit `prefix=` in ~/.npmrc (npm's own config) is used
// even when node lives elsewhere.
func TestNpmrcPrefixWins(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("NPM_CONFIG_PREFIX", "")
	t.Setenv("npm_config_prefix", "")
	t.Setenv("NVM_DIR", filepath.Join(home, "no-such-nvm"))

	nodeBin := filepath.Join(home, "somewhere", "bin")
	custom := filepath.Join(home, "custom-prefix")
	for _, d := range []string{nodeBin, filepath.Join(custom, "bin")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeExec(t, filepath.Join(nodeBin, "node"))
	t.Setenv("PATH", nodeBin)
	if err := os.WriteFile(filepath.Join(home, ".npmrc"),
		[]byte("registry=https://example.invalid\nprefix = "+custom+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	got := UserBinDirs()
	if !contains(got, filepath.Join(custom, "bin")) {
		t.Fatalf("the npmrc prefix should be honored, got %v", got)
	}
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

func contains(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}
