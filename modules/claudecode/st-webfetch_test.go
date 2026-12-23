package claudecode

import (
	"encoding/json"
	"strings"
	"testing"

	agentapi "github.com/rzbdz/newgate-ext/modules/confighook"
	"github.com/rzbdz/newgate-ext/modules/pluginmanager"
	"github.com/rzbdz/newgate-ext/testing/testkit"
)

// The WebFetch preflight (st-webfetch.go) has three things that can break silently:
// the flag is not appended at all, it is appended in a place where a later customer
// argument wins, or it is appended twice. The first two look like "Claude Code's
// WebFetch is broken" several layers away, so each is pinned here.

// launchCtx is the default (unpinned) launch context for hook tests.
func launchCtx() agentapi.LaunchContext { return agentapi.LaunchContext{} }

// settingsOf pulls the JSON value that follows the last --settings in args.
func settingsOf(t *testing.T, args []string) map[string]any {
	t.Helper()
	value := ""
	for i := 0; i < len(args); i++ {
		if args[i] == "--settings" && i+1 < len(args) {
			value = args[i+1]
		}
	}
	if value == "" {
		t.Fatalf("no --settings <json> in %v", args)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(value), &m); err != nil {
		t.Fatalf("--settings value is not JSON: %q: %v", value, err)
	}
	return m
}

func TestWebFetchPreflightIsSkippedByDefault(t *testing.T) {
	testkit.Sandbox(t)
	args, note := settingsLaunchArgs([]string{"--resume", "abc"}, launchCtx())
	if note != "" {
		t.Fatalf("nothing to warn about, got %q", note)
	}
	if got := settingsOf(t, args)[SkipWebFetchPreflight]; got != true {
		t.Fatalf("%s = %v, want true (the client refuses every fetch without it)", SkipWebFetchPreflight, got)
	}
	// The user's own arguments must survive untouched, and in order.
	if len(args) != 4 || args[2] != "--resume" || args[3] != "abc" {
		t.Fatalf("the user's arguments were rewritten: %v", args)
	}
}

// TestWebFetchPreflightGoesFirst: a global flag must **lead** the command line.
// The trailing position is rejected by the client's subcommands ("unknown option
// --settings" on `claude mcp list`, measured 2.1.332), and the launcher cannot know
// which shape a call will take.
func TestWebFetchPreflightGoesFirst(t *testing.T) {
	testkit.Sandbox(t)
	args, _ := settingsLaunchArgs([]string{"--resume", "abc"}, launchCtx())
	if len(args) < 2 || args[0] != "--settings" {
		t.Fatalf("--settings should lead the command line: %v", args)
	}
	// And the user's own arguments keep their order after it.
	if args[2] != "--resume" || args[3] != "abc" {
		t.Fatalf("the user's arguments were reordered: %v", args)
	}
}

// TestWebFetchPreflightDoesNotDoubleAdd: one flag, one value, whatever the user's arguments.
func TestWebFetchPreflightDoesNotDoubleAdd(t *testing.T) {
	testkit.Sandbox(t)
	args, _ := settingsLaunchArgs([]string{"--verbosity", "debug"}, launchCtx())
	n := 0
	for _, a := range args {
		if a == "--settings" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("expected exactly one --settings, got %d in %v", n, args)
	}
}

// TestWebFetchPreflightMergesIntoUserSettings: tools that drive Claude Code (Orca's model
// probe, desktop sessions) always pass their own inline --settings JSON. Our keys must be
// merged into that object instead of being dropped; keys the user wrote explicitly win.
func TestWebFetchPreflightMergesIntoUserSettings(t *testing.T) {
	testkit.Sandbox(t)
	userArgs := []string{"--settings", `{"theme":"dark"}`}
	args, note := settingsLaunchArgs(userArgs, launchCtx())
	if note != "" {
		t.Fatalf("inline JSON --settings should be merged, got note %q", note)
	}
	m := settingsOf(t, args)
	if got := m[SkipWebFetchPreflight]; got != true {
		t.Errorf("%s = %v, want true (merged into the user's settings)", SkipWebFetchPreflight, got)
	}
	if got := m["theme"]; got != "dark" {
		t.Errorf("the user's own keys must survive the merge: %v", m)
	}
	if len(args) != 2 || args[0] != "--settings" {
		t.Fatalf("the user's single --settings must be rewritten in place: %v", args)
	}
}

// TestModelPickerMergesIntoUserSettings: Orca's probe sends `--settings
// '{"disableAllHooks":true}'`; the picker rows must be merged into it (and the user's
// disableAllHooks kept), otherwise the GUI never sees concrete models.
func TestModelPickerMergesIntoUserSettings(t *testing.T) {
	testkit.Sandbox(t)
	writeConfig(t)
	args, note := settingsLaunchArgs([]string{"--settings", `{"disableAllHooks":true}`}, launchCtx())
	if note != "" {
		t.Fatalf("unexpected note: %q", note)
	}
	if len(args) != 2 || args[0] != "--settings" {
		t.Fatalf("expected one rewritten --settings, got %v", args)
	}
	m := settingsOf(t, args)
	if m["disableAllHooks"] != true {
		t.Errorf("user's disableAllHooks must be kept: %v", m)
	}
	mp := pickerOf(t, args)
	seen := map[string]bool{}
	for _, o := range mp.Options {
		seen[o.Model] = true
	}
	for _, want := range []string{"deepseek-flash", "glm-5.3"} {
		if !seen[want] {
			t.Errorf("merged picker is missing %q: %+v", want, mp.Options)
		}
	}
}

// TestWebFetchPreflightReportsConflict: when the user's --settings is not inline JSON
// (a file path), it cannot be merged. The arguments are left alone and a note tells the
// user what to add.
func TestWebFetchPreflightReportsConflict(t *testing.T) {
	testkit.Sandbox(t)
	userArgs := []string{"--settings", "/tmp/user-settings.json"}
	args, note := settingsLaunchArgs(userArgs, launchCtx())
	if note == "" {
		t.Fatal("a non-inline --settings was passed; the conflict must be reported, not swallowed")
	}
	if !strings.Contains(note, "skipWebFetchPreflight") {
		t.Errorf("the note should name the exact setting to add, got %q", note)
	}
	if !strings.Contains(note, "newgate plugin") {
		t.Errorf("the note should say how to turn it off, got %q", note)
	}
	if len(args) != 2 || args[0] != "--settings" || args[1] != "/tmp/user-settings.json" {
		t.Fatalf("the user's own arguments must be left alone: %v", args)
	}
}

// TestWebFetchPreflightRespectsTheSwitch: `newgate plugin claudecode.webfetch-preflight off`
// stops the argument from being added (the user is then asking for the client's own
// behavior, and the note must not nag either).
func TestWebFetchPreflightRespectsTheSwitch(t *testing.T) {
	testkit.Sandbox(t)
	cfg := pluginmanager.Config{Off: map[string]pluginmanager.Entry{
		SwitchWebFetchPreflight: {},
	}}
	raw, err := cfg.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	writeState(t, map[string]any{pluginmanager.StateKey: json.RawMessage(raw)})

	args, note := settingsLaunchArgs([]string{"--resume", "abc"}, launchCtx())
	if note != "" {
		t.Errorf("switch off: no note expected, got %q", note)
	}
	if len(args) != 2 || args[0] != "--resume" {
		t.Fatalf("switch off: arguments must pass through untouched, got %v", args)
	}
}

// TestHasFlagDoesNotMatchValues: a prompt or a path that merely mentions the flag is not
// the flag. Mistaking it would turn a working launch into "WebFetch will fail" noise.
func TestHasFlagDoesNotMatchValues(t *testing.T) {
	if hasFlag([]string{"explain --settings to me"}, "--settings") {
		t.Error("a value containing the word is not the flag")
	}
	if !hasFlag([]string{"--settings=/tmp/x.json"}, "--settings") {
		t.Error("the --settings=value form is the flag")
	}
	if !hasFlag([]string{"--settings", "/tmp/x.json"}, "--settings") {
		t.Error("the --settings value form is the flag")
	}
}
