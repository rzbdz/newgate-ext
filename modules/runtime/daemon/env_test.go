package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// daemonEnv is where the 2026-12-07 scene is pinned: the daemon outlives the shell
// that started it, so it must not carry that shell's (possibly sshd-narrow) PATH into
// everything it later spawns. The per-user dirs are **appended** -- the environment
// still wins, and nothing that is not already on the machine is invented.

func TestDaemonEnvAppendsThePerUserDirsAfterPath(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	t.Setenv("HOME", home)
	emptyPath := filepath.Join(root, "sshd-path")
	localBin := filepath.Join(home, ".local", "bin")
	for _, d := range []string{emptyPath, localBin} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", emptyPath)
	t.Setenv("NPM_CONFIG_PREFIX", "")
	t.Setenv("npm_config_prefix", "")
	t.Setenv("NVM_DIR", filepath.Join(home, "no-such-nvm"))

	env := envMap(daemonEnv())
	got := env["PATH"]
	want := emptyPath + string(os.PathListSeparator) + localBin
	if got != want {
		t.Fatalf("PATH = %q, want %q (existing PATH first, per-user dirs after)", got, want)
	}
}

func TestDaemonEnvLeavesPathAloneWhenThereIsNothingToAdd(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", filepath.Join(root, "home")) // does not exist -> no dirs to add
	if err := os.MkdirAll(os.Getenv("HOME"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", "/usr/bin:/bin")
	t.Setenv("NPM_CONFIG_PREFIX", "")
	t.Setenv("npm_config_prefix", "")
	t.Setenv("NVM_DIR", filepath.Join(os.Getenv("HOME"), "no-such-nvm"))

	env := envMap(daemonEnv())
	if env["PATH"] != "/usr/bin:/bin" {
		t.Fatalf("PATH = %q, want it untouched", env["PATH"])
	}
}

func TestDaemonEnvCarriesExactlyOnePath(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", "/usr/bin")
	t.Setenv("NPM_CONFIG_PREFIX", "")
	t.Setenv("npm_config_prefix", "")
	if err := os.MkdirAll(filepath.Join(os.Getenv("HOME"), ".local", "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, kv := range daemonEnv() {
		if strings.HasPrefix(kv, "PATH=") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("exactly one PATH must be handed to the child, got %d", n)
	}
}

func envMap(env []string) map[string]string {
	out := make(map[string]string, len(env))
	for _, kv := range env {
		if i := strings.IndexByte(kv, '='); i > 0 {
			out[kv[:i]] = kv[i+1:]
		}
	}
	return out
}
