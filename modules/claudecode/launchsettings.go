package claudecode

// This file owns Claude Code's launch-time `--settings` channel: how feature keys are
// collected, how they are merged with a `--settings` the caller already passed, and how a
// conflict that cannot be merged is reported.
//
// Feature modules (st-webfetch.go, picker.go) contribute their own keys through
// settingsContributions; they know nothing about the flag mechanics, and this file knows
// nothing about what any key means.
//
// # Why a launch argument at all
//
// Claude Code's only writable settings source that reaches a launched session without
// touching the user's files is the `--settings` flag. Writing into ~/.claude/settings.json
// would make one client's quirk a permanent edit to the user's own config, and
// `newgate off claude` could not take it back cleanly. An argument exists for exactly the
// length of the launch.
//
// # Why `--settings` goes **first**
//
// Repeated `--settings` do not merge: the **last** one wins wholesale (verified on 2.1.332 --
// `--settings '{"env":{"A":"1"}}' --settings '{"env":{"B":"2"}}'` ends with B only). Appending
// ours last would therefore win every time -- but the trailing position is not accepted by the
// client's subcommands (`claude mcp list --settings …` answers "unknown option '--settings'",
// same build), and a leading global flag is accepted everywhere. So when the caller passed
// none, ours goes first.
//
// # When the caller already passed `--settings`
//
// Tools that drive Claude Code (Orca's model-catalog probe sends
// `--settings '{"disableAllHooks":true}'`; Orca sessions send their own settings payload)
// always carry one. Dropping our keys in that case would silently leave WebFetch broken and
// the model picker showing only built-in tiers -- exactly what happened before 2026-12-23.
// So when the caller's last `--settings` is an inline JSON object, we **merge** our keys
// into it: keys the caller wrote explicitly win, ours fill in what is missing, and the
// caller's own arguments are otherwise untouched. Only when the value is not an inline JSON
// object (a file path, or unparseable) do we leave the arguments alone and report what to
// add.
//
// The constant stays outside translated text: `skipWebFetchPreflight` / `modelPicker` /
// `--settings` are the client's own identifiers, part of the launch command line.

import (
	"encoding/json"
	"strings"

	"github.com/rzbdz/newgate-ext/modules/config/store"
	agentapi "github.com/rzbdz/newgate-ext/modules/confighook"
	i18n "github.com/rzbdz/newgate/lib/i18n"
)

// settingsFlag is Claude Code's settings flag (its own name, untranslated).
const settingsFlag = "--settings"

// settingsEntry is one key a feature wants in the launch --settings payload.
//
// The value is the JSON serialization of that key's value. Order in the payload follows the
// order contributions are appended (keep skipWebFetchPreflight before modelPicker: older
// logs and scripts expected that shape).
type settingsEntry struct {
	Key   string
	Value any
}

// settingsContributions collects the keys every feature wants on this launch.
//
// A feature returns nothing when its switch is off or it has no value (e.g. no configured
// models). A nil/absent state means "nothing set", which is "not off" - the same fail-open
// direction as every other switch lookup: do not lose a feature because a file could not be
// read.
func settingsContributions(ctx agentapi.LaunchContext) []settingsEntry {
	st := store.LoadState()
	var out []settingsEntry
	if e, ok := webFetchPreflightSetting(st); ok {
		out = append(out, e)
	}
	if e, ok := modelPickerSetting(st, ctx.Profile); ok {
		out = append(out, e)
	}
	return out
}

// settingsLaunchArgs is the launch-argument hook (see agentapi.Agent.LaunchArgs).
//
// It merges the collected keys into either a new leading `--settings` argument or the
// caller's own inline-JSON `--settings` argument. An unmergeable caller `--settings` (file
// path / unparseable) is left alone and reported through the note.
func settingsLaunchArgs(passthrough []string, ctx agentapi.LaunchContext) ([]string, string) {
	entries := settingsContributions(ctx)
	if len(entries) == 0 {
		return passthrough, ""
	}
	if hasFlag(passthrough, settingsFlag) {
		if merged, ok := mergeSettingsInto(passthrough, entries); ok {
			return merged, ""
		}
		return passthrough, settingsConflictNote(entries)
	}
	raw, err := marshalSettings(entries)
	if err != nil {
		// JSON marshalling of plain values cannot fail; fail-open nonetheless, since this
		// is the launch path and a panic here costs the user their client.
		return passthrough, ""
	}
	// Prepended, not appended: the **trailing** form breaks every subcommand
	// (`claude mcp list --settings …` -> "unknown option '--settings'", measured 2.1.332),
	// while a leading global flag is accepted everywhere.
	return append([]string{settingsFlag, raw}, passthrough...), ""
}

// marshalSettings encodes entries as one ordered JSON object.
func marshalSettings(entries []settingsEntry) (string, error) {
	var b strings.Builder
	b.WriteByte('{')
	for i, e := range entries {
		if i > 0 {
			b.WriteByte(',')
		}
		k, err := json.Marshal(e.Key)
		if err != nil {
			return "", err
		}
		v, err := json.Marshal(e.Value)
		if err != nil {
			return "", err
		}
		b.Write(k)
		b.WriteByte(':')
		b.Write(v)
	}
	b.WriteByte('}')
	return b.String(), nil
}

// mergeSettingsInto merges our entries into the caller's own --settings argument.
//
// It looks at the **last** `--settings` (repeated flags are last-wins in the client), accepts
// both `--settings <json>` and `--settings=<json>`, and only merges when that value is an
// inline JSON object. Explicit keys in the caller's object win; ours are added only when
// absent. The rest of the caller's arguments keep their order and content. Returns ok=false
// when there is no inline JSON object to merge into (e.g. a file path), so the caller can
// fall back to the conflict note.
func mergeSettingsInto(passthrough []string, entries []settingsEntry) ([]string, bool) {
	idx, eqForm := -1, false
	for i := 0; i < len(passthrough); i++ {
		switch {
		case passthrough[i] == settingsFlag && i+1 < len(passthrough):
			idx, eqForm = i, false
			i++ // skip the value
		case strings.HasPrefix(passthrough[i], settingsFlag+"="):
			idx, eqForm = i, true
		}
	}
	if idx < 0 {
		return passthrough, false
	}
	value := passthrough[idx+1]
	if eqForm {
		value = strings.TrimPrefix(passthrough[idx], settingsFlag+"=")
	}
	if !strings.HasPrefix(strings.TrimSpace(value), "{") {
		return passthrough, false
	}
	var user map[string]json.RawMessage
	if err := json.Unmarshal([]byte(value), &user); err != nil || user == nil {
		return passthrough, false
	}
	for _, e := range entries {
		if _, ok := user[e.Key]; ok {
			continue // the caller's explicit key wins
		}
		raw, err := json.Marshal(e.Value)
		if err != nil {
			return passthrough, false
		}
		user[e.Key] = raw
	}
	raw, err := json.Marshal(user)
	if err != nil {
		return passthrough, false
	}
	args := append([]string(nil), passthrough...)
	if eqForm {
		args[idx] = settingsFlag + "=" + string(raw)
	} else {
		args[idx+1] = string(raw)
	}
	return args, true
}

// settingsConflictNote explains what a caller's non-JSON `--settings` displaced. The wording
// names the concrete keys to add so the note is actionable rather than just a warning.
func settingsConflictNote(entries []settingsEntry) string {
	hasWeb, hasPicker := false, false
	for _, e := range entries {
		switch e.Key {
		case SkipWebFetchPreflight:
			hasWeb = true
		case ModelPickerSettingsKey:
			hasPicker = true
		}
	}
	switch {
	case hasWeb && hasPicker:
		return i18n.T(
			"WebFetch will fail and the model picker will only show Claude's built-in models: "+
				"you already passed --settings, and a second one replaces it instead of merging. "+
				"Add \"skipWebFetchPreflight\": true and \"modelPicker\" to your own --settings, "+
				"or run `newgate plugin {web} off` / `newgate plugin {picker} off`",
			i18n.A{"web": SwitchWebFetchPreflight, "picker": SwitchModelPicker})
	case hasWeb:
		return i18n.T(
			"WebFetch will fail: you already passed --settings, and a second one replaces it "+
				"instead of merging. Add \"skipWebFetchPreflight\": true to your own --settings, "+
				"or run `newgate plugin {switch} off`", i18n.A{"switch": SwitchWebFetchPreflight})
	default:
		return i18n.T(
			"The model picker will only show Claude's built-in models: you already passed "+
				"--settings, and a second one replaces it instead of merging. Add \"modelPicker\" "+
				"to your own --settings, or run `newgate plugin {switch} off`",
			i18n.A{"switch": SwitchModelPicker})
	}
}

// hasFlag reports whether args already carries this flag.
//
// The match is `--settings` or `--settings=...`, not a substring: an argument whose *value*
// happens to contain the word (a prompt, a file path) must not be mistaken for the flag.
func hasFlag(args []string, flag string) bool {
	for _, a := range args {
		if a == flag || strings.HasPrefix(a, flag+"=") {
			return true
		}
	}
	return false
}

// compile-time guard: the hook signature must match the client descriptor's LaunchArgs.
var _ func([]string, agentapi.LaunchContext) ([]string, string) = settingsLaunchArgs
