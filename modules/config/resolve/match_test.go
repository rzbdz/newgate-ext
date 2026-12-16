package resolve

import (
	"strings"
	"testing"

	"github.com/rzbdz/newgate-ext/modules/config/domain"
)

// matchRig is the owner's example scene: a main profile with concrete models from three
// providers, one provider-declared model not bound anywhere, plus a second profile.
func matchRig() ([]*domain.Profile, *domain.Providers) {
	provs := &domain.Providers{Providers: map[string]domain.Provider{
		"ds":   {BaseURL: "http://x/v1", APIKey: "k", Models: []string{"deepseek-chat", "deepseek-reasoner"}},
		"moon": {BaseURL: "http://x/v1", APIKey: "k", Models: []string{"gpt-6.3-astra", "gpt-5.6-sol"}},
		"glm":  {BaseURL: "http://x/v1", APIKey: "k"},
	}}
	ps := []*domain.Profile{
		{Name: "main", Roles: map[string]domain.Candidates{
			"heavy":  one("moon", "gpt-6.3-astra"),
			"normal": one("ds", "deepseek-flash"),
			"mid":    one("glm", "glm-5.3"),
			"light":  one("moon", "gpt-5.6-sol"),
		}},
		{Name: "other", Priority: prio(90), Roles: map[string]domain.Candidates{
			"mid": one("ds", "deepseek-chat"),
		}},
	}
	return ps, provs
}

func resolveOne(t *testing.T, input string, ps []*domain.Profile, provs *domain.Providers, o Opts) RequestResolution {
	t.Helper()
	if o.Agent == "" {
		o.Agent = "claude"
	}
	return ResolveRequestFull(input, input, o.Active, ps, provs, o)
}

func TestMatchModel_OwnerExamples(t *testing.T) {
	ps, provs := matchRig()
	for _, tc := range []struct {
		in, model, kind, tier string
	}{
		{"deepseek-flash", "deepseek-flash", "exact", "normal"},
		{"DeepSeek-Flash", "deepseek-flash", "case-insensitive", "normal"},
		{"deep_seek_flash", "deepseek-flash", "normalized", "normal"},
		{"deepseek", "deepseek-flash", "prefix", "normal"},
		{"ds", "deepseek-flash", "provider", "normal"},
		{"gpt-6.3", "gpt-6.3-astra", "prefix", "heavy"},
		{"6.3-astra", "gpt-6.3-astra", "suffix", "heavy"},
		{"astra", "gpt-6.3-astra", "suffix", "heavy"},
		{"sol", "gpt-5.6-sol", "suffix", "light"},
		{"deepsek", "deepseek-flash", "fuzzy", "normal"},
		{"gpt-6.4", "gpt-6.3-astra", "fuzzy", "heavy"},
		{"dsf", "deepseek-flash", "fuzzy", "normal"},
		{"gpt-6.3-astra", "gpt-6.3-astra", "exact", "heavy"},
	} {
		r := resolveOne(t, tc.in, ps, provs, Opts{Active: "main"})
		if len(r.Steps) == 0 {
			t.Errorf("%q did not resolve (ambiguous=%v)", tc.in, r.Ambiguous)
			continue
		}
		if r.Matched != tc.model || r.MatchKind != tc.kind || r.Tier != tc.tier {
			t.Errorf("%q => matched=%q kind=%q tier=%q, want %q / %q / %q",
				tc.in, r.Matched, r.MatchKind, r.Tier, tc.model, tc.kind, tc.tier)
		}
		if r.Steps[0].Binding.Model != tc.model {
			t.Errorf("%q did not put %q at the chain head: %v", tc.in, tc.model, names(r.Steps))
		}
	}
}

func TestMatchModel_AmbiguousFailsClosed(t *testing.T) {
	ps, provs := matchRig()
	r := resolveOne(t, "gpt", ps, provs, Opts{Active: "main"})
	if len(r.Steps) != 0 || r.Tier != "" {
		t.Fatalf("an ambiguous fragment must not resolve, got tier=%q steps=%v", r.Tier, names(r.Steps))
	}
	if len(r.Ambiguous) != 2 {
		t.Fatalf("expected both gpt models listed as ambiguous, got %+v", r.Ambiguous)
	}
}

func TestMatchModel_ProviderPrefixSelectsProvider(t *testing.T) {
	provs := &domain.Providers{Providers: map[string]domain.Provider{
		"a": {BaseURL: "http://x/v1", APIKey: "k"},
		"b": {BaseURL: "http://x/v1", APIKey: "k"},
	}}
	ps := []*domain.Profile{{Name: "p", Roles: map[string]domain.Candidates{
		"mid": list("a/shared-model", "b/shared-model"),
	}}}
	// Without a provider prefix, the chain's own order decides (a first).
	r := resolveOne(t, "shared-model", ps, provs, Opts{Active: "p"})
	if len(r.Steps) < 2 || r.Steps[0].Binding.Provider != "a" {
		t.Fatalf("reverse lookup should keep chain order (a first): %v", names(r.Steps))
	}
	// Naming the provider picks that provider's binding as the head.
	r = resolveOne(t, "b/shared-model", ps, provs, Opts{Active: "p"})
	if len(r.Steps) == 0 || r.Steps[0].Binding.Provider != "b" || r.ProviderHint != "b" {
		t.Fatalf("provider prefix should pick b, got hint=%q steps=%v", r.ProviderHint, names(r.Steps))
	}
	// The same model name on that provider is not ambiguous.
	if len(r.Ambiguous) != 0 {
		t.Errorf("a named provider must not be ambiguous: %+v", r.Ambiguous)
	}
}

func TestResolveRequest_DeclaredOnlyModelRoutesDirectly(t *testing.T) {
	ps, provs := matchRig()
	// deepseek-reasoner is declared by ds but bound in no profile.
	r := resolveOne(t, "deepseek-reasoner", ps, provs, Opts{Active: "main"})
	if !r.DeclaredOnly {
		t.Fatalf("expected a declared-only resolution, got matched=%q steps=%v", r.Matched, names(r.Steps))
	}
	if len(r.Steps) != 1 || r.Steps[0].Binding.String() != "ds/deepseek-reasoner" {
		t.Fatalf("declared model should route directly to ds/deepseek-reasoner, got %v", names(r.Steps))
	}
	// An abbreviation of a declared-only model uses the same matcher.
	r = resolveOne(t, "reasoner", ps, provs, Opts{Active: "main"})
	if !r.DeclaredOnly || len(r.Steps) != 1 || r.Steps[0].Binding.Model != "deepseek-reasoner" {
		t.Fatalf("abbreviated declared model should resolve, got %+v steps=%v", r, names(r.Steps))
	}
}

func TestResolveRequest_DeclaredModelExcludedWhenPinned(t *testing.T) {
	ps, provs := matchRig()
	// A profile-pinned request may not use a model bound in no profile.
	r := resolveOne(t, "deepseek-reasoner", ps, provs, Opts{Active: "main", Pinned: "main"})
	if len(r.Steps) != 0 || r.DeclaredOnly {
		t.Fatalf("a pinned profile cannot route a provider-declared model: %v", names(r.Steps))
	}
}

func TestResolveRequest_FuzzyUnavailableFallsBackToTier(t *testing.T) {
	ps, provs := matchRig()
	deny := func(provider, model string) (bool, string) {
		if model == "deepseek-flash" {
			return false, "circuit open"
		}
		return true, ""
	}
	r := resolveOne(t, "deepseek", ps, provs, Opts{Active: "main", Available: deny})
	if r.Tier != "normal" {
		t.Fatalf("fuzzy-matched model still belongs to normal, got tier=%q", r.Tier)
	}
	// The named binding is unavailable; the same tier's chain follows.
	if len(r.Steps) == 0 || r.Steps[0].Binding.String() == "ds/deepseek-flash" {
		t.Fatalf("unavailable head should fall back along the tier chain, got %v", names(r.Steps))
	}
	found := false
	for _, sk := range r.Skips {
		if sk.Kind == SkipUnavailable && strings.Contains(sk.Reason, "circuit open") {
			found = true
		}
	}
	if !found {
		t.Errorf("skip reason for the unavailable fuzzy match must be kept, got %+v", r.Skips)
	}
}

func TestResolveRequest_DeclaredModelAllUnavailableIsNotUnknown(t *testing.T) {
	ps, provs := matchRig()
	deny := func(provider, model string) (bool, string) { return false, "circuit open" }
	r := resolveOne(t, "deepseek-reasoner", ps, provs, Opts{Active: "main", Available: deny})
	if !r.DeclaredOnly {
		t.Fatalf("a declared model with every candidate skipped is still recognized, got %+v", r)
	}
	if len(r.Steps) != 0 {
		t.Fatalf("no candidate should be usable, got %v", names(r.Steps))
	}
	if len(r.Skips) == 0 {
		t.Error("skip reasons must be reported, not silent")
	}
}

func TestKnownModels_ExcludesHiddenAndExcludedProfiles(t *testing.T) {
	ps := []*domain.Profile{
		{Name: "main", Roles: map[string]domain.Candidates{"mid": one("a", "m1")}},
		{Name: "hidden", HiddenAgents: []string{"claude"}, Roles: map[string]domain.Candidates{"mid": one("a", "m2")}},
		{Name: "excluded", Excluded: true, Roles: map[string]domain.Candidates{"mid": one("a", "m3")}},
	}
	provs := &domain.Providers{Providers: map[string]domain.Provider{"a": {BaseURL: "x", APIKey: "k"}}}
	known := KnownModels(ps, provs, "main", "claude")
	for _, k := range known {
		if k.Model == "m2" || k.Model == "m3" {
			t.Errorf("profile not usable by claude leaked into known models: %+v", k)
		}
	}
	if len(known) != 1 || known[0].Model != "m1" {
		t.Errorf("known = %+v", known)
	}
}
