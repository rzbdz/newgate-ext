package system_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rzbdz/newgate-ext/modules/config/domain"
	"github.com/rzbdz/newgate-ext/modules/config/store"
	"github.com/rzbdz/newgate-ext/testing/system"
)

const sideQueryBody = `{"model":"normal","stream":true,"max_tokens":32000,
"tools":[{"type":"web_search_20250305","name":"web_search","max_uses":8,"allowed_domains":["go.dev","pkg.go.dev"]}],
"system":[{"type":"text","text":"x-anthropic-billing-header"},{"type":"text","text":"You are a Claude agent"},{"type":"text","text":"You run a web search for another Claude model, which is waiting on the result and can search again."}],
"messages":[{"role":"user","content":[{"type":"text","text":"Perform a web search for the query: golang release"}]}]}`

const testBingRSS = `<rss version="2.0"><channel>
<item><title>Go Downloads</title><link>https://go.dev/dl/</link><description>Download Go</description></item>
<item><title>Go 1.27 Release Notes</title><link>https://go.dev/doc/devel/release</link><description>Release history</description></item>
<item><title>Other site</title><link>https://example.com/go</link><description>Not allowed</description></item>
</channel></rss>`

// TestWebSearchSideQueryAnsweredLocallyByDefault: with no override, newgate answers the
// Claude Code WebSearch side-query itself through the search backend (Bing RSS pointed at
// a local fake here, so no test goes out). The main-agent shape is never touched; the
// upstream receives zero requests; the SSE body carries the canonical server-tool blocks.
func TestWebSearchSideQueryAnsweredLocallyByDefault(t *testing.T) {
	bing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, testBingRSS)
	}))
	defer bing.Close()
	t.Setenv("NEWGATE_WEBSEARCH_BING_ENDPOINT", bing.URL)

	h := system.Start(t)
	resp := h.Post("/a/claude/v1/messages", sideQueryBody)
	body := system.ReadBody(t, resp)

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d; body=%s", resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Errorf("Content-Type = %q, want text/event-stream", ct)
	}
	if route := resp.Header.Get("X-Newgate-Route"); route != "naked:claude-websearch" {
		t.Errorf("X-Newgate-Route = %q, want naked:claude-websearch", route)
	}
	for _, want := range []string{"server_tool_use", "web_search_tool_result", "https://go.dev/doc/devel/release"} {
		if !strings.Contains(body, want) {
			t.Errorf("response missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "https://example.com/go") {
		t.Error("allowed_domains filter was not applied")
	}
	if h.Upstream.Count() != 0 {
		t.Errorf("local answer must not call the upstream, got %d requests", h.Upstream.Count())
	}
	if !h.WaitForLog(t, "answered locally by bing") {
		t.Errorf("short circuit was silent in the proxy log:\n%s", h.Logs())
	}
}

// TestWebSearchSideQueryPassesThroughToOverride: with websearch_override set (e.g.
// minimax/MiniMax-M3), the side-query is routed to that binding unchanged -- the upstream
// receives the original web_search_20250305 tool request, and no local search runs.
func TestWebSearchSideQueryPassesThroughToOverride(t *testing.T) {
	h := system.Start(t)

	b, _ := json.Marshal(domain.Binding{Provider: "upstream-b", Model: "model-large"})
	st := store.LoadState()
	if st.ModuleConfig == nil {
		st.ModuleConfig = map[string][]byte{}
	}
	st.ModuleConfig["websearch_override"] = b
	if err := store.SaveState(st); err != nil {
		t.Fatal(err)
	}

	// Wait for the watcher to swap the snapshot (1s poll; state.json is read from disk).
	time.Sleep(1500 * time.Millisecond)
	deadline := time.Now().Add(4 * time.Second)
	var resp *http.Response
	for {
		resp = h.Post("/a/claude/v1/messages", sideQueryBody)
		system.ReadBody(t, resp)
		if h.Upstream.Count() > 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if h.Upstream.Count() == 0 {
		t.Fatal("override did not take effect: the side-query never reached the upstream (watcher reload?)")
	}
	recs := h.Upstream.Requests()
	last := recs[len(recs)-1]
	if !strings.Contains(string(last.Body), `"web_search_20250305"`) {
		t.Errorf("upstream did not receive the original side-query shape:\n%s", last.Body)
	}
	var payload struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(last.Body, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Model != "model-large" {
		t.Errorf("upstream model = %q, want model-large (the override binding)", payload.Model)
	}
}
