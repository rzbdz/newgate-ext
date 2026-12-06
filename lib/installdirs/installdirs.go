// Package installdirs names the well-known per-user directories where package
// managers and native installers put executables.
//
// # Why it exists
//
// "Is this client installed" must not depend on **which process asks**. The daemon
// is started from whatever shell last ran `newgate start`: a remote
// `ssh host newgate upgrade` inherits sshd's default PATH (what /etc/environment
// says), which has none of the per-user directories a login shell adds. Measured
// 2026-12-07: the daemon's PATH was exactly /etc/environment while ~/.local/bin/claude
// and the npm global dirs existed, so the web console greyed "not installed" on every
// client that was plainly installed -- the console was reading the daemon's PATH.
//
// So the lookup gets a second half: places that do not depend on the environment at
// all. They are tried **after** PATH (what the environment says still wins), and only
// directories that exist are returned, so callers may also append the result to a
// child's PATH without polluting it.
//
// # What belongs here, and what does not
//
// Only interpreter / package-manager ecosystem layout: python's ~/.local, npm's global
// prefix, node version managers (nvm / fnm / volta), bun, pnpm. A single tool's private
// directory (opencode's ~/.opencode/bin, Claude Code's ~/.claude/local) is that client
// module's knowledge and is declared on its descriptor instead (see
// confighook.Agent.ExtraDirs).
//
// No subprocess is spawned: this is asked on paths that are polled (the console's card
// state, every snapshot), and running `npm prefix -g` there would cost a process per
// poll. Reading files and the environment is enough for the layouts that are standard.
package installdirs

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// UserBinDirs returns the existing per-user bin directories, in a stable order:
// ~/.local/bin first, then npm's global prefixes, then the node version managers,
// then the remaining ecosystem defaults. Duplicates (e.g. an npm prefix that is also
// a node version's bin) are removed. Only directories are returned -- an entry that
// does not exist on this machine is simply not there.
func UserBinDirs() []string {
	home := homeDir()
	var dirs []string
	// pipx, and the native installers of several CLIs (Claude Code among them).
	dirs = append(dirs, filepath.Join(home, ".local", "bin"))
	// npm's global prefix, when the user (or the installer) said where it is. The two
	// spellings are both real: the environment variable is upper-cased by npm itself
	// but lower-cased by some wrappers.
	for _, env := range []string{"NPM_CONFIG_PREFIX", "npm_config_prefix"} {
		if p := strings.TrimSpace(os.Getenv(env)); p != "" {
			dirs = append(dirs, filepath.Join(p, "bin"))
		}
	}
	dirs = append(dirs,
		filepath.Join(home, ".npm-global", "bin"),
		filepath.Join(home, ".bun", "bin"),
		filepath.Join(home, ".volta", "bin"),
		filepath.Join(home, ".local", "share", "pnpm"),
	)
	dirs = append(dirs, nodeVersionBins(home)...)
	dirs = append(dirs, npmGlobalBin(home, dirs)...)
	return existing(dirs)
}

// npmGlobalBin finds npm's global bin dir from **the node it is installed with**.
//
// This is the layout that made opencode invisible on this machine (2026-12-07):
// node is ~/.local/bin/node -> ~/.hermes/node/bin/node, npm's built-in default prefix
// is the directory *above* node's bin, and `npm i -g` puts executables in <prefix>/bin
// -- i.e. next to node. No npmrc and no environment variable names it; only the node
// binary's own location does.
//
// It is derived, not assumed: find `node` in PATH or in the per-user dirs already
// collected, resolve the symlink to where node really lives, and take its directory.
// A `prefix=` in npmrc (user or node's own etc/npmrc) wins when present.
func npmGlobalBin(home string, known []string) []string {
	var out []string
	nodeDir := findDirWith("node", append(filepath.SplitList(os.Getenv("PATH")), known...))
	if nodeDir == "" {
		return nil
	}
	real := nodeDir
	if r, err := filepath.EvalSymlinks(filepath.Join(nodeDir, "node")); err == nil {
		real = filepath.Dir(r)
	}
	if p := npmrcPrefix(filepath.Join(home, ".npmrc")); p != "" {
		out = append(out, filepath.Join(p, "bin"))
	}
	// node's own etc/npmrc, when the install has one (<prefix>/etc/npmrc, where node's
	// bin is <prefix>/bin).
	if p := npmrcPrefix(filepath.Join(filepath.Dir(real), "etc", "npmrc")); p != "" {
		out = append(out, filepath.Join(p, "bin"))
	}
	out = append(out, real)
	return out
}

// findDirWith returns the first directory in dirs holding an executable `name`.
func findDirWith(name string, dirs []string) string {
	for _, d := range dirs {
		if d == "" {
			continue
		}
		p := filepath.Join(d, name)
		if info, err := os.Stat(p); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return d
		}
	}
	return ""
}

// npmrcPrefix reads `prefix=` out of an npmrc file (npm's format: key=value lines,
// `;`/`#` comments). Empty when absent or unreadable -- a missing npmrc is normal.
func npmrcPrefix(file string) string {
	b, err := os.ReadFile(file)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if k, v, ok := strings.Cut(line, "="); ok && strings.TrimSpace(k) == "prefix" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// nodeVersionBins lists the node version managers' bin dirs (nvm, fnm). Volta has a
// single shim dir and is handled above.
func nodeVersionBins(home string) []string {
	nvm := strings.TrimSpace(os.Getenv("NVM_DIR"))
	if nvm == "" {
		nvm = filepath.Join(home, ".nvm")
	}
	patterns := []string{
		filepath.Join(nvm, "versions", "node", "*", "bin"),
		filepath.Join(home, ".local", "share", "fnm", "node-versions", "*", "installation", "bin"),
	}
	var out []string
	for _, pat := range patterns {
		matches, err := filepath.Glob(pat)
		if err != nil {
			continue
		}
		sort.Strings(matches) // deterministic, whatever the directory order happens to be
		out = append(out, matches...)
	}
	return out
}

// existing drops entries that are not directories and duplicates (by cleaned path),
// keeping the first occurrence.
func existing(dirs []string) []string {
	seen := make(map[string]bool, len(dirs))
	out := make([]string, 0, len(dirs))
	for _, d := range dirs {
		if d == "" {
			continue
		}
		clean := filepath.Clean(d)
		if seen[clean] {
			continue
		}
		seen[clean] = true
		if info, err := os.Stat(clean); err == nil && info.IsDir() {
			out = append(out, clean)
		}
	}
	return out
}

// homeDir is the user's home (the same fallback as modules/config/paths: "."), without
// importing that package -- lib is a leaf and does not depend on modules.
func homeDir() string {
	h, err := os.UserHomeDir()
	if err != nil || h == "" {
		return "."
	}
	return h
}
