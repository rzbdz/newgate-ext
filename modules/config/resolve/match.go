package resolve

import (
	"sort"
	"strings"
	"unicode"

	"github.com/rzbdz/newgate-ext/modules/config/domain"
)

// KnownModel is one concrete model the configuration knows about.
//
// The sources are the profile bindings (the models a profile actually routes to) and the
// provider-declared `models` list (what an upstream says it can serve even before a profile
// binds it). One entry per (provider, model) pair; a bound model wins over a provider-only
// declaration because it carries the profile and tier context.
//
// The fields beyond Provider/Model are for display and preference, not resolution identity:
// Profile is the profile the binding came from ("" for a provider-only declaration), Tier is
// the role that binding is written under ("" for provider-only; "*" for the catch-all fallback),
// and Preference orders candidates from "the config would prefer this" (bound models first,
// active profile first, then profiles by priority, then provider declarations).
type KnownModel struct {
	Provider   string
	Model      string
	Profile    string
	Tier       string
	Preference int
}

// Binding returns the concrete provider/model pair.
func (k KnownModel) Binding() domain.Binding {
	return domain.Binding{Provider: k.Provider, Model: k.Model}
}

// String renders the binding as provider/model.
func (k KnownModel) String() string { return k.Provider + "/" + k.Model }

// KnownModels collects every concrete model the configuration knows about.
//
// Order and Preference: the active profile's models first (in the same role order the reverse
// lookup uses, so a description names the tier the request would actually resolve to), then
// other profiles by (priority, name), then models declared in providers.json. Profiles hidden
// from the agent (VisibleToAgent) and excluded profiles other than the active head are left
// out: resolution must not route a model the chain builder would have refused either.
func KnownModels(profiles []*domain.Profile, provs *domain.Providers, active, agent string) []KnownModel {
	var out []KnownModel
	seen := map[string]bool{}
	providerPref := map[string]int{}
	pref := 0

	add := func(provider, model, profile, tier string, p int) {
		if provider == "" || model == "" {
			return
		}
		key := provider + "\x00" + model
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, KnownModel{
			Provider: provider, Model: model, Profile: profile, Tier: tier, Preference: p,
		})
	}

	ordered := orderedForCatalog(profiles, active)
	for _, p := range ordered {
		if p == nil {
			continue
		}
		if !p.VisibleToAgent(agent) {
			continue
		}
		if p.Excluded && p.Name != active {
			continue
		}
		pref++
		record := func(b domain.Binding, tier string) {
			if b.IsRef() {
				return
			}
			if old, ok := providerPref[b.Provider]; !ok || pref < old {
				providerPref[b.Provider] = pref
			}
			add(b.Provider, b.Model, p.Name, tier, pref)
		}
		for _, role := range roleOrderForCatalog(p) {
			for _, b := range p.Roles[role] {
				record(b, role)
			}
		}
		if p.Fallback != nil {
			record(*p.Fallback, "*")
		}
	}

	if provs != nil {
		names := make([]string, 0, len(provs.Providers))
		for name := range provs.Providers {
			names = append(names, name)
		}
		// Providers used by an earlier (more preferred) profile come first; the rest are
		// alphabetical. Provider-only declarations always sort after every profile binding,
		// so a model that is really bound to a tier is preferred over the same name merely
		// declared by some provider.
		provided := pref
		sort.SliceStable(names, func(i, j int) bool {
			pi, iok := providerPref[names[i]]
			pj, jok := providerPref[names[j]]
			if iok != jok {
				return iok
			}
			if iok && pi != pj {
				return pi < pj
			}
			return names[i] < names[j]
		})
		for idx, name := range names {
			p := provs.Providers[name]
			// Provider-only declarations always rank after every profile binding; among
			// providers, those referenced by an earlier profile come first.
			pp := provided + idx + 1
			for _, m := range p.Models {
				add(name, strings.TrimSpace(m), "", "", pp)
			}
		}
	}
	return out
}

// orderedForCatalog puts the active profile first, then the rest by (priority, name). It
// deliberately keeps excluded/hidden profiles in the list so the caller's own filter is the
// single place those are decided.
func orderedForCatalog(profiles []*domain.Profile, active string) []*domain.Profile {
	rest := make([]*domain.Profile, 0, len(profiles))
	var head *domain.Profile
	for _, p := range profiles {
		if p == nil {
			continue
		}
		if p.Name == active && head == nil {
			head = p
			continue
		}
		rest = append(rest, p)
	}
	sort.SliceStable(rest, func(i, j int) bool {
		if rest[i].Prio() != rest[j].Prio() {
			return rest[i].Prio() < rest[j].Prio()
		}
		return rest[i].Name < rest[j].Name
	})
	if head != nil {
		return append([]*domain.Profile{head}, rest...)
	}
	return rest
}

// roleOrderForCatalog iterates the tiers in the reverse-lookup priority order first, then any
// other known role keys (module-contributed roles, sorted), so a model bound to several roles
// is described by the tier a reverse lookup would choose.
func roleOrderForCatalog(p *domain.Profile) []string {
	var out []string
	seen := map[string]bool{}
	for _, r := range realNameRoleOrder {
		if _, ok := p.Roles[r]; ok {
			out = append(out, r)
			seen[r] = true
		}
	}
	var rest []string
	for k := range p.Roles {
		if !seen[k] {
			rest = append(rest, k)
		}
	}
	sort.Strings(rest)
	return append(out, rest...)
}

// ModelMatch is one concrete model matched from a client-supplied name.
type ModelMatch struct {
	KnownModel
	// Kind is how the input matched, a machine marker for logs: exact, case-insensitive,
	// normalized, prefix, suffix, token, substring, provider, fuzzy.
	Kind string
	// ProviderHint is set when the input itself named the provider (`provider/model`) or
	// matched a provider alias. The chain builder uses it to keep that provider's binding at
	// the head instead of preferring another provider that happens to offer the same model.
	ProviderHint string
}

// MatchResult is the result of matching a client-supplied name against known models.
//
// Found and Ambiguous are mutually exclusive. Ambiguous is populated instead of silently
// picking one when two different models tie at the strongest match level inside the preferred
// profile group: serving a session on the wrong model is worse than a 404 that lists the
// candidates.
type MatchResult struct {
	Match     ModelMatch
	Found     bool
	Ambiguous []KnownModel
}

// MatchModel matches a client-supplied model name (possibly abbreviated, case-folded, or
// misspelled) against known concrete models. raw is the request value before normalization
// (it may be `provider/model` or a model id containing `/`); norm is the normalized value
// (provider prefix and `[1m]` marker stripped).
//
// The ordering is intentional: exact spelling first, then case-insensitive, then a spelling
// with separators normalized away, then provider aliases, then token-boundary prefixes and
// suffixes ("gpt-6.3", "6.3-astra", "sol", "deepseek"), inner tokens, and only then fuzzy
// edit-distance/subsequence matching. If more than one distinct model is tied at the best
// match level and the preferred profile group, the match is ambiguous and rejected.
func MatchModel(raw, norm string, models []KnownModel) MatchResult {
	if len(models) == 0 {
		return MatchResult{}
	}
	raw = strings.TrimSpace(raw)
	norm = strings.TrimSpace(norm)
	if raw == "" && norm == "" {
		return MatchResult{}
	}

	// Raw exact/case-insensitive forms come first: they distinguish a model id containing
	// `/` from a `provider/model` pair, neither of which the normalized form preserves.
	if res, handled := matchRawExact(raw, models); handled {
		return res
	}

	// A `provider/model` prefix that names a provider restricts the search to that provider.
	// This is what lets a picker row or a hand-typed name select one provider among several
	// that serve the same model name.
	if hint, rest := providerPrefix(raw, models); hint != "" && rest != "" {
		subset := make([]KnownModel, 0, len(models))
		for _, m := range models {
			if m.Provider == hint {
				subset = append(subset, m)
			}
		}
		res := matchModels(rest, subset)
		if res.Found {
			res.Match.ProviderHint = hint
		}
		// A prefix that names a provider is an explicit provider choice: if that provider
		// does not offer the rest of the string, fail closed instead of silently routing to
		// another provider that happens to have a similarly named model.
		return res
	}

	return matchModels(norm, models)
}

// providerPrefix splits raw at the first `/` when the part before it is a known provider.
func providerPrefix(raw string, models []KnownModel) (provider, rest string) {
	i := strings.IndexByte(raw, '/')
	if i <= 0 || i == len(raw)-1 {
		return "", ""
	}
	prefix := raw[:i]
	for _, m := range models {
		if m.Provider == prefix {
			return m.Provider, raw[i+1:]
		}
	}
	var found string
	for _, m := range models {
		if strings.EqualFold(m.Provider, prefix) {
			if found != "" && found != m.Provider {
				return "", ""
			}
			found = m.Provider
		}
	}
	if found != "" {
		return found, raw[i+1:]
	}
	return "", ""
}

// matchCandidate is one scored candidate used while narrowing ties.
type matchCandidate struct {
	KnownModel
	kind  string
	alias bool
	hint  string
}

// matchRawExact matches raw against concrete model spellings that normalization would lose:
// a model id containing `/` (raw == m.Model) and a `provider/model` spelling
// (raw == m.Provider+"/"+m.Model). Returns handled=true when a match or ambiguity was decided
// at this stronger level.
func matchRawExact(raw string, models []KnownModel) (MatchResult, bool) {
	if raw == "" {
		return MatchResult{}, false
	}
	type rawHit struct {
		c     matchCandidate
		level int
	}
	var hits []rawHit
	for _, m := range models {
		full := m.Provider + "/" + m.Model
		switch {
		case raw == full:
			hits = append(hits, rawHit{matchCandidate{KnownModel: m, kind: "exact", hint: m.Provider}, 0})
		case raw == m.Model:
			hits = append(hits, rawHit{matchCandidate{KnownModel: m, kind: "exact"}, 0})
		case strings.EqualFold(raw, full):
			hits = append(hits, rawHit{matchCandidate{KnownModel: m, kind: "case-insensitive", hint: m.Provider}, 1})
		case strings.EqualFold(raw, m.Model):
			hits = append(hits, rawHit{matchCandidate{KnownModel: m, kind: "case-insensitive"}, 1})
		}
	}
	if len(hits) == 0 {
		return MatchResult{}, false
	}
	best := hits[0].level
	for _, h := range hits[1:] {
		if h.level < best {
			best = h.level
		}
	}
	var bestCands []matchCandidate
	for _, h := range hits {
		if h.level == best {
			bestCands = append(bestCands, h.c)
		}
	}
	return finalizeCandidates(bestCands), true
}

func matchModels(input string, models []KnownModel) MatchResult {
	in := strings.TrimSpace(input)
	if in == "" || len(models) == 0 {
		return MatchResult{}
	}
	inLower := strings.ToLower(in)
	inCompact := compactAlnum(in)
	inTokens := alnumTokens(in)
	if inCompact == "" {
		return MatchResult{}
	}

	var best []matchCandidate
	bestLevel := levelFuzzy + 1
	for _, m := range models {
		level, kind, alias, ok := matchOne(in, inLower, inCompact, inTokens, m)
		if !ok {
			continue
		}
		if level < bestLevel {
			bestLevel = level
			best = best[:0]
		}
		if level == bestLevel {
			best = append(best, matchCandidate{KnownModel: m, kind: kind, alias: alias})
		}
	}
	if len(best) == 0 {
		return MatchResult{}
	}
	return finalizeCandidates(best)
}

// finalizeCandidates narrows tied candidates by Preference, accepting duplicates of the same
// model name across providers and a provider alias that names exactly one provider with
// several models; anything else with multiple distinct models is ambiguous.
func finalizeCandidates(cands []matchCandidate) MatchResult {
	if len(cands) == 0 {
		return MatchResult{}
	}
	pref := cands[0].Preference
	for _, c := range cands[1:] {
		if c.Preference < pref {
			pref = c.Preference
		}
	}
	var narrowed []matchCandidate
	for _, c := range cands {
		if c.Preference == pref {
			narrowed = append(narrowed, c)
		}
	}
	matchOf := func(c matchCandidate) ModelMatch {
		hint := c.hint
		if hint == "" && c.alias {
			hint = c.Provider
		}
		return ModelMatch{KnownModel: c.KnownModel, Kind: c.kind, ProviderHint: hint}
	}
	if len(narrowed) == 1 {
		return MatchResult{Match: matchOf(narrowed[0]), Found: true}
	}

	first := matchOf(narrowed[0])
	sameModel := true
	for _, c := range narrowed[1:] {
		if c.Model != narrowed[0].Model {
			sameModel = false
			break
		}
	}
	if sameModel {
		return MatchResult{Match: first, Found: true}
	}

	allAlias := true
	sameProvider := true
	for _, c := range narrowed {
		if !c.alias {
			allAlias = false
			break
		}
		if c.Provider != narrowed[0].Provider {
			sameProvider = false
			break
		}
	}
	if allAlias && sameProvider {
		// A provider alias ("ds") may name several models on that provider. When the user
		// typed the provider rather than a model name, rank the provider's models by the
		// role the user is most likely thinking of when they name a provider (the main
		// workhorse first), rather than by the reverse-lookup order used for concrete names.
		best := narrowed[0]
		for _, c := range narrowed[1:] {
			if aliasRoleRank(c.Tier) < aliasRoleRank(best.Tier) {
				best = c
			}
		}
		return MatchResult{Match: matchOf(best), Found: true}
	}

	var amb []KnownModel
	seen := map[string]bool{}
	for _, c := range narrowed {
		m := c.KnownModel
		key := m.Model
		if m.Provider != "" {
			key = m.Provider + "/" + m.Model
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		amb = append(amb, m)
	}
	return MatchResult{Ambiguous: amb}
}

// aliasRoleRank orders a provider's role bindings for a provider-alias request: the main
// workhorse tier first, then the rest of the ladder, then the catch-all fallback.
func aliasRoleRank(tier string) int {
	switch tier {
	case "normal":
		return 0
	case "heavy":
		return 1
	case "mid":
		return 2
	case "light":
		return 3
	case "vision":
		return 4
	case "*":
		return 5
	default:
		return 6
	}
}

// matchOne checks one candidate and returns its best match level (or ok=false).
func matchOne(in, inLower, inCompact string, inTokens []string, m KnownModel) (level int, kind string, alias, ok bool) {
	ml, mk, mok := matchModelName(in, inLower, inCompact, inTokens, m.Model)
	pl, pk, pok := matchProviderName(inLower, inCompact, inTokens, m.Provider)
	switch {
	case mok && (!pok || ml <= pl):
		return ml, mk, false, true
	case pok:
		// Provider-name matches are aliases: the candidate is a model carried by the
		// provider, not necessarily spelled like what the caller typed.
		return pl, pk, true, true
	default:
		return 0, "", false, false
	}
}

// Match levels; lower is stronger. A concrete exact spelling always wins over a fuzzy one,
// and a provider alias (the user named the provider, not a model) ranks behind exact and
// separator-normalized model names but ahead of broad substring/fuzzy hits.
const (
	levelExact = iota
	levelCaseInsensitive
	levelNormalized
	levelProviderExact
	levelBoundary
	levelToken
	levelProviderToken
	levelSubstring
	levelFuzzy
)

func matchModelName(in, inLower, inCompact string, inTokens []string, model string) (int, string, bool) {
	if in == model {
		return levelExact, "exact", true
	}
	if inLower == strings.ToLower(model) {
		return levelCaseInsensitive, "case-insensitive", true
	}
	modelCompact := compactAlnum(model)
	if inCompact == modelCompact && inCompact != "" {
		return levelNormalized, "normalized", true
	}
	modelTokens := alnumTokens(model)
	if tokensPrefix(inTokens, modelTokens) {
		return levelBoundary, "prefix", true
	}
	if tokensSuffix(inTokens, modelTokens) {
		return levelBoundary, "suffix", true
	}
	if len(inCompact) >= 2 && modelCompact != "" {
		if strings.HasPrefix(modelCompact, inCompact) {
			return levelBoundary, "prefix", true
		}
		if strings.HasSuffix(modelCompact, inCompact) {
			return levelBoundary, "suffix", true
		}
	}
	if len(inTokens) > 0 && tokensContained(inTokens, modelTokens) {
		return levelToken, "token", true
	}
	if len(inCompact) >= 2 && len(modelCompact) >= 2 &&
		(strings.Contains(modelCompact, inCompact) || strings.Contains(inCompact, modelCompact)) {
		return levelSubstring, "substring", true
	}
	if fuzzyTextMatch(inCompact, model) {
		return levelFuzzy, "fuzzy", true
	}
	return 0, "", false
}

func matchProviderName(inLower, inCompact string, inTokens []string, provider string) (int, string, bool) {
	if provider == "" {
		return 0, "", false
	}
	if inLower == strings.ToLower(provider) {
		return levelProviderExact, "provider", true
	}
	providerCompact := compactAlnum(provider)
	if inCompact != "" && inCompact == providerCompact {
		return levelProviderExact, "provider", true
	}
	providerTokens := alnumTokens(provider)
	if len(inTokens) > 0 && len(providerTokens) > 0 &&
		(tokensPrefix(inTokens, providerTokens) || tokensSuffix(inTokens, providerTokens) || tokensContained(inTokens, providerTokens)) {
		return levelProviderToken, "provider", true
	}
	if len(inCompact) >= 2 && len(providerCompact) >= 2 &&
		(strings.HasPrefix(providerCompact, inCompact) || strings.HasSuffix(providerCompact, inCompact)) {
		return levelProviderToken, "provider", true
	}
	// No edit-distance fuzzy match on provider names: provider keys are short aliases
	// ("ds"), and a typo like "dsf" is one edit away from the provider while really being a
	// fragment of a model name. Matching it as a provider alias would turn every model of
	// that provider into an ambiguity instead of finding the one model meant.
	return 0, "", false
}

func tokensPrefix(in, model []string) bool {
	if len(in) == 0 || len(in) > len(model) {
		return false
	}
	for i := range in {
		if in[i] != model[i] {
			return false
		}
	}
	return true
}

func tokensSuffix(in, model []string) bool {
	if len(in) == 0 || len(in) > len(model) {
		return false
	}
	off := len(model) - len(in)
	for i := range in {
		if in[i] != model[off+i] {
			return false
		}
	}
	return true
}

func tokensContained(in, model []string) bool {
	if len(in) == 0 || len(in) > len(model) {
		return false
	}
	for start := 0; start+len(in) <= len(model); start++ {
		match := true
		for i := range in {
			if in[i] != model[start+i] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

func isAlnumRune(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

func compactAlnum(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if isAlnumRune(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func alnumTokens(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !isAlnumRune(r) })
}

// fuzzyTextMatch is the "blur" layer: a small edit distance against the model's whole
// compact spelling or one contiguous token window (so "gpt-6.4" still finds "gpt-6.3-astra"
// and "soll" finds "gpt-5.6-sol"), or an ordered character subsequence ("dsf" /
// "deepseekflash"). The edit budget grows only for long inputs and never applies to
// one/two-character fragments, where it would match almost anything.
func fuzzyTextMatch(inCompact, value string) bool {
	inRunes := []rune(inCompact)
	if len(inRunes) < 3 {
		return false
	}
	maxDist := 1
	if len(inRunes) > 6 {
		maxDist = 2
	}
	for _, w := range fuzzyWindows(value) {
		if editDistanceWithin(inRunes, []rune(w), maxDist) {
			return true
		}
	}
	return isSubsequence(inRunes, []rune(compactAlnum(value)))
}

func fuzzyWindows(value string) []string {
	compact := compactAlnum(value)
	toks := alnumTokens(value)
	seen := map[string]bool{}
	var out []string
	add := func(s string) {
		if s == "" || seen[s] {
			return
		}
		seen[s] = true
		out = append(out, s)
	}
	add(compact)
	for _, t := range toks {
		add(t)
	}
	for i := 0; i < len(toks); i++ {
		var b strings.Builder
		for j := i; j < len(toks); j++ {
			b.WriteString(toks[j])
			add(b.String())
		}
	}
	return out
}

func isSubsequence(in, target []rune) bool {
	if len(in) == 0 || len(in) > len(target) {
		return false
	}
	i := 0
	for _, r := range target {
		if i < len(in) && r == in[i] {
			i++
			if i == len(in) {
				return true
			}
		}
	}
	return false
}

// editDistanceWithin reports whether the Levenshtein distance between a and b is at most max.
func editDistanceWithin(a, b []rune, max int) bool {
	if absInt(len(a)-len(b)) > max {
		return false
	}
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur[0] = i
		rowMin := cur[0]
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			v := prev[j-1] + cost
			if prev[j]+1 < v {
				v = prev[j] + 1
			}
			if cur[j-1]+1 < v {
				v = cur[j-1] + 1
			}
			cur[j] = v
			if v < rowMin {
				rowMin = v
			}
		}
		if rowMin > max {
			return false
		}
		prev, cur = cur, prev
	}
	return prev[len(b)] <= max
}

func absInt(n int) int {
	if n < 0 {
		return -n
	}
	return n
}
