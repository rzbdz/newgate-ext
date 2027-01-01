package claudecode

import (
	"encoding/json"
	"log"
	"strings"

	"github.com/rzbdz/newgate-ext/modules/config/domain"
)

// EnhancedSafetyConfigKey is the module field in state.json that controls
// "enhanced safety mode" (增强安全模式): the static command rule engine and the
// LLM second review. Both switches default to OFF so that an upgraded binary
// behaves exactly like 0.11.5 unless the user turns them on.
const EnhancedSafetyConfigKey = "enhanced_safety"

// ExtraRule is a user-supplied regex rule matched against the raw command text.
// Name shows up in logs; Pattern is a Go regular expression (RE2).
type ExtraRule struct {
	Name    string `json:"name"`
	Pattern string `json:"pattern"`
}

// EnhancedSafetyConfig is the persisted configuration for enhanced safety mode.
//
// Two independent switches:
//   - Rules: the static command-rule scanner (fork bombs, rm -rf variants,
//     optional destructive patterns).
//   - LLMReview: the batched LLM second review through the local classifier
//     model (classifier_override / light tier).
//
// Both are off unless explicitly enabled.
type EnhancedSafetyConfig struct {
	Rules         bool        `json:"rules,omitempty"`
	LLMReview     bool        `json:"llm_review,omitempty"`
	DisabledRules []string    `json:"disabled_rules,omitempty"`
	ExtraRules    []ExtraRule `json:"extra_rules,omitempty"`
	// TimeoutMs bounds one batched LLM review request. Zero means the default.
	TimeoutMs int `json:"timeout_ms,omitempty"`
}

// Marshal encodes the config for state.json (field names come from the struct
// tags, shared with ParseEnhancedSafetyConfig).
func (c EnhancedSafetyConfig) Marshal() ([]byte, error) {
	return json.Marshal(c)
}

// Active reports whether either enhanced-safety switch is on. When this is
// false and naked mode is off, the egress hook does not claim the response at
// all: the shot stays byte-identical to the old pass-through behavior.
func (c EnhancedSafetyConfig) Active() bool {
	return c.Rules || c.LLMReview
}

// ParseEnhancedSafetyConfig reads the state.json field. Bad data (empty,
// invalid JSON) reads as "everything off": closed is the safe side.
func ParseEnhancedSafetyConfig(raw []byte) EnhancedSafetyConfig {
	var c EnhancedSafetyConfig
	if len(raw) == 0 {
		return c
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		return EnhancedSafetyConfig{}
	}
	return c
}

// EnhancedSafetyFor reads the config out of a runtime state snapshot.
func EnhancedSafetyFor(st *domain.State) EnhancedSafetyConfig {
	if st == nil {
		return EnhancedSafetyConfig{}
	}
	return ParseEnhancedSafetyConfig(st.ModuleConfig[EnhancedSafetyConfigKey])
}

// ruleDisabled reports whether the user switched one built-in rule off by name
// (`newgate safety rule <name> off`).
func (c EnhancedSafetyConfig) ruleDisabled(name string) bool {
	for _, n := range c.DisabledRules {
		if n == name {
			return true
		}
	}
	return false
}

// logSafety writes one enhanced-safety line to the process log (the daemon
// redirects the standard logger to newgate.log; CLI/test contexts see stderr).
// The line is built with i18n.T at the call site (literal msgid).
func logSafety(msg string) {
	log.Printf("%s", msg)
}

// truncateCommand shortens a command for one log line: newlines become visible
// escapes and the result is capped so a huge heredoc cannot flood the log.
func truncateCommand(cmd string, max int) string {
	if max <= 0 {
		max = 160
	}
	s := strings.ReplaceAll(cmd, "\r", "\\r")
	s = strings.ReplaceAll(s, "\n", "\\n")
	s = strings.ReplaceAll(s, "\t", "\\t")
	if len(s) > max {
		// Keep the cut on a rune boundary so the log stays valid UTF-8.
		cut := max
		for cut > 0 && (s[cut]&0xC0) == 0x80 {
			cut--
		}
		s = s[:cut] + "..."
	}
	return s
}
