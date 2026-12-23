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
// This file owns only **that key and its switch**. How it rides on the `--settings` flag
// (leading position, merging with the caller's own --settings, conflict notes) is the
// shared launch-settings channel in launchsettings.go, which knows nothing about what any
// key means.

import (
	"github.com/rzbdz/newgate-ext/modules/config/domain"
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
	out = append(out, pickerSwitch())
	return append(out, webSearchSwitches()...)
}

// webFetchPreflightSetting returns this feature's launch --settings entry, or ok=false
// when its switch is off. A nil/absent state means "nothing set", which is "not off" -
// the same fail-open direction as every other switch lookup.
func webFetchPreflightSetting(st *domain.State) (settingsEntry, bool) {
	if pluginmanager.Off(st, SwitchWebFetchPreflight) {
		return settingsEntry{}, false
	}
	return settingsEntry{Key: SkipWebFetchPreflight, Value: true}, true
}
