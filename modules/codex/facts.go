package codex

import (
	agentapi "github.com/rzbdz/newgate-ext/modules/confighook"
)

// facts are the runtime facts this module hands the kernel (see confighook.AgentFacts).
//
// Codex is an npm-managed Node tool, and the daemon's PATH is not the interactive
// shell's PATH that started it: measured 2026-09-22, the daemon's PATH had no
// `/root/.nvm/versions/node/v24.13.0/bin`, and codex is exactly there. The nvm
// directory is **not** special-cased here any more (it was until 2026-12-07): it is
// one of the shared package-manager layouts, and the generic lookup in
// confighook.Agent.OnPath consults them too (see lib/installdirs). Keeping a second
// copy here would be a second answer to "installed", which is exactly how the two
// used to drift.
type facts struct{}

var _ agentapi.AgentFacts = facts{}

func (facts) Installed() bool { return Agent().OnPath() }

// SlotTier: which tier this slot takes right now -- the user's change if any, else the empty
// string (the kernel then falls back to the descriptor's default). **No fallback here** --
// "unchanged means default" has exactly one implementation (confighook.TierOf in the kernel).
//
// It is asked in two places: the moment takeover writes config.toml
// (tierOf in takeover.go), and the current value this card shows
// in the UI. One implementation guarantees the two cannot diverge.
func (facts) SlotTier(s agentapi.Slot) string { return slotsOf().Tier(s) }
