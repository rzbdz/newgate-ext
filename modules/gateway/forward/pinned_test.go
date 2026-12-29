package forward

import (
	"testing"

	"github.com/rzbdz/newgate-ext/modules/config/domain"
	"github.com/rzbdz/newgate-ext/modules/config/resolve"
	"github.com/rzbdz/newgate-ext/modules/gateway/gatewaystate"
)

// The fallback-off pin must never pin a chain to a profile that is not in the snapshot.
//
// The live failure (2026-11-25): with fallback off, a broken default profile pinned every chain
// to a name that did not exist, so every request answered "no usable candidate" -- one unparseable
// file took down every agent. The guard lives in resolve.BuildChain now (FallbackOff pins only
// when the active profile is present); this test keeps it locked at the resolver boundary that
// forward calls.
func TestFallbackOffDoesNotPinAMissingProfile(t *testing.T) {
	st := &domain.State{
		DefaultProfile: "claude",
		ModuleConfig:   map[string][]byte{gatewaystate.Key: []byte(`{"fallback":false}`)},
	}
	st.Normalize()
	if !gatewaystate.FallbackOff(st) {
		t.Fatalf("test setup: fallback must be off")
	}
	provs := &domain.Providers{Providers: map[string]domain.Provider{
		"a": {BaseURL: "http://x/v1", APIKey: "k"},
	}}
	profiles := []*domain.Profile{
		{Name: "ds", Roles: map[string]domain.Candidates{"mid": {{Provider: "a", Model: "m1"}}}},
	}
	opts := resolve.Opts{Active: "claude", FallbackOff: true}
	steps, _ := resolve.BuildChain("mid", profiles, provs, opts)
	if len(steps) != 1 || steps[0].String() != "ds:a/m1" {
		t.Fatalf("missing active profile must fail open to the profiles that did load, got %v", steps)
	}

	// When the active profile does exist, fallback off pins the tier chain to it.
	profiles = append(profiles, &domain.Profile{Name: "claude",
		Roles: map[string]domain.Candidates{"mid": {{Provider: "a", Model: "m2"}}}})
	steps, _ = resolve.BuildChain("mid", profiles, provs, opts)
	if len(steps) != 1 || steps[0].String() != "claude:a/m2" {
		t.Fatalf("an existing active profile must be pinned, got %v", steps)
	}
	// An explicit /p/<name> is not second-guessed by the fallback-off guard.
	if got := pinnedProfile(Target{Profile: "gone"}, st); got != "gone" {
		t.Fatalf("explicit naming must pass through, got %q", got)
	}
}
