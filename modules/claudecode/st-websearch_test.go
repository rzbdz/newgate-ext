package claudecode

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rzbdz/newgate-ext/modules/config/domain"
	"github.com/rzbdz/newgate-ext/modules/gateway/special"
	"github.com/rzbdz/newgate-ext/modules/pluginmanager"
)

const sideQueryBody = `{"model":"normal","stream":true,"max_tokens":32000,
"tools":[{"type":"web_search_20250305","name":"web_search","max_uses":8,"allowed_domains":["go.dev","pkg.go.dev"]}],
"system":[{"type":"text","text":"x-anthropic-billing-header: cc_version=2.1.348.25d"},{"type":"text","text":"You are a Claude agent"},{"type":"text","text":"You run a web search for another Claude model, which is waiting on the result and can search again."}],
"messages":[{"role":"user","content":[{"type":"text","text":"Perform a web search for the query: golang release"}]}]}`

func TestWebSearchRecognizesOnlyTheSideQuery(t *testing.T) {
	req := &special.Request{Agent: ID}
	if !isWebSearchSideQuery([]byte(sideQueryBody), req) {
		t.Fatal("the captured side-query shape must match")
	}
	cases := []struct {
		name string
		body string
		req  *special.Request
		want bool
	}{
		{"main request with client WebSearch tool", `{"model":"normal","tools":[{"name":"WebSearch","input_schema":{"type":"object"}},{"name":"Bash"}]}`, req, false},
		{"title generation (no tools)", `{"model":"light","messages":[{"role":"user","content":"write title"}]}`, req, false},
		{"other client", sideQueryBody, &special.Request{Agent: "opencode"}, false},
		{"nil request", sideQueryBody, nil, false},
		{"empty tools", `{"model":"normal","tools":[]}`, req, false},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			if got := isWebSearchSideQuery([]byte(tt.body), tt.req); got != tt.want {
				t.Fatalf("isWebSearchSideQuery = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestWebSearchExtractsQueryAndDomains(t *testing.T) {
	sq, ok := extractSideQuery([]byte(sideQueryBody))
	if !ok {
		t.Fatal("extractSideQuery did not recognize the captured shape")
	}
	if sq.Query != "golang release" {
		t.Errorf("query = %q, want golang release", sq.Query)
	}
	if len(sq.Allowed) != 2 || sq.Allowed[0] != "go.dev" {
		t.Errorf("allowed = %v", sq.Allowed)
	}
	blocked := strings.Replace(sideQueryBody, `"allowed_domains":["go.dev","pkg.go.dev"]`, `"blocked_domains":["example.com"]`, 1)
	sq, ok = extractSideQuery([]byte(blocked))
	if !ok || len(sq.Blocked) != 1 || sq.Blocked[0] != "example.com" {
		t.Fatalf("blocked_domains not extracted: %+v ok=%v", sq, ok)
	}
}

func TestCleanWebSearchQueryStripsClientWrapper(t *testing.T) {
	for in, want := range map[string]string{
		"Perform a web search for the query: golang release":  "golang release",
		"Perform a web search for the query:\ngolang release": "golang release",
		"  \"quoted query\" ": "quoted query",
	} {
		if got := cleanWebSearchQuery(in); got != want {
			t.Errorf("cleanWebSearchQuery(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFilterSearchResultsHonoursDomainLists(t *testing.T) {
	in := []searchResult{
		{Title: "A", URL: "https://go.dev/doc/devel/release"},
		{Title: "B", URL: "https://pkg.go.dev/golang.org/x/tools"},
		{Title: "C", URL: "https://blog.example.com/go"},
		{Title: "D", URL: "https://evil-go.dev.attacker.test/"},
	}
	got := filterSearchResults(in, []string{"go.dev", "pkg.go.dev"}, nil)
	if len(got) != 2 || got[0].Title != "A" || got[1].Title != "B" {
		t.Fatalf("allowed filter = %+v", got)
	}
	got = filterSearchResults(in, nil, []string{"pkg.go.dev", "example.com"})
	if len(got) != 2 || got[0].Title != "A" || got[1].Title != "D" {
		t.Fatalf("blocked filter = %+v", got)
	}
}

func TestParseBingRSS(t *testing.T) {
	rss := `<?xml version="1.0" encoding="utf-8" ?><rss version="2.0"><channel>
<item><title>Go Downloads</title><link>https://go.dev/dl/</link><description>Download &amp; install Go</description><pubDate>Tue, 15 Dec 2026 23:28:00 GMT</pubDate></item>
<item><title>Release notes</title><link>https://go.dev/doc/devel/release</link><description>&lt;b&gt;Release&lt;/b&gt; history</description></item>
</channel></rss>`
	got, err := parseBingRSS([]byte(rss))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Title != "Go Downloads" || got[0].Snippet != "Download & install Go" || got[0].Date == "" {
		t.Fatalf("parsed = %+v", got)
	}
	if got[1].Snippet != "Release history" {
		t.Errorf("HTML in description not stripped: %q", got[1].Snippet)
	}
}

// fakeSearchServer returns a local Bing-RSS-shaped endpoint, so no test goes out.
func fakeSearchServer(t *testing.T, bodies ...string) *httptest.Server {
	t.Helper()
	i := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("format") != "rss" {
			t.Errorf("backend did not ask for RSS: %s", r.URL.RawQuery)
		}
		if r.URL.Query().Get("q") == "" {
			t.Errorf("backend sent no q parameter")
		}
		body := bodies[0]
		if i < len(bodies) {
			body = bodies[i]
		}
		i++
		w.Header().Set("Content-Type", "application/rss+xml")
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

const testRSS = `<rss version="2.0"><channel>
<item><title>Go Downloads</title><link>https://go.dev/dl/</link><description>Download Go</description></item>
<item><title>Go 1.27 Release Notes</title><link>https://go.dev/doc/devel/release</link><description>Release history</description></item>
<item><title>Other site</title><link>https://example.com/go</link><description>Not allowed</description></item>
</channel></rss>`

func TestWebSearchRespondsLocallyWithCanonicalSSE(t *testing.T) {
	srv := fakeSearchServer(t, testRSS)
	t.Setenv("NEWGATE_WEBSEARCH_BING_ENDPOINT", srv.URL)
	body, ct, ok := webSearch{}.RespondTyped([]byte(sideQueryBody), &special.Request{Agent: ID, InModel: "normal", Stream: true}, &domain.State{})
	if !ok {
		t.Fatal("side-query was not answered locally")
	}
	if ct != "text/event-stream" {
		t.Fatalf("content type = %q, want text/event-stream", ct)
	}
	text := string(body)
	for _, want := range []string{
		"event: message_start", "server_tool_use", "web_search_tool_result",
		"https://go.dev/doc/devel/release", "web_search_requests",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("SSE response is missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "https://example.com/go") {
		t.Error("disallowed domain leaked into results")
	}
	if !strings.Contains(text, "event: message_stop") {
		t.Error("SSE response did not end with message_stop")
	}
}

func TestWebSearchRespondsLocallyWithNonStreamJSON(t *testing.T) {
	srv := fakeSearchServer(t, testRSS)
	t.Setenv("NEWGATE_WEBSEARCH_BING_ENDPOINT", srv.URL)
	body, ct, ok := webSearch{}.RespondTyped([]byte(sideQueryBody), &special.Request{Agent: ID, InModel: "normal", Stream: false}, &domain.State{})
	if !ok {
		t.Fatal("non-stream side-query was not answered")
	}
	if ct != "application/json" {
		t.Fatalf("content type = %q", ct)
	}
	var doc struct {
		Type    string `json:"type"`
		Content []struct {
			Type    string `json:"type"`
			Name    string `json:"name"`
			Content []struct {
				URL string `json:"url"`
			} `json:"content"`
		} `json:"content"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatalf("not valid JSON: %v\n%s", err, body)
	}
	if doc.Type != "message" || len(doc.Content) != 3 || doc.Content[0].Type != "server_tool_use" || doc.Content[1].Type != "web_search_tool_result" || doc.Content[2].Type != "text" {
		t.Fatalf("non-canonical block sequence: %+v", doc)
	}
	if len(doc.Content[1].Content) != 2 {
		t.Fatalf("expected two allowed results, got %+v", doc.Content[1].Content)
	}
}

func TestWebSearchDegradesToTextWhenBackendFails(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "http://example.invalid", nil)
	_ = req
	old := webSearchHTTPGet
	webSearchHTTPGet = func(ctx context.Context, r *http.Request) (*http.Response, error) {
		return nil, io.ErrUnexpectedEOF
	}
	t.Cleanup(func() { webSearchHTTPGet = old })
	body, _, ok := webSearch{}.RespondTyped([]byte(sideQueryBody), &special.Request{Agent: ID, InModel: "normal", Stream: false}, &domain.State{})
	if !ok {
		t.Fatal("failure path must still answer (HTTP 200 text) instead of dropping the request")
	}
	var doc map[string]interface{}
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatalf("degraded response is not JSON: %v", err)
	}
	if strings.Contains(string(body), `"type":"server_tool_use"`) {
		t.Errorf("failed search must not emit a server_tool_use block: %s", body)
	}
	if !strings.Contains(string(body), "unavailable") {
		t.Errorf("degraded response should say unavailable: %s", body)
	}
}

func TestWebSearchOverrideRoutesInsteadOfLocal(t *testing.T) {
	raw, _ := json.Marshal(domain.Binding{Provider: "minimax", Model: "MiniMax-M3"})
	state := &domain.State{ModuleConfig: map[string][]byte{WebSearchOverrideKey: raw}}
	req := &special.Request{Agent: ID, InModel: "normal", Tier: "normal", Stream: true}
	decision, ok := webSearch{}.Route([]byte(sideQueryBody), req, state)
	if !ok {
		t.Fatal("override configured but Route did not claim the side-query")
	}
	if decision.Head == nil || decision.Head.Provider != "minimax" || decision.Head.Model != "MiniMax-M3" {
		t.Fatalf("route decision head = %+v", decision.Head)
	}
	if _, _, local := (webSearch{}).RespondTyped([]byte(sideQueryBody), req, state); local {
		t.Fatal("with an override set, Respond must decline so Route can pass through")
	}
	if len((webSearch{}).Bindings(state)) != 1 {
		t.Error("Bindings should report the override binding for metrics")
	}
}

func TestWebSearchSwitchOffLetsRequestGoUpstream(t *testing.T) {
	cfg := pluginmanager.Config{Off: map[string]pluginmanager.Entry{SwitchWebSearchLocal: {}}}
	raw, _ := cfg.Marshal()
	state := &domain.State{ModuleConfig: map[string][]byte{pluginmanager.StateKey: raw}}
	if _, _, ok := (webSearch{}).RespondTyped([]byte(sideQueryBody), &special.Request{Agent: ID}, state); ok {
		t.Fatal("switch off: must not answer locally")
	}
}

func TestWebSearchInvalidOverrideDoesNotBreakLocal(t *testing.T) {
	state := &domain.State{ModuleConfig: map[string][]byte{WebSearchOverrideKey: []byte(`{"provider":"only"}`)}}
	if _, ok := (webSearch{}).Route([]byte(sideQueryBody), &special.Request{Agent: ID}, state); ok {
		t.Fatal("invalid override must not route")
	}
	items := (webSearch{}).Status(state)
	if len(items) != 1 || !strings.Contains(items[0].Value, "not valid") {
		t.Fatalf("status should report the invalid config: %+v", items)
	}
}
