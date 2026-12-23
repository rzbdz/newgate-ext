package claudecode

import (
	"strings"

	"github.com/rzbdz/newgate-ext/modules/config/domain"
	"github.com/rzbdz/newgate-ext/modules/config/resolve"
	"github.com/rzbdz/newgate-ext/modules/config/store"
	"github.com/rzbdz/newgate-ext/modules/pluginmanager"
	i18n "github.com/rzbdz/newgate/lib/i18n"
)

// This file builds the `modelPicker` settings object the launcher hands to Claude Code
// through --settings (see st-webfetch.go for why --settings and why it must lead argv).
//
// # Why the picker needs this
//
// Claude Code's /model picker normally knows only its built-in rows (Default, Opus, Sonnet,
// Haiku, Fable) plus, when gateway discovery is enabled, model ids that look Anthropic-shaped.
// newgate's models are arbitrary upstream ids (`deepseek-flash`, `gpt-6.3-astra`, `glm-5.3`);
// discovery drops them and the built-in rows hold tier names, not concrete models. So the
// picker could not offer "pick any model in this session" at all.
//
// The client has a settings key for exactly this (verified on 2.1.348):
//
//	{"modelPicker":{"replaceBuiltInOptions":false,"options":[
//	    {"model":"deepseek-flash","label":"deepseek-flash","description":"…"}]}}
//
// The rows are appended to the built-in tier rows (`replaceBuiltInOptions:false`), and
// picking one sends that exact `model` string in the request body -- which the proxy resolves
// back through resolve.ResolveRequestFull (exact, provider-prefixed, abbreviated or fuzzy).
//
// # Why computed on every launch, not written into a file
//
// The config changes by `newgate profile ...`, `--profile=ds`, or hot edits while the old
// session is still running. A session reads its picker at launch; computing it here from the
// current snapshot means **each new session gets the models as they are now**, with no file
// to keep in sync and no `newgate off claude` cleanup problem. A launch without config (or
// with no concrete models) simply adds no `modelPicker` key.

// SwitchModelPicker turns the dynamic concrete-model rows in Claude Code's /model picker on
// or off.
//
// Factory **on**: showing the configured models is the point of this distribution; turning it
// off keeps only the built-in tier rows (e.g. when a user wants a smaller picker).
const SwitchModelPicker = "claudecode.model-picker"

// ModelPickerSettingsKey is the settings key for the in-session model picker rows.
const ModelPickerSettingsKey = "modelPicker"

// pickerSwitch is this feature's switch point, for Switches() to register.
func pickerSwitch() pluginmanager.Switch {
	return pluginmanager.Switch{
		Path:  SwitchModelPicker,
		Title: i18n.T("Model picker: list every configured model", nil),
		Why: i18n.T("turned off, Claude Code's /model picker only shows its built-in tier rows "+
			"and never the concrete models in your profiles or providers", nil),
		Danger:  pluginmanager.DangerSafe,
		Default: true,
	}
}

// modelPickerSetting returns this feature's launch --settings entry, or ok=false when the
// switch is off or the config has no concrete models to list.
func modelPickerSetting(st *domain.State, pinnedProfile string) (settingsEntry, bool) {
	if pluginmanager.Off(st, SwitchModelPicker) {
		return settingsEntry{}, false
	}
	mp := modelPickerFromConfig(pinnedProfile)
	if mp == nil {
		return settingsEntry{}, false
	}
	return settingsEntry{Key: ModelPickerSettingsKey, Value: mp}, true
}

// modelPickerSettings is Claude Code's `modelPicker` settings value (client schema names
// stay untranslated: they are the protocol).
type modelPickerSettings struct {
	ReplaceBuiltInOptions bool                `json:"replaceBuiltInOptions"`
	Options               []modelPickerOption `json:"options"`
}

// modelPickerOption is one row in the picker. `model` is what the client sends back in the
// request; label/description are display only.
type modelPickerOption struct {
	Model       string `json:"model"`
	Label       string `json:"label,omitempty"`
	Description string `json:"description,omitempty"`
}

// modelPickerFromConfig computes the picker rows from the current configuration snapshot.
//
// It reads profiles + providers through the same resolve.KnownModels used elsewhere so the
// picker and the resolver agree on what exists and in which preference order. One row per
// model name (the picker's identity is the string it sends):
//
//   - a model bound in several profiles/providers appears once, described by the profile and
//     tier the resolver would prefer (active profile first);
//   - model names equal to a tier/role name are left to the built-in tier rows;
//   - provider-declared models that no profile binds are included too (the resolver routes
//     them directly to a provider that declares them).
//
// pinnedProfile, when non-empty, is the profile the launch is pinned to (--profile): that
// session's proxy may only use this profile's bindings (and not provider-only declared
// models), so the picker lists exactly what this session can route.
//
// Returns nil when there is nothing to add (unreadable config, no models) -- fail-open: the
// client still starts, just with its built-in picker; the launch path's failure is already
// reported by the config load when it matters.
func modelPickerFromConfig(pinnedProfile string) *modelPickerSettings {
	snap, err := store.Load()
	if err != nil || snap == nil {
		return nil
	}
	active := ""
	if snap.State != nil {
		active = snap.State.ActiveFor(ID)
	}
	profiles := snap.Profiles
	if pinnedProfile != "" {
		active = pinnedProfile
		var one []*domain.Profile
		for _, p := range snap.Profiles {
			if p != nil && p.Name == pinnedProfile {
				one = append(one, p)
				break
			}
		}
		profiles = one
	}
	known := resolve.KnownModels(profiles, snap.Providers, active, ID)
	seen := map[string]bool{}
	opts := make([]modelPickerOption, 0, len(known))
	for _, k := range known {
		if pinnedProfile != "" && k.Profile == "" {
			continue // provider-only declarations are not routable under a profile pin
		}
		model := strings.TrimSpace(k.Model)
		if model == "" || domain.IsKnownRole(model) || seen[model] {
			continue
		}
		seen[model] = true
		opts = append(opts, modelPickerOption{
			Model:       model,
			Label:       model,
			Description: pickerDescription(k),
		})
	}
	if len(opts) == 0 {
		return nil
	}
	return &modelPickerSettings{ReplaceBuiltInOptions: false, Options: opts}
}

// pickerDescription explains where a model comes from without repeating the model id itself
// (the label already shows it). Provider and tier names are identifiers, not translated;
// only the connecting words are.
func pickerDescription(k resolve.KnownModel) string {
	if k.Profile == "" {
		return i18n.T("{provider} · declared model", i18n.A{"provider": k.Provider})
	}
	tier := k.Tier
	if tier == "" || tier == "*" {
		tier = i18n.T("fallback", nil)
	}
	return i18n.T("{provider} · {tier} tier", i18n.A{"provider": k.Provider, "tier": tier})
}
