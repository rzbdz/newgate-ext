package claudecode

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	agentapi "github.com/rzbdz/newgate-ext/modules/confighook"
	"github.com/rzbdz/newgate-ext/modules/pluginmanager"
	"github.com/rzbdz/newgate-ext/testing/testkit"
)

// writeConfig lays down a profile/provider pair in the sandbox for picker tests.
func writeConfig(t *testing.T) {
	t.Helper()
	dir := os.Getenv("NEWGATE_HOME")
	write := func(rel, body string) {
		t.Helper()
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("providers.json", `{"providers":{
		"ds":{"base_url":"http://x/v1","api_key":"k","models":["deepseek-chat"]},
		"glm":{"base_url":"http://x/v1","api_key":"k"}
	}}`)
	write("mappings/main.json", `{"name":"main","priority":10,"roles":{
		"normal":"ds/deepseek-flash","mid":"glm/glm-5.3"}}`)
	write("state.json", `{"default_profile":"main","port":8899}`)
}

func pickerOf(t *testing.T, args []string) *modelPickerSettings {
	t.Helper()
	v, ok := settingsOf(t, args)[ModelPickerSettingsKey]
	if !ok {
		t.Fatalf("--settings has no %s key: %v", ModelPickerSettingsKey, args)
	}
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var mp modelPickerSettings
	if err := json.Unmarshal(raw, &mp); err != nil {
		t.Fatalf("modelPicker is not the client shape: %v (%s)", err, raw)
	}
	return &mp
}

func TestModelPickerListsConfiguredModels(t *testing.T) {
	testkit.Sandbox(t)
	writeConfig(t)
	args, note := settingsLaunchArgs(nil, launchCtx())
	if note != "" {
		t.Fatalf("unexpected note: %q", note)
	}
	mp := pickerOf(t, args)
	if mp.ReplaceBuiltInOptions {
		t.Error("built-in tier rows must stay (replaceBuiltInOptions=false)")
	}
	byModel := map[string]modelPickerOption{}
	for _, o := range mp.Options {
		byModel[o.Model] = o
	}
	for _, want := range []string{"deepseek-flash", "glm-5.3", "deepseek-chat"} {
		if _, ok := byModel[want]; !ok {
			t.Errorf("picker is missing %q: %+v", want, mp.Options)
		}
	}
	// The picker's label is the model id itself; the description says where it comes from.
	if byModel["deepseek-flash"].Description == "" || !strings.Contains(byModel["deepseek-flash"].Description, "ds") {
		t.Errorf("description should name the provider, got %q", byModel["deepseek-flash"].Description)
	}
	if byModel["deepseek-chat"].Description == "" || !strings.Contains(byModel["deepseek-chat"].Description, "ds") {
		t.Errorf("provider-declared model needs a description naming the provider, got %q",
			byModel["deepseek-chat"].Description)
	}
	// The same payload still carries the WebFetch skip.
	if got := settingsOf(t, args)[SkipWebFetchPreflight]; got != true {
		t.Errorf("skipWebFetchPreflight = %v, want true", got)
	}
}

// TestModelPickerFollowsConfigLive: the rows are computed on each launch, so a config change
// shows up in the next session without touching a file or restarting anything.
func TestModelPickerFollowsConfigLive(t *testing.T) {
	testkit.Sandbox(t)
	writeConfig(t)
	before := pickerOf(t, mustLaunch(t))
	if err := os.WriteFile(filepath.Join(os.Getenv("NEWGATE_HOME"), "mappings", "extra.json"),
		[]byte(`{"name":"extra","priority":20,"roles":{"light":"glm/glm-4.5-air"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	after := pickerOf(t, mustLaunch(t))
	has := func(p *modelPickerSettings, m string) bool {
		for _, o := range p.Options {
			if o.Model == m {
				return true
			}
		}
		return false
	}
	if has(before, "glm-4.5-air") {
		t.Fatal("test premise failed: extra profile was already present")
	}
	if !has(after, "glm-4.5-air") {
		t.Error("a model added to the config should appear in the next launch's picker")
	}
}

func mustLaunch(t *testing.T) []string {
	t.Helper()
	args, _ := settingsLaunchArgs(nil, launchCtx())
	return args
}

// TestModelPickerTierNamesStayBuiltIn: a model whose name equals a tier is left to Claude
// Code's built-in row; adding a duplicate would show two rows that mean the same request.
func TestModelPickerTierNamesStayBuiltIn(t *testing.T) {
	testkit.Sandbox(t)
	dir := os.Getenv("NEWGATE_HOME")
	if err := os.MkdirAll(filepath.Join(dir, "mappings"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "providers.json"),
		[]byte(`{"providers":{"p":{"base_url":"http://x/v1","api_key":"k"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// A provider declares a model literally named `normal` -- that collides with the tier.
	if err := os.WriteFile(filepath.Join(dir, "mappings", "p.json"),
		[]byte(`{"name":"p","roles":{"normal":"p/normal","mid":"p/real-model"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	mp := pickerOf(t, mustLaunch(t))
	for _, o := range mp.Options {
		if o.Model == "normal" {
			t.Errorf("tier name %q must not be a concrete picker row", o.Model)
		}
	}
}

// TestModelPickerSwitchOffKeepsWebFetch: the two settings in the merged payload are
// independent switches. Turning the picker off must still inject skipWebFetchPreflight, and
// turning both off must produce no --settings at all.
func TestModelPickerSwitchOffKeepsWebFetch(t *testing.T) {
	testkit.Sandbox(t)
	writeConfig(t)
	writeState(t, map[string]any{pluginmanager.StateKey: json.RawMessage(
		`{"off":{"` + SwitchModelPicker + `":{}}}`)})
	args, _ := settingsLaunchArgs(nil, launchCtx())
	if _, ok := settingsOf(t, args)[ModelPickerSettingsKey]; ok {
		t.Error("picker switch off, but modelPicker is still in --settings")
	}
	if got := settingsOf(t, args)[SkipWebFetchPreflight]; got != true {
		t.Errorf("WebFetch skip must remain when only the picker switch is off: %v", got)
	}

	writeState(t, map[string]any{pluginmanager.StateKey: json.RawMessage(
		`{"off":{"` + SwitchModelPicker + `":{},"` + SwitchWebFetchPreflight + `":{}}}`)})
	args, note := settingsLaunchArgs(nil, launchCtx())
	if len(args) != 0 || note != "" {
		t.Errorf("both switches off: no --settings and no note expected, got args=%v note=%q", args, note)
	}
}

func TestModelPickerNoModelsAddsNothing(t *testing.T) {
	testkit.Sandbox(t)
	// No providers/profiles at all: WebFetch skip alone stays, no empty modelPicker object.
	args, _ := settingsLaunchArgs(nil, launchCtx())
	if _, ok := settingsOf(t, args)[ModelPickerSettingsKey]; ok {
		t.Errorf("no configured models should add no modelPicker key, got %v", args)
	}
}

// TestModelPickerPinnedProfileListsOnlyItsOwnBindings: a launch pinned to a profile
// (`--profile=main`) may only route that profile's bindings, so the picker must not offer
// other profiles' models or provider-declared models that no profile binds.
func TestModelPickerPinnedProfileListsOnlyItsOwnBindings(t *testing.T) {
	testkit.Sandbox(t)
	writeConfig(t)
	if err := os.WriteFile(filepath.Join(os.Getenv("NEWGATE_HOME"), "mappings", "extra.json"),
		[]byte(`{"name":"extra","priority":20,"roles":{"light":"glm/glm-4.5-air"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	args, _ := settingsLaunchArgs(nil, agentapi.LaunchContext{Profile: "main"})
	mp := pickerOf(t, args)
	got := map[string]bool{}
	for _, o := range mp.Options {
		got[o.Model] = true
	}
	for _, want := range []string{"deepseek-flash", "glm-5.3"} {
		if !got[want] {
			t.Errorf("pinned picker is missing %q: %+v", want, mp.Options)
		}
	}
	for _, not := range []string{"glm-4.5-air", "deepseek-chat"} {
		if got[not] {
			t.Errorf("pinned picker must not list %q: %+v", not, mp.Options)
		}
	}
}

func TestModelPickerMergeRespectsUserKeys(t *testing.T) {
	testkit.Sandbox(t)
	writeConfig(t)
	// The user's own modelPicker wins; ours is not merged over it.
	args, note := settingsLaunchArgs([]string{"--settings", `{"modelPicker":{"replaceBuiltInOptions":true,"options":[{"model":"mine","label":"mine"}]}}`}, launchCtx())
	if note != "" {
		t.Fatalf("unexpected note: %q", note)
	}
	mp := pickerOf(t, args)
	if !mp.ReplaceBuiltInOptions || len(mp.Options) != 1 || mp.Options[0].Model != "mine" {
		t.Errorf("the user's explicit modelPicker must win, got %+v", mp)
	}
	if got := settingsOf(t, args)[SkipWebFetchPreflight]; got != true {
		t.Errorf("missing keys should still be merged in: %v", got)
	}
}

func TestModelPickerConflictNoteNamesIt(t *testing.T) {
	testkit.Sandbox(t)
	writeConfig(t)
	args, note := settingsLaunchArgs([]string{"--settings", "/tmp/user-settings.json"}, launchCtx())
	if note == "" || !strings.Contains(note, "modelPicker") {
		t.Errorf("a file-path --settings conflict should mention modelPicker: %q", note)
	}
	if len(args) != 2 || args[1] != "/tmp/user-settings.json" {
		t.Fatalf("the user's --settings must be left alone: %v", args)
	}
}

// TestModelPickerFollowsFallbackOff: with `newgate fallback off` a concrete model picked in
// the picker still resolves to that model even when its profile is not the active one (the
// 2026-12-29 incident), so the picker must keep listing every profile's concrete models.
// `--profile` (explicit pin) still restricts the list to that profile's bindings.
func TestModelPickerFollowsFallbackOff(t *testing.T) {
	testkit.Sandbox(t)
	writeConfig(t)
	// A second profile whose model is not in the active (main) profile.
	if err := os.WriteFile(filepath.Join(os.Getenv("NEWGATE_HOME"), "mappings", "extra.json"),
		[]byte(`{"name":"extra","priority":20,"roles":{"mid":"glm/glm-4.5-air"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// fallback off in state.json's gateway section.
	writeState(t, map[string]any{"gateway": map[string]any{"fallback": false}})
	mp := pickerOf(t, mustLaunch(t))
	has := map[string]bool{}
	for _, o := range mp.Options {
		has[o.Model] = true
	}
	if !has["glm-4.5-air"] {
		t.Errorf("fallback off: a model bound in another profile must stay listed (it is routable): %+v", mp.Options)
	}
	if !has["deepseek-flash"] {
		t.Errorf("active profile's model missing: %+v", mp.Options)
	}
}
