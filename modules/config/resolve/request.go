package resolve

import (
	"sort"

	"github.com/rzbdz/newgate-ext/modules/config/domain"
	i18n "github.com/rzbdz/newgate/lib/i18n"
)

// PrimaryBinding returns the first candidate a tier
// would **actually use** under the current chain head.
//
// Use: before the wrapper starts an agent, it fills each slot's env with the real model name
// (rather than the tier name), so Claude Code and the like show the real model in their UI. So this
// **ignores** runtime availability (breaker, disable) -- what is shown is "the first one in the
// config", while the actual fallback when forwarding is decided again by the proxy using BuildChain
// + the breaker; when the two disagree, the X-Newgate-Route response header is authoritative.
func PrimaryBinding(tier string, profiles []*domain.Profile, provs *domain.Providers, active string) (domain.Binding, bool) {
	steps, _ := BuildChain(tier, profiles, provs, Opts{Active: active})
	if len(steps) == 0 {
		return domain.Binding{}, false
	}
	return steps[0].Binding, true
}

// realNameRoleOrder the priority order for reverse-looking-up a real model name to a tier.
//
// Why not Roles' original order (heavy first): a tier-name request says its tier itself, while a
// real-name request's tier can only be looked up -- names carry no slot information on the wire
// (we inject real names exactly so the UI shows them; the opus and sonnet slots send the same
// glm-5.3), and a one-to-many lookup has no true answer, so priority follows "which slot is the
// request most likely from": the classifier and compact summaries on the sonnet slot (mid), the
// densest sender; the main loop on the opus slot (= normal after the split) second; the haiku
// slot (light) does small jobs like titling; the fable slot (heavy) is only explicit naming.
// One name in several tiers (normal and mid both bound to glm-5.3 is common) matching normal
// first would force many mid requests to claim normal heft (measured 2026-09-09: the classifier
// was then skipped by claude-bg's tier gate and ran 27 seconds a request on a mid-heft
// model). mid first aligns the lookup with where requests mostly come from; the only cost is
// that main-loop requests count as mid -- they are streaming and do not eat the tier gate.
var realNameRoleOrder = []string{"mid", "normal", "light", "heavy", "vision"}

// RequestResolution is the whole answer of resolving a request's model field.
//
// Steps/Skips/Tier match the old ResolveRequest tuple. The extra fields exist so the hot path
// can tell the user **how** an abbreviation was understood (not silent): Matched/MatchKind name
// the concrete model and the matching rule (case-insensitive, normalized, prefix, fuzzy,
// provider...), and DeclaredOnly says the model is only declared in a provider's `models`
// list, not bound in a profile. Ambiguous is populated instead of guessing when two distinct
// models tie at the strongest match level.
type RequestResolution struct {
	Steps        []Step
	Skips        []Skip
	Tier         string
	Matched      string
	MatchKind    string
	ProviderHint string
	// MatchedProfile is the profile the matched concrete model is bound in ("" for a
	// provider-declared-only model). The forwarding error path uses it to say *where* an
	// unavailable named model lives instead of blaming the active profile.
	MatchedProfile string
	DeclaredOnly   bool
	Ambiguous      []KnownModel
}

// ResolveRequest resolves the model field the client sent into a fallback chain.
//
// Two forms (docs/04-configuration.md):
//
//   - a role name ("heavy", "newgate/heavy", "heavy[1m]" after normalization; also including
//     module-contributed dynamic roles like "omo-sisyphus") -> take that role's chain, as before;
//   - a concrete model name ("deepseek-chat") -> find which tier's
//     chain has this model, move it to the chain head (the client named
//     it, so try it first), and follow the rest by that tier's chain.
//
// Concrete model names also accept fuzzy / abbreviated / provider-prefixed spellings
// ("deepseek", "6.3-astra", "ds/deepseek-flash", "deepsek"): MatchModel runs against all
// known concrete models (profile bindings + provider-declared `models`). Ambiguous ties fail
// closed rather than serving the wrong model. A model only declared in a provider's `models`
// list routes directly to that provider (same model semantics; fallback only to other
// providers that declare the same model name).
//
// The concrete-model branch is the key to "let the tool's UI show real model names":
// the wrapper writes the real model name into the tool's slot env, the tool sends it
// back as is, and we reverse-resolve it to the tier it belongs to. When one name fills
// several tiers, take the tier by realNameRoleOrder's priority (see its comment) -- the
// reverse lookup has no true answer, so do not take this return as the client's intent.
//
// A return of tier == "" and no steps means this model is neither a tier name nor
// known to the config. "In the config but not usable right now"
// does not count as unknown -- see the two reverse-lookup passages below.
func ResolveRequest(model string, active string, profiles []*domain.Profile,
	provs *domain.Providers, o Opts) ([]Step, []Skip, string) {
	r := ResolveRequestFull(model, model, active, profiles, provs, o)
	return r.Steps, r.Skips, r.Tier
}

// ResolveRequestFull is ResolveRequest with the raw client spelling kept separately from the
// normalized model name. raw carries a `provider/model` prefix (or a model id containing `/`)
// that NormalizeRole would strip; model is the normalized value the rest of the pipeline uses.
func ResolveRequestFull(raw, model string, active string, profiles []*domain.Profile,
	provs *domain.Providers, o Opts) RequestResolution {
	// The active profile the request is for is the chain head for this call; keep both readings
	// of it aligned so BuildChain's fallback-off pin sees the same profile as resolveConcrete.
	o.Active = effectiveActive(active, o.Active)

	// A tier name or a module-contributed dynamic role key (omo-sisyphus and such)
	// -- all "roles", taking the same chain-building path. Only when it cannot be
	// told whether it is a role does it count as a concrete model name (see below).
	if domain.IsKnownRole(model) {
		// BuildChain applies the fallback-off pin itself (Opts.FallbackOff); a concrete
		// model name takes the other half of that rule in resolveConcrete below.
		steps, skips := BuildChain(model, profiles, provs, o)
		return RequestResolution{Steps: steps, Skips: skips, Tier: model}
	}

	known := KnownModels(profiles, provs, o.Active, o.Agent)
	res := MatchModel(raw, model, known)
	if len(res.Ambiguous) > 0 {
		return RequestResolution{Ambiguous: res.Ambiguous}
	}
	if res.Found {
		m := res.Match
		steps, skips, tier, matchedProfile, found := resolveConcrete(m.Model, m.ProviderHint, active, profiles, provs, o)
		if found {
			return RequestResolution{Steps: steps, Skips: skips, Tier: tier,
				Matched: m.Model, MatchKind: m.Kind, ProviderHint: m.ProviderHint,
				MatchedProfile: matchedProfile}
		}
		// The model may only be declared in a provider's `models` list, not bound in any
		// profile's role chain. Route it directly to a provider that offers that exact model.
		dsteps, dskips, recognized := resolveDeclared(m, known, provs, o)
		if recognized {
			out := RequestResolution{Steps: dsteps, Skips: dskips, Tier: m.Tier,
				Matched: m.Model, MatchKind: m.Kind, ProviderHint: m.ProviderHint, DeclaredOnly: true}
			return out
		}
		// Bound in a profile but not usable/resolvable right now (provider missing, etc.):
		// keep the old answer (unknown) instead of turning it into a declared-only route.
		return RequestResolution{}
	}

	// A raw `provider/model` prefix that names a known provider was an explicit provider
	// choice; MatchModel already failed closed on that subset, so do not fall through to
	// matching the normalized tail against other providers.
	if hint, rest := providerPrefix(raw, known); hint != "" && rest != "" {
		return RequestResolution{}
	}

	// The model universe was built from the resolved profiles; if it missed something the
	// exact reverse lookup can still recognize it (e.g. a binding whose name normalizes
	// differently). This keeps the exact behavior independent of fuzzy matching.
	if steps, skips, tier, matchedProfile, found := resolveConcrete(model, "", active, profiles, provs, o); found {
		return RequestResolution{Steps: steps, Skips: skips, Tier: tier, Matched: model,
			MatchKind: "exact", MatchedProfile: matchedProfile}
	}
	return RequestResolution{}
}

func effectiveActive(active, optActive string) string {
	if active != "" {
		return active
	}
	return optActive
}

// resolveConcrete looks up a concrete model name in the profile chains, preferring the named
// provider when the request explicitly identified one (`provider/model` or a provider alias).
//
// The first pass uses the runtime ruler (admission filters, maxAttempts); a model may be
// taken off the chain by runtime facts, so the second pass recognizes it on a config-only
// chain and returns that tier's usable chain (fallback is for exactly this). This is the
// 2026-11-04 behavior preserved for every spelling, exact or fuzzy.
func resolveConcrete(model, providerHint string, active string,
	profiles []*domain.Profile, provs *domain.Providers, o Opts) ([]Step, []Skip, string, string, bool) {

	// The reverse lookup **cannot be done on the truncated chain**: the named
	// model may come after maxAttempts, and truncating first would judge it
	// "unknown". So build the whole chain here, move the head, then truncate.
	search := o
	search.MaxSteps = 0
	// With fallback off but no explicit profile pin, a concrete model name may live in any
	// profile (the user picked a model, not a profile): do not let BuildChain pin this search
	// to the active profile. The returned chain's head is still checked below.
	search.FallbackOff = false
	// With fallback off (no explicit /p/<name>), the chain stops at the named model: the
	// tier's tail is not a fallback list here, it is other models. Keep only the named model,
	// so `len(steps) == 1` means "only that model". An empty result (names are the only thing
	// kept, so it cannot be empty when found) is handled by the strict check below.
	capToNamed := func(steps []Step, idx int) []Step {
		steps = moveToFront(steps, idx)
		if o.FallbackOff && o.Pinned == "" {
			return steps[:1]
		}
		return steps
	}
	type built struct {
		role  string
		steps []Step
		skips []Skip
	}
	var tried []built
	roles := roleSearchOrder(profiles)
	for _, role := range roles {
		steps, skips := BuildChain(role, profiles, provs, search)
		if idx := indexOfBinding(steps, model, providerHint); idx >= 0 {
			matchedProfile := steps[idx].Profile
			steps = capToNamed(steps, idx)
			steps, skips = capSteps(steps, skips, o.MaxSteps)
			return steps, skips, role, matchedProfile, true
		}
		// This tier's usable chain right now (already capped by chain length);
		// when the reverse lookup fails, it may have to be handed back as is.
		steps, skips = capSteps(steps, skips, o.MaxSteps)
		tried = append(tried, built{role: role, steps: steps, skips: skips})
	}

	// Not found by here does not mean "this name is unknown": the ruler above carries runtime
	// facts (admission/breaker, disable, chain length cap), and a binding **plainly present
	// in the config** can be taken off the chain by them. The scene on 2026-11-04: the
	// global profile was not ds, ds's only binding was broken, the client sent the real model
	// name deepseek-flash that ds injected, the reverse lookup came back empty, and so it
	// 404ed saying "this model is not in any profile's bindings" -- while it was bound in ds.
	//
	// So ask again with a ruler that knows only the config: which tier has this name in
	// the config? Recognizing it, take that tier's chain **usable right now** -- the named one
	// being unavailable does not mean the whole tier chain has no usable candidate; fallback is
	// for exactly this. Only when it is truly not recognized at all does it return tier == "".
	ident := o
	ident.Available, ident.Rank, ident.Disabled, ident.MaxSteps, ident.FallbackOff = nil, nil, nil, 0, false
	// The pin comes off here too: this pass asks "does any profile of the config bind this
	// name", and if it does, what comes back is `tried[i]` -- the chain built **under** the pin,
	// i.e. empty with the "pinned to profile X" skips. That is the right story: the name exists,
	// this call may not use it.
	ident.Pinned = ""
	// Under a pin or with fallback off, the named model may only be served by **that model**.
	// Returning the tier's chain when it no longer carries the name replaces the user's pick
	// with another model of the same tier (2026-12-29: naming claude-opus-5-6 with the active
	// profile ds returned ds:smt-deepseek/deepseek-flash). When tried[i] lacks the name, report
	// it as recognized but unusable (nil steps + the skips), so the caller says why.
	strict := o.Pinned != "" || o.FallbackOff
	for i, role := range roles {
		steps, _ := BuildChain(role, profiles, provs, ident)
		if idx := indexOfBinding(steps, model, providerHint); idx >= 0 {
			out := tried[i].steps
			if strict && !headMatches(out, model, providerHint) {
				// Keep the skips built under the restriction (they say why the named model's
				// own binding was not usable), not the pin-skip noise.
				out = nil
			}
			return out, tried[i].skips, tried[i].role, steps[idx].Profile, true
		}
	}
	return nil, nil, "", "", false
}

// headMatches reports whether the chain head is exactly the named model (and provider, when
// the request named one). Under a pin / fallback-off the chain is truncated to its head, so a
// chain whose head is another model is a substitution, not a resolution.
func headMatches(steps []Step, model, providerName string) bool {
	if len(steps) == 0 || steps[0].Binding.Model != model {
		return false
	}
	return providerName == "" || steps[0].Binding.Provider == providerName
}

// hasProfile reports whether the config snapshot contains a profile with this name.
func hasProfile(profiles []*domain.Profile, name string) bool {
	for _, p := range profiles {
		if p != nil && p.Name == name {
			return true
		}
	}
	return false
}

// roleSearchOrder is realNameRoleOrder followed by any module-contributed role keys found in
// the profiles (sorted). Built-in tiers keep their priority; an extra role only gets a turn
// when no built-in tier carried the model.
func roleSearchOrder(profiles []*domain.Profile) []string {
	out := append([]string(nil), realNameRoleOrder...)
	seen := map[string]bool{}
	for _, r := range out {
		seen[r] = true
	}
	var extra []string
	for _, p := range profiles {
		if p == nil {
			continue
		}
		for k := range p.Roles {
			if !seen[k] && domain.IsKnownRole(k) {
				seen[k] = true
				extra = append(extra, k)
			}
		}
	}
	sort.Strings(extra)
	return append(out, extra...)
}

// resolveDeclared builds a direct chain for a model declared in one or more providers'
// `models` lists. It never falls back to a different model name: providers offering the same
// declared model are the only candidates (the old `provider.models` contract). Returns
// recognized=true when at least one provider declares the model (even if every candidate is
// currently skipped, so the caller can report the skip reasons instead of "unknown").
func resolveDeclared(match ModelMatch, known []KnownModel, provs *domain.Providers, o Opts) (steps []Step, skips []Skip, recognized bool) {
	if provs == nil {
		return nil, nil, false
	}
	seen := map[string]bool{}
	var candidates []KnownModel
	for _, k := range known {
		if k.Model != match.Model || k.Profile != "" {
			continue
		}
		if match.ProviderHint != "" && k.Provider != match.ProviderHint {
			continue
		}
		key := k.Provider + "\x00" + k.Model
		if seen[key] {
			continue
		}
		seen[key] = true
		candidates = append(candidates, k)
	}
	if len(candidates) == 0 {
		return nil, nil, false
	}
	sort.SliceStable(candidates, func(i, j int) bool { return candidates[i].Preference < candidates[j].Preference })

	if o.Pinned != "" {
		// A profile-pinned request (`/p/<name>`) may only use that profile's bindings. A
		// provider-declared model is bound in no profile, so it is simply not known under
		// the pin -- same answer a model bound in another profile would get.
		return nil, nil, false
	}

	for _, k := range candidates {
		prov, ok := provs.Providers[k.Provider]
		if !ok {
			skips = append(skips, Skip{Profile: "(models)", Target: k.String(), Kind: SkipUndefined,
				Reason: i18n.T("provider is not defined", nil)})
			continue
		}
		if prov.Key() == "" {
			skips = append(skips, Skip{Profile: "(models)", Target: k.String(), Kind: SkipNoKey,
				Reason: i18n.T("provider has no api_key", nil)})
			continue
		}
		if o.Disabled != nil {
			if yes, why := o.Disabled(k.Tier, k.String()); yes {
				skips = append(skips, Skip{Profile: "(models)", Target: k.String(), Kind: SkipDisabled,
					Reason: i18n.T("disabled: {why}", i18n.A{"why": why})})
				continue
			}
		}
		if o.Available != nil {
			if ok, why := o.Available(k.Provider, k.Model); !ok {
				skips = append(skips, Skip{Profile: "(models)", Target: k.String(), Kind: SkipUnavailable,
					Reason: why})
				continue
			}
		}
		steps = append(steps, Step{
			Profile:  "(models)",
			Binding:  domain.Binding{Provider: k.Provider, Model: k.Model},
			Provider: prov,
		})
	}
	if o.Rank != nil && len(steps) > 2 {
		sort.SliceStable(steps[1:], func(i, j int) bool {
			a, z := steps[i+1], steps[j+1]
			return o.Rank(a.Binding.Provider, a.Binding.Model) <
				o.Rank(z.Binding.Provider, z.Binding.Model)
		})
	}
	steps, skips = capSteps(steps, skips, o.MaxSteps)
	return steps, skips, true
}

// moveToFront moves step idx to the chain head, keeping the rest in
// their original order (dedup is already guaranteed by BuildChain).
func moveToFront(steps []Step, idx int) []Step {
	if idx == 0 {
		return steps
	}
	out := make([]Step, 0, len(steps))
	out = append(out, steps[idx])
	out = append(out, steps[:idx]...)
	out = append(out, steps[idx+1:]...)
	return out
}

// indexOfBinding finds the chain step carrying model; when providerName is non-empty the step
// must also belong to that provider (an explicit `provider/model` must not silently resolve
// to a same-named model on another provider).
func indexOfBinding(steps []Step, model, providerName string) int {
	for i, s := range steps {
		if s.Binding.Model != model {
			continue
		}
		if providerName != "" && s.Binding.Provider != providerName {
			continue
		}
		return i
	}
	return -1
}
