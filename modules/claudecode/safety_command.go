package claudecode

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/rzbdz/newgate-ext/lib/style"
	cliapi "github.com/rzbdz/newgate-ext/modules/cli/extension"
	"github.com/rzbdz/newgate-ext/modules/config/store"
	i18n "github.com/rzbdz/newgate/lib/i18n"
)

// safetyCommand is `newgate safety`: configure enhanced safety mode.
//
// Enhanced safety mode has two independent switches, both default off:
//   - rules: the static command-rule scan of tool_use commands;
//   - llm:   the batched LLM second review through the classifier model.
//
// The config lives in state.json under enhanced_safety (ModuleConfig), the
// same mechanism as classifier_naked / classifier_override.
type safetyCommand struct{}

var (
	_ cliapi.Command    = (*safetyCommand)(nil)
	_ cliapi.Documented = (*safetyCommand)(nil)
)

func (safetyCommand) Names() []string { return []string{"safety"} }

func (safetyCommand) Help() cliapi.HelpLine {
	return cliapi.HelpLine{
		Section: cliapi.SectionMaintenance,
		Usage:   i18n.T("safety [rules on|off | llm on|off | rule <name> on|off | extra add <name> <regex> | extra remove <name> | timeout <ms>]", nil),
		Summary: i18n.T("enhanced safety mode: command rule scan and LLM second review (both off by default)", nil),
	}
}

func (safetyCommand) Run(host cliapi.Host, args []string) int {
	sub := cliapi.Positional(args, 0)
	cfg := loadEnhancedSafety()
	switch sub {
	case "", "status":
		return safetyStatus(cfg)
	case "rules":
		switch cliapi.Positional(args, 1) {
		case "on":
			cfg.Rules = true
		case "off":
			cfg.Rules = false
		default:
			return host.Die(64, i18n.T("usage: newgate safety rules on|off", nil))
		}
		return safetySaved(host, cfg, i18n.T("enhanced safety rule scan is now {state}", i18n.A{"state": onOff(cfg.Rules)}))
	case "llm":
		switch cliapi.Positional(args, 1) {
		case "on":
			cfg.LLMReview = true
		case "off":
			cfg.LLMReview = false
		default:
			return host.Die(64, i18n.T("usage: newgate safety llm on|off", nil))
		}
		return safetySaved(host, cfg, i18n.T("enhanced safety LLM second review is now {state}", i18n.A{"state": onOff(cfg.LLMReview)}))
	case "rule":
		name := cliapi.Positional(args, 1)
		state := cliapi.Positional(args, 2)
		if name == "" || (state != "on" && state != "off") {
			return host.Die(64, i18n.T("usage: newgate safety rule <name> on|off", nil))
		}
		if state == "off" {
			cfg.DisabledRules = addUnique(cfg.DisabledRules, name)
		} else {
			cfg.DisabledRules = removeString(cfg.DisabledRules, name)
		}
		return safetySaved(host, cfg, i18n.T("rule {name} is now {state}", i18n.A{"name": name, "state": state}))
	case "extra":
		action := cliapi.Positional(args, 1)
		name := cliapi.Positional(args, 2)
		switch action {
		case "add":
			pattern := cliapi.Positional(args, 3)
			if name == "" || pattern == "" {
				return host.Die(64, i18n.T("usage: newgate safety extra add <name> <regex>", nil))
			}
			if err := validateRegex(pattern); err != nil {
				return host.Die(64, i18n.T("invalid regular expression: {err}", i18n.A{"err": err}))
			}
			cfg.ExtraRules = setExtraRule(cfg.ExtraRules, ExtraRule{Name: name, Pattern: pattern})
			return safetySaved(host, cfg, i18n.T("extra rule {name} saved", i18n.A{"name": name}))
		case "remove":
			if name == "" {
				return host.Die(64, i18n.T("usage: newgate safety extra remove <name>", nil))
			}
			cfg.ExtraRules = removeExtraRule(cfg.ExtraRules, name)
			return safetySaved(host, cfg, i18n.T("extra rule {name} removed", i18n.A{"name": name}))
		default:
			return host.Die(64, i18n.T("usage: newgate safety extra add <name> <regex> | remove <name>", nil))
		}
	case "timeout":
		v := cliapi.Positional(args, 1)
		ms, err := strconv.Atoi(v)
		if err != nil || ms <= 0 {
			return host.Die(64, i18n.T("timeout must be a positive number of milliseconds", nil))
		}
		cfg.TimeoutMs = ms
		return safetySaved(host, cfg, i18n.T("LLM review timeout is now {ms}ms", i18n.A{"ms": ms}))
	default:
		return host.Die(64, i18n.T("unknown safety subcommand {sub} (try: newgate safety rules on|off, newgate safety llm on|off)", i18n.A{"sub": strconv.Quote(sub)}))
	}
}

func safetyStatus(cfg EnhancedSafetyConfig) int {
	fmt.Println(style.Title(i18n.T("Enhanced safety mode", nil), ""))
	fmt.Println(style.Item(style.OK, i18n.T("rule scan: {state} (newgate safety rules on|off)", i18n.A{"state": onOff(cfg.Rules)})))
	fmt.Println(style.Item(style.OK, i18n.T("LLM second review: {state} (newgate safety llm on|off)", i18n.A{"state": onOff(cfg.LLMReview)})))
	for _, name := range defaultSafetyRuleNames {
		fmt.Printf("  %s: %s\n", name, onOff(!cfg.ruleDisabled(name)))
	}
	for _, r := range cfg.ExtraRules {
		fmt.Printf("  extra %s: %s (regex %s)\n", r.Name, onOff(!cfg.ruleDisabled(r.Name)), r.Pattern)
	}
	fmt.Println(style.Hint(i18n.T("both switches default to off; when off newgate forwards safe-guard verdicts unchanged", nil)))
	return 0
}

func safetySaved(host cliapi.Host, cfg EnhancedSafetyConfig, msg string) int {
	if err := saveEnhancedSafety(cfg); err != nil {
		return host.Die(70, err.Error())
	}
	fmt.Println(style.Item(style.OK, msg))
	host.NotifyProxy()
	return 0
}

func onOff(on bool) string {
	if on {
		return i18n.T("on", nil)
	}
	return i18n.T("off", nil)
}

func loadEnhancedSafety() EnhancedSafetyConfig {
	s := store.LoadState()
	return ParseEnhancedSafetyConfig(s.ModuleConfig[EnhancedSafetyConfigKey])
}

func saveEnhancedSafety(cfg EnhancedSafetyConfig) error {
	s := store.LoadState()
	if s.ModuleConfig == nil {
		s.ModuleConfig = map[string][]byte{}
	}
	raw, err := cfg.Marshal()
	if err != nil {
		return err
	}
	s.ModuleConfig[EnhancedSafetyConfigKey] = raw
	return store.SaveState(s)
}

func addUnique(list []string, v string) []string {
	for _, x := range list {
		if x == v {
			return list
		}
	}
	return append(list, v)
}

func removeString(list []string, v string) []string {
	out := list[:0]
	for _, x := range list {
		if x != v {
			out = append(out, x)
		}
	}
	return out
}

func setExtraRule(rules []ExtraRule, r ExtraRule) []ExtraRule {
	for i := range rules {
		if rules[i].Name == r.Name {
			rules[i] = r
			return rules
		}
	}
	return append(rules, r)
}

func removeExtraRule(rules []ExtraRule, name string) []ExtraRule {
	out := rules[:0]
	for _, r := range rules {
		if r.Name != name {
			out = append(out, r)
		}
	}
	return out
}

func validateRegex(pattern string) error {
	if strings.TrimSpace(pattern) == "" {
		return fmt.Errorf("empty pattern")
	}
	_, err := compileRuleRegex(pattern)
	return err
}
