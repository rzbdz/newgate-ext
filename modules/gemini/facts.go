package gemini

import (
	agentapi "github.com/rzbdz/newgate-ext/modules/confighook"
)

// facts are the runtime facts this module hands the kernel (see confighook.AgentFacts).
//
// Same shape as codex's, and for the same measured reason: gemini-cli is also an npm-managed
// Node tool, the daemon's PATH is not the interactive shell's PATH that started it, and the
// standard nvm directory is where its binary actually lives. That directory is one of the
// shared layouts the generic lookup consults (lib/installdirs), so no second probe lives here
// (see codex/facts.go for the 2026-12-07 change).
type facts struct{}

var _ agentapi.AgentFacts = facts{}

func (facts) Installed() bool { return Agent().OnPath() }

// SlotTier: which tier this slot takes right now -- the user's change if any, else the empty
// string (the kernel then falls back to the descriptor's default). "Unchanged means default"
// has exactly one implementation (confighook.TierOf).
func (facts) SlotTier(s agentapi.Slot) string { return slotsOf().Tier(s) }

// SlotsKey is this module's override table in state.json's module_config.
const SlotsKey = "gemini_slots"

// slotsOf is this module's slot override table (implementation in confighook.SlotOverrides).
func slotsOf() agentapi.SlotOverrides {
	return agentapi.SlotOverrides{
		Key:     SlotsKey,
		AgentID: ID,
		Slots:   Agent().Slots,
	}
}
