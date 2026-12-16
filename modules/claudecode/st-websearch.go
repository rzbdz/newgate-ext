package claudecode

// Claude Code's WebSearch tool is implemented as a **separate** Anthropic Messages request.
//
// Captured 2026-12-16 on Claude Code 2.1.348 (session capture, mock + real upstreams):
//
//	main loop   tools include a client-side {"name":"WebSearch",...} plus Bash/Read/...
//	side query  POST /v1/messages?beta=true, stream:true, model: "normal" (same as main),
//	            tools: [{"type":"web_search_20250305","name":"web_search","max_uses":8,
//	                     "allowed_domains":[…],"blocked_domains":[…]}],
//	            system: [billing header, "You are a Claude agent…", "You run a web search
//	                     for another Claude model…"],
//	            messages: [{"role":"user","content":[{"type":"text","text":
//	                     "Perform a web search for the query: <query>"}]}]
//
// An upstream that implements Anthropic's server-side web search answers with
// server_tool_use → web_search_tool_result → text, and Claude Code renders real links.
// Measured natively working: minimax (minimax/MiniMax-M3) -- the preferred pass-through
// target; other providers that implement web_search_20250305 work the same way.
// Most other upstreams (the default aggregator profile, kimi, gpt, …) ignore or strip the
// unknown server tool and answer plain text ("I can't run a live web search" or a fake
// "<search>…" string), so WebSearch silently returns nothing useful.
//
// Two ways to fix it at the gateway, in priority order:
//
//  1. **override (pass-through reshaping)**: if `websearch_override` names a binding
//     (same shape as classifier_override, e.g. minimax/MiniMax-M3), Route sends the
//     side-query there unchanged (only the model field is rewritten by the forwarding
//     layer). A native upstream handles it; nothing is synthesized.
//  2. **local answer (default)**: without an override, Respond answers the side-query
//     itself via a pluggable search backend (default: Bing RSS, no API key), returning
//     the canonical Anthropic block sequence (SSE when the request asked for streaming,
//     JSON for the non-stream fallback). The main-agent request is never touched.
//
// Everything is fail-open and visible: the plugin is `newgate st off claude-websearch`-able,
// the short circuit logs the plugin's RespondNote, increments
// `special.claude-websearch.shortcircuit`, and returns X-Newgate-Route.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/rzbdz/newgate-ext/modules/config/domain"
	"github.com/rzbdz/newgate-ext/modules/gateway/rewrite"
	"github.com/rzbdz/newgate-ext/modules/gateway/special"
	"github.com/rzbdz/newgate-ext/modules/pluginmanager"
	i18n "github.com/rzbdz/newgate/lib/i18n"
)

// WebSearch state keys in state.json's ModuleConfig (owned by claudecode; registered in
// module.go). Do not rename: a rollback binary reads the same file.
const (
	WebSearchOverrideKey = "websearch_override"
	WebSearchBackendKey  = "websearch_backend"
)

const (
	webSearchPluginName = "claude-websearch"
	webSearchMarker     = "You run a web search for another Claude model"
	webSearchQueryLead  = "Perform a web search for the query:"
)

var (
	_ special.Plugin          = (*webSearch)(nil)
	_ special.RoutePlugin     = (*webSearch)(nil)
	_ special.Responder       = (*webSearch)(nil)
	_ special.TypedResponder  = (*webSearch)(nil)
	_ special.NoteProvider    = (*webSearch)(nil)
	_ special.StatusProvider  = (*webSearch)(nil)
	_ special.MetricProvider  = (*webSearch)(nil)
	_ special.BindingProvider = (*webSearch)(nil)
)

type webSearch struct{}

// WebSearchTreatments returns the WebSearch plugin for module.go to register with the gateway.
func WebSearchTreatments() []special.Plugin { return []special.Plugin{webSearch{}} }

func (webSearch) Name() string     { return webSearchPluginName }
func (webSearch) Before() []string { return nil }
func (webSearch) After() []string  { return nil }
func (webSearch) Why() string {
	return i18n.T("Claude Code WebSearch sends a standalone /v1/messages request whose only tool is "+
		"{type:web_search_20250305}; most third-party upstreams ignore it and WebSearch returns no real results\n"+
		"with websearch_override set (e.g. minimax/MiniMax-M3) the side-query is routed there unchanged; "+
		"otherwise newgate answers it locally through the configured search backend (default Bing RSS, no key)", nil)
}

// Match is only a coarse client gate; the precise side-query test (tools are web_search_*
// only) lives in isWebSearchSideQuery, shared by Route and Respond.
func (webSearch) Match(r *special.Request) bool {
	return r != nil && r.Agent == ID
}

func (webSearch) Apply(body []byte, r *special.Request) ([]byte, []string, error) {
	return body, nil, nil
}

// sideQuery is what we extract from a side-query request body.
type sideQuery struct {
	Query   string
	Allowed []string
	Blocked []string
	Tool    searchToolConfig
}

// searchToolConfig mirrors the fields of Claude Code's web_search server tool.
type searchToolConfig struct {
	Type           string   `json:"type"`
	Name           string   `json:"name"`
	AllowedDomains []string `json:"allowed_domains"`
	BlockedDomains []string `json:"blocked_domains"`
	MaxUses        int      `json:"max_uses"`
}

// webSearchToolTypes reports whether every tool in the body's top-level tools array is an
// Anthropic web-search server tool, and returns the first tool config.
//
// Main-agent requests carry a client-side WebSearch tool (no `type`, just `name`); this
// test deliberately requires a `type` beginning with web_search, so such requests never
// match. A request with no tools at all (title generation, compact) never matches either.
func webSearchToolConfigs(body []byte) ([]searchToolConfig, bool) {
	raw, ok := rewrite.TopLevelRaw(body, "tools")
	if !ok {
		return nil, false
	}
	items, ok := rewrite.ArrayItems(raw)
	if !ok || len(items) == 0 {
		return nil, false
	}
	out := make([]searchToolConfig, 0, len(items))
	for _, item := range items {
		var cfg searchToolConfig
		if err := json.Unmarshal(item, &cfg); err != nil {
			return nil, false
		}
		if !strings.HasPrefix(cfg.Type, "web_search") {
			return nil, false
		}
		out = append(out, cfg)
	}
	return out, true
}

// isWebSearchSideQuery is the shared recognizer: claude client + every tool is a web_search
// server tool. It does not require the system marker, so it survives prompt wording changes
// (the tool list is the structural fact).
func isWebSearchSideQuery(body []byte, r *special.Request) bool {
	if r == nil || r.Agent != ID {
		return false
	}
	_, ok := webSearchToolConfigs(body)
	return ok
}

// extractSideQuery reads the query (from the last user text block, stripping the
// "Perform a web search for the query:" wrapper) and the tool's domain filters.
func extractSideQuery(body []byte) (sideQuery, bool) {
	tools, ok := webSearchToolConfigs(body)
	if !ok {
		return sideQuery{}, false
	}
	var doc struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return sideQuery{}, false
	}
	var text string
	for i := len(doc.Messages) - 1; i >= 0; i-- {
		if doc.Messages[i].Role != "user" {
			continue
		}
		var blocks []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if err := json.Unmarshal(doc.Messages[i].Content, &blocks); err == nil {
			for _, b := range blocks {
				if b.Type == "text" && strings.TrimSpace(b.Text) != "" {
					text = b.Text
				}
			}
		} else {
			var s string
			if err := json.Unmarshal(doc.Messages[i].Content, &s); err == nil {
				text = s
			}
		}
		if text != "" {
			break
		}
	}
	query := cleanWebSearchQuery(text)
	if query == "" {
		return sideQuery{}, false
	}
	return sideQuery{
		Query:   query,
		Allowed: tools[0].AllowedDomains,
		Blocked: tools[0].BlockedDomains,
		Tool:    tools[0],
	}, true
}

func cleanWebSearchQuery(raw string) string {
	text := strings.TrimSpace(raw)
	for _, prefix := range []string{
		webSearchQueryLead,
		"Perform a web search for the query",
		"Perform a web search for",
		"Search the web for:",
		"Search the web for",
	} {
		if len(text) >= len(prefix) && strings.EqualFold(text[:len(prefix)], prefix) {
			text = strings.TrimSpace(text[len(prefix):])
			text = strings.TrimLeft(text, ":")
			text = strings.TrimSpace(text)
			break
		}
	}
	text = strings.Trim(text, "\"'“”")
	return strings.TrimSpace(text)
}

// webSearchOverride returns the configured pass-through binding (nil if none/invalid).
func webSearchOverride(state *domain.State) (*domain.Binding, error) {
	if state == nil {
		return nil, nil
	}
	raw := state.ModuleConfig[WebSearchOverrideKey]
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, nil
	}
	var binding domain.Binding
	if err := json.Unmarshal(raw, &binding); err != nil {
		return nil, fmt.Errorf("%w", err)
	}
	if binding.IsRef() || binding.Provider == "" || binding.Model == "" {
		return nil, i18n.E("provider / model must both be filled in (no @ref)", nil)
	}
	return &binding, nil
}

// webSearchBackendConfig returns the configured backend name (default bing).
func webSearchBackendConfig(state *domain.State) string {
	if state == nil {
		return defaultWebSearchBackend
	}
	raw := state.ModuleConfig[WebSearchBackendKey]
	if len(raw) == 0 {
		return defaultWebSearchBackend
	}
	var name string
	if err := json.Unmarshal(raw, &name); err != nil {
		return defaultWebSearchBackend
	}
	if strings.TrimSpace(name) == "" {
		return defaultWebSearchBackend
	}
	return strings.ToLower(strings.TrimSpace(name))
}

// Route implements the pass-through arm: when websearch_override is set, send the
// side-query to that binding unchanged (the forwarding layer rewrites only `model`).
// Returning false when no override is set lets Respond answer locally instead.
func (w webSearch) Route(body []byte, request *special.Request, state *domain.State) (special.RouteDecision, bool) {
	if !isWebSearchSideQuery(body, request) {
		return special.RouteDecision{}, false
	}
	override, err := webSearchOverride(state)
	if err != nil || override == nil {
		return special.RouteDecision{}, false
	}
	tier := request.Tier
	if tier == "" {
		tier = "normal"
	}
	head := *override
	return special.RouteDecision{
		Tier:             tier,
		Head:             &head,
		Note:             i18n.T("Claude Code WebSearch side-query → {head} (pass-through)", i18n.A{"head": head.String()}),
		OverrideNote:     i18n.T("Claude Code WebSearch side-query → override {head} (pass-through, ahead of any profile)", i18n.A{"head": head.String()}),
		OverrideFailNote: i18n.T("websearch override {head} did not take effect; the normal chain will answer", i18n.A{"head": head.String()}),
		Metric:           "route_override",
	}, true
}

// Respond implements the local-search arm. It declines when an override is configured
// (Route handles that pass-through path) or when the request is not a side-query.
func (w webSearch) Respond(body []byte, request *special.Request, state *domain.State) ([]byte, bool) {
	out, _, ok := w.RespondTyped(body, request, state)
	return out, ok
}

func (w webSearch) RespondTyped(body []byte, request *special.Request, state *domain.State) ([]byte, string, bool) {
	if !isWebSearchSideQuery(body, request) {
		return nil, "", false
	}
	if override, err := webSearchOverride(state); err == nil && override != nil {
		return nil, "", false // Route will send it to the override binding
	}
	if pluginmanager.Off(state, SwitchWebSearchLocal) {
		return nil, "", false // switch off: let the side-query go upstream as the client sent it
	}
	sq, ok := extractSideQuery(body)
	if !ok {
		return nil, "", false
	}
	backend := webSearchBackendConfig(state)
	model := request.InModel
	if m, has := rewrite.TopLevelString(body, "model"); has && m != "" {
		model = m
	}
	ctx, cancel := context.WithTimeout(context.Background(), webSearchHTTPTimeout)
	defer cancel()
	results, err := runWebSearch(ctx, backend, sq.Query, sq.Allowed, sq.Blocked, defaultWebSearchResults)
	text := formatWebSearchText(sq.Query, results, err)
	payload, contentType := renderWebSearchResponse(model, sq.Query, results, text, request.Stream, err == nil)
	recordWebSearchOutcome(backend, err)
	return payload, contentType, true
}

// RespondNote is the human-readable log line for the short-circuit record.
func (webSearch) RespondNote(state *domain.State) string {
	backend := webSearchBackendConfig(state)
	if err := lastWebSearchErr(); err != "" {
		return i18n.T("Claude Code WebSearch side-query answered locally by {backend}, which failed: {err} (no upstream call)",
			i18n.A{"backend": backend, "err": err})
	}
	return i18n.T("Claude Code WebSearch side-query answered locally by {backend} (no upstream call)",
		i18n.A{"backend": backend})
}

func (webSearch) Status(state *domain.State) []special.StatusItem {
	override, err := webSearchOverride(state)
	if err != nil {
		return []special.StatusItem{{
			Label: i18n.T("WebSearch config", nil),
			Value: i18n.T("websearch_override is not valid: {err}", i18n.A{"err": err}),
		}}
	}
	backend := webSearchBackendConfig(state)
	if override != nil {
		return []special.StatusItem{{
			Label: i18n.T("WebSearch override", nil),
			Value: i18n.T("{head} · the side-query is passed through unchanged", i18n.A{"head": override.String()}),
		}}
	}
	return []special.StatusItem{{
		Label: i18n.T("WebSearch", nil),
		Value: i18n.T("answered locally via {backend} (default; `newgate websearch override provider/model` passes through instead)",
			i18n.A{"backend": backend}),
	}}
}

func (webSearch) Bindings(state *domain.State) []domain.Binding {
	if state == nil {
		return nil
	}
	if override, _ := webSearchOverride(state); override != nil {
		return []domain.Binding{*override}
	}
	return nil
}

func (webSearch) Metrics() []special.MetricInfo {
	return []special.MetricInfo{
		{Action: "shortcircuit", Hint: i18n.T("Claude Code WebSearch side-query answered locally (no upstream call)", nil)},
		{Action: "route_override", Hint: i18n.T("Claude Code WebSearch side-query routed to the configured override binding", nil)},
	}
}

// lastWebSearchErr / recordWebSearchOutcome remember the most recent local search failure
// so RespondNote can say why the result text said "unavailable". It is a single string
// under a mutex: the note is a log line, not per-request state (the response body already
// carries the precise error).
var (
	webSearchErrMu   sync.Mutex
	webSearchErrLast string
)

func recordWebSearchOutcome(backend string, err error) {
	webSearchErrMu.Lock()
	defer webSearchErrMu.Unlock()
	if err != nil {
		webSearchErrLast = err.Error()
		return
	}
	webSearchErrLast = ""
}

func lastWebSearchErr() string {
	webSearchErrMu.Lock()
	defer webSearchErrMu.Unlock()
	return webSearchErrLast
}

// formatWebSearchText is the text block fed back to the main model. The client wraps the
// whole side-query response into the WebSearch tool_result, listing links from
// web_search_tool_result; this text is the human-readable summary.
func formatWebSearchText(query string, results []searchResult, err error) string {
	if err != nil {
		return i18n.T("Web search unavailable ({err}). Continue without search results.", i18n.A{"err": err.Error()})
	}
	if len(results) == 0 {
		return i18n.T("Web search for \"{query}\" returned no results. Try a different query.", i18n.A{"query": query})
	}
	var sb strings.Builder
	sb.WriteString(i18n.T("Web search results for \"{query}\" ({n} results):", i18n.A{"query": query, "n": len(results)}))
	sb.WriteString("\n\n")
	for i, r := range results {
		title := r.Title
		if title == "" {
			title = "(untitled)"
		}
		sb.WriteString(fmt.Sprintf("%d. %s\n   %s\n", i+1, title, r.URL))
		if r.Snippet != "" {
			sb.WriteString("   " + r.Snippet + "\n")
		}
		if r.Date != "" {
			sb.WriteString("   (" + r.Date + ")\n")
		}
	}
	return strings.TrimSpace(sb.String())
}

// renderWebSearchResponse builds the canonical Anthropic response: server_tool_use →
// web_search_tool_result → text. For streaming requests it produces SSE events (matching
// the measured native DeepSeek/MiniMax shape); for non-streaming it produces a Messages
// JSON body. On search failure it degrades to a text-only message (HTTP 200), so the agent
// continues without results instead of breaking.
func renderWebSearchResponse(model, query string, results []searchResult, text string, stream bool, searched bool) ([]byte, string) {
	id := fmt.Sprintf("msg_ws_%d", time.Now().UnixNano())
	toolUseID := fmt.Sprintf("srvtoolu_ws_%d", time.Now().UnixNano())
	type webResult struct {
		Type             string `json:"type"`
		Title            string `json:"title"`
		URL              string `json:"url"`
		EncryptedContent string `json:"encrypted_content"`
		Snippet          string `json:"snippet,omitempty"`
	}
	blocks := make([]map[string]interface{}, 0, 3)
	nSearches := 0
	searchResultBlocks := make([]webResult, 0, len(results))
	for _, r := range results {
		title := r.Title
		if title == "" {
			title = "(untitled)"
		}
		searchResultBlocks = append(searchResultBlocks, webResult{
			Type: "web_search_result", Title: title, URL: r.URL,
			EncryptedContent: "bG9jYWwtc2VhcmNo", Snippet: r.Snippet,
		})
	}
	if searched {
		nSearches = 1
		blocks = append(blocks,
			map[string]interface{}{
				"type": "server_tool_use", "id": toolUseID, "name": "web_search",
				"input": map[string]interface{}{"query": query},
			},
			map[string]interface{}{
				"type": "web_search_tool_result", "tool_use_id": toolUseID,
				"content": searchResultBlocks,
			},
		)
	}
	blocks = append(blocks, map[string]interface{}{"type": "text", "text": text})

	if !stream {
		msg := map[string]interface{}{
			"id": id, "type": "message", "role": "assistant", "model": model,
			"content": blocks, "stop_reason": "end_turn", "stop_sequence": nil,
			"usage": map[string]interface{}{
				"input_tokens": 0, "output_tokens": len(text) / 4,
				"server_tool_use": map[string]interface{}{"web_search_requests": nSearches},
			},
		}
		out, _ := json.Marshal(msg)
		return out, "application/json"
	}

	var sb strings.Builder
	writeEvent := func(event string, v interface{}) {
		b, _ := json.Marshal(v)
		sb.WriteString("event: ")
		sb.WriteString(event)
		sb.WriteString("\ndata: ")
		sb.Write(b)
		sb.WriteString("\n\n")
	}
	writeEvent("message_start", map[string]interface{}{
		"type": "message_start",
		"message": map[string]interface{}{
			"id": id, "type": "message", "role": "assistant", "model": model,
			"content": []interface{}{}, "stop_reason": nil, "stop_sequence": nil,
			"usage": map[string]interface{}{"input_tokens": 0, "output_tokens": 0},
		},
	})
	idx := 0
	if searched {
		writeEvent("content_block_start", map[string]interface{}{
			"type": "content_block_start", "index": idx,
			"content_block": map[string]interface{}{
				"type": "server_tool_use", "id": toolUseID, "name": "web_search", "input": map[string]interface{}{},
			},
		})
		inputJSON, _ := json.Marshal(map[string]interface{}{"query": query})
		writeEvent("content_block_delta", map[string]interface{}{
			"type": "content_block_delta", "index": idx,
			"delta": map[string]interface{}{"type": "input_json_delta", "partial_json": string(inputJSON)},
		})
		writeEvent("content_block_stop", map[string]interface{}{"type": "content_block_stop", "index": idx})
		idx++
		writeEvent("content_block_start", map[string]interface{}{
			"type": "content_block_start", "index": idx,
			"content_block": map[string]interface{}{
				"type": "web_search_tool_result", "tool_use_id": toolUseID, "content": searchResultBlocks,
			},
		})
		writeEvent("content_block_stop", map[string]interface{}{"type": "content_block_stop", "index": idx})
		idx++
	}
	writeEvent("content_block_start", map[string]interface{}{
		"type": "content_block_start", "index": idx,
		"content_block": map[string]interface{}{"type": "text", "text": ""},
	})
	writeEvent("content_block_delta", map[string]interface{}{
		"type": "content_block_delta", "index": idx,
		"delta": map[string]interface{}{"type": "text_delta", "text": text},
	})
	writeEvent("content_block_stop", map[string]interface{}{"type": "content_block_stop", "index": idx})
	writeEvent("message_delta", map[string]interface{}{
		"type":  "message_delta",
		"delta": map[string]interface{}{"stop_reason": "end_turn", "stop_sequence": nil},
		"usage": map[string]interface{}{
			"input_tokens": 0, "output_tokens": len(text) / 4,
			"server_tool_use": map[string]interface{}{"web_search_requests": nSearches},
		},
	})
	writeEvent("message_stop", map[string]interface{}{"type": "message_stop"})
	return []byte(sb.String()), "text/event-stream"
}

// Switches returns this module's switch point list (webfetch preflight + websearch local).
func webSearchSwitches() []pluginmanager.Switch {
	return []pluginmanager.Switch{{
		Path:  SwitchWebSearchLocal,
		Title: i18n.T("WebSearch: answer side-queries locally", nil),
		Why: i18n.T("turned off, Claude Code's WebSearch side-query goes upstream unchanged; "+
			"upstreams that do not implement web_search_20250305 return plain text and WebSearch shows no results", nil),
		Danger:  pluginmanager.DangerQuirk,
		Default: true,
	}}
}

// SwitchWebSearchLocal toggles local answering without disabling the plugin registry entry.
const SwitchWebSearchLocal = "claudecode.websearch-local"
