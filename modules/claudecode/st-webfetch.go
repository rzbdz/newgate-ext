package claudecode

// Claude Code's WebFetch tool asks an **Anthropic-hosted** blocklist before it fetches a page:
//
//	GET https://api.anthropic.com/api/web/domain_info?domain=<host>
//
// and refuses the fetch when that lookup cannot complete. The host is hardcoded in the
// client (measured 2026-11-27 on 2.1.332: it ignores ANTHROPIC_BASE_URL, so pointing the
// base URL at newgate does not move it). Behind a third-party upstream - the whole point of
// this distribution - that host is either blocked by the network, or reachable and then
// every hostname we fetch is handed to Anthropic. Either way every WebFetch fails with
// "Unable to verify if domain … is safe to fetch. This may be due to network restrictions
// or enterprise security policies blocking claude.ai."
//
// The client has the door: the setting `skipWebFetchPreflight: true` makes it fetch without
// the lookup (verified on 2.1.332: with it, WebFetch succeeds against api.anthropic.com
// refusing the endpoint with 403; without it, the same call fails as above). Settings
// sources carry it: `--settings <json-or-file>` (and user settings) reach the field;
// `CLAUDE_CODE_MANAGED_SETTINGS_PATH` does not (the managed lane is read separately and this
// key is not honored there), so the launch flag is the route a launcher can take without
// writing into the user's own files.
//
// # Why a launch argument and not the user's settings.json
//
// The shim takeover is deliberately "no file touched" (see modules/runtime/launch): writing
// into ~/.claude/settings.json would make one client's quirk a permanent edit to the user's
// own config, and `newgate off claude` could not take it back cleanly. An argument exists
// for exactly the length of the launch.
//
// # Why `--settings` goes **first**, and why that costs the user's own --settings a note
//
// Repeated `--settings` do not merge: the **last** one wins wholesale (verified on 2.1.332 --
// `--settings '{"env":{"A":"1"}}' --settings '{"env":{"B":"2"}}'` ends with B only). Appending
// ours last would therefore win every time -- but the trailing position is not accepted by the
// client's subcommands (`claude mcp list --settings …` answers "unknown option '--settings'",
// same build), and a leading global flag is accepted everywhere. So ours goes **first**:
// correct for every invocation, and it costs the user's own --settings nothing unless the user
// passed one too -- in which case theirs wins and this fixes nothing.
//
// # Why only when the user did not already say so
//
// If the user's own arguments already carry `--settings`, ours would be silently displaced and
// WebFetch would keep failing. That is not ours to decide, so this reports a note instead of
// pretending: the launcher prints it, the user knows exactly which key to add.
//
// The constant stays outside translated text: `skipWebFetchPreflight` / `--settings` are the
// client's own identifiers, part of the launch command line.

import (
	"encoding/json"
	"strings"

	"github.com/rzbdz/newgate-ext/modules/config/store"
	"github.com/rzbdz/newgate-ext/modules/pluginmanager"
	i18n "github.com/rzbdz/newgate/lib/i18n"
)

// SwitchWebFetchPreflight turns the WebFetch preflight skip on or off.
//
// Factory **on**: without it WebFetch cannot work at all behind a third-party upstream, and
// "every fetch fails" is not a state a user should have to discover by turning something on.
// It is DangerSafe rather than DangerQuirk: turning it off costs nothing this distribution
// can see, because the lookup it skips is an Anthropic-hosted blocklist the request does not
// depend on - the reason to turn it off is "I want the blocklist", not "it fixes a 400".
const SwitchWebFetchPreflight = "claudecode.webfetch-preflight"

// SkipWebFetchPreflight is the settings key. It is the client's own name (Claude Code's
// settings schema), so it stays untranslated.
const SkipWebFetchPreflight = "skipWebFetchPreflight"

// Switches is this module's switch point list, for module.go to register.
func Switches() []pluginmanager.Switch {
	out := []pluginmanager.Switch{
		{
			Path:  SwitchWebFetchPreflight,
			Title: i18n.T("WebFetch: skip the Anthropic domain check", nil),
			Why: i18n.T("turned off, WebFetch asks api.anthropic.com before fetching a page, as the "+
				"client does on its own. Behind a third-party upstream that host is usually "+
				"blocked, and then every WebFetch fails with \"Unable to verify if domain … "+
				"is safe to fetch\"; where it is reachable, every fetched hostname is sent "+
				"there", nil),
			Danger:  pluginmanager.DangerSafe,
			Default: true,
		},
	}
	return append(out, webSearchSwitches()...)
}

// skipPreflight is the launch-argument hook (see agentapi.Agent.LaunchArgs).
//
// A nil/absent state means "nothing set", which is "not off" - the same fail-open
// direction as every other switch lookup: do not lose WebFetch because a file could not
// be read.
func skipPreflight(passthrough []string) ([]string, string) {
	if pluginmanager.Off(store.LoadState(), SwitchWebFetchPreflight) {
		return passthrough, ""
	}
	if hasFlag(passthrough, "--settings") {
		return passthrough, i18n.T(
			"WebFetch will fail: you already passed --settings, and a second one replaces it "+
				"instead of merging. Add \"skipWebFetchPreflight\": true to your own --settings, "+
				"or run `newgate plugin {switch} off`", i18n.A{"switch": SwitchWebFetchPreflight})
	}
	raw, err := json.Marshal(map[string]bool{SkipWebFetchPreflight: true})
	if err != nil {
		// json.Marshal of a map[string]bool cannot fail; fail-open nonetheless, since this is
		// the launch path and a panic here costs the user their client.
		return passthrough, ""
	}
	// Prepended, not appended: the **trailing** form breaks every subcommand
	// (`claude mcp list --settings …` -> "unknown option '--settings'", measured 2.1.332),
	// while a leading global flag is accepted everywhere. The cost is that a user's own
	// --settings, which would otherwise sit later and win, cannot be merged with ours -
	// that case is handled above, by saying so instead of silently losing either one.
	return append([]string{"--settings", string(raw)}, passthrough...), ""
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
