package claudecode

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/rzbdz/newgate-ext/lib/style"
	cliapi "github.com/rzbdz/newgate-ext/modules/cli/extension"
	"github.com/rzbdz/newgate-ext/modules/config/domain"
	"github.com/rzbdz/newgate-ext/modules/config/store"
	i18n "github.com/rzbdz/newgate/lib/i18n"
)

// webSearchCommand is `newgate websearch`: how Claude Code's WebSearch side-query is handled.
//
// Usage:
//
//	newgate websearch                       show the current handling
//	newgate websearch override provider/model  pass the side-query to that binding unchanged
//	newgate websearch override off          go back to answering locally
//	newgate websearch backend [name]        select search backend (bing default; google|serper|tavily|brave need env keys)
//
// It is the CLI face of the claude-websearch plugin, owned by this module because the
// config keys are claudecode's (same shape as classifier_override / classifier_naked).
type webSearchCommand struct{}

var (
	_ cliapi.Command    = (*webSearchCommand)(nil)
	_ cliapi.Documented = (*webSearchCommand)(nil)
)

func (webSearchCommand) Names() []string { return []string{"websearch", "web-search"} }

func (webSearchCommand) Help() cliapi.HelpLine {
	return cliapi.HelpLine{
		Section: cliapi.SectionMaintenance,
		Usage:   i18n.T("websearch [override provider/model|off | backend bing|google|serper|tavily|brave]", nil),
		Summary: i18n.T("Claude Code WebSearch: answer locally via Bing RSS, or pass the side-query through to a native model", nil),
	}
}

func (webSearchCommand) Run(host cliapi.Host, args []string) int {
	sub := cliapi.Positional(args, 0)
	switch sub {
	case "", "status":
		return webSearchStatus()
	case "override":
		val := cliapi.Positional(args, 1)
		return webSearchSetOverride(host, val)
	case "backend":
		return webSearchSetBackend(host, cliapi.Positional(args, 1))
	default:
		return host.Die(64, i18n.T("websearch: unknown subcommand {sub} (override provider/model|off | backend bing|google|serper|tavily|brave)", i18n.A{"sub": sub}))
	}
}

func webSearchStatus() int {
	st := store.LoadState()
	override, err := webSearchOverride(st)
	backend := webSearchBackendConfig(st)
	if err != nil {
		fmt.Println(style.Item(style.Bad, i18n.T("websearch_override is not valid: {err}", i18n.A{"err": err})))
		return 0
	}
	if override != nil {
		fmt.Println(style.Field(i18n.T("WebSearch override", nil), override.String()))
	} else {
		fmt.Println(style.Field(i18n.T("WebSearch backend", nil), backend))
	}
	fmt.Println(style.Hint(i18n.T("newgate websearch override provider/model sends the side-query straight to that model; "+
		"newgate websearch backend google|serper|tavily|brave selects a keyed search provider "+
		"(env: NEWGATE_WEBSEARCH_*_KEY)", nil)))
	return 0
}

func webSearchSetOverride(host cliapi.Host, val string) int {
	val = strings.TrimSpace(val)
	if val == "" {
		return host.Die(64, i18n.T("Usage: newgate websearch override provider/model|off", nil))
	}
	s := store.LoadState()
	if s.ModuleConfig == nil {
		s.ModuleConfig = map[string][]byte{}
	}
	if val == "off" {
		delete(s.ModuleConfig, WebSearchOverrideKey)
		if err := store.SaveState(s); err != nil {
			return host.Die(70, err.Error())
		}
		fmt.Println(style.Item(style.OK, i18n.T("WebSearch override off — side-queries are answered locally via {backend}", i18n.A{"backend": webSearchBackendConfig(s)})))
		host.NotifyProxy()
		return 0
	}
	b, err := domain.ParseBindingString(val)
	if err != nil {
		return host.Die(64, err.Error())
	}
	if b.IsRef() {
		return host.Die(64, i18n.T("websearch override needs provider/model, not a @ref", nil))
	}
	raw, err := json.Marshal(b)
	if err != nil {
		return host.Die(70, err.Error())
	}
	s.ModuleConfig[WebSearchOverrideKey] = raw
	if err := store.SaveState(s); err != nil {
		return host.Die(70, err.Error())
	}
	fmt.Println(style.Item(style.OK, i18n.T("WebSearch side-queries will be passed through to {head} unchanged", i18n.A{"head": b.String()})))
	host.NotifyProxy()
	return 0
}

func webSearchSetBackend(host cliapi.Host, name string) int {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" {
		fmt.Println(webSearchBackendConfig(store.LoadState()))
		return 0
	}
	valid := false
	for _, n := range backendNames() {
		if n == name {
			valid = true
			break
		}
	}
	if !valid {
		return host.Die(64, i18n.T("unknown websearch backend {name} (supported: {list})",
			i18n.A{"name": name, "list": strings.Join(backendNames(), ", ")}))
	}
	s := store.LoadState()
	if s.ModuleConfig == nil {
		s.ModuleConfig = map[string][]byte{}
	}
	raw, _ := json.Marshal(name)
	s.ModuleConfig[WebSearchBackendKey] = raw
	if err := store.SaveState(s); err != nil {
		return host.Die(70, err.Error())
	}
	fmt.Println(style.Item(style.OK, i18n.T("WebSearch local backend is now {backend}", i18n.A{"backend": name})))
	host.NotifyProxy()
	return 0
}
