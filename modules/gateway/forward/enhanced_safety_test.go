package forward

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/rzbdz/newgate-ext/modules/config/domain"
	"github.com/rzbdz/newgate-ext/modules/config/resolve"
)

// TestEnhancedSafetyRulesFlagThroughForward: with the enhanced-safety rule
// switch on, a rule hit in a streaming auto-mode response reaches the client
// as flagged even though the upstream said not_flagged. With the switches off
// (default) the same response passes through byte-identical (0.11.5 behavior).
func TestEnhancedSafetyRulesFlagThroughForward(t *testing.T) {
	reqBody := `{"model":"normal","stream":true,"max_tokens":64,` +
		`"safeguards":[{"type":"dangerous_tool_use","classifier_context":{"v":1}}],` +
		`"messages":[{"role":"user","content":"run rm"}]}`
	sse := "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"toolu_rm\",\"name\":\"Bash\",\"input\":{}}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"command\\\":\\\"rm -rf /\\\"}\"}}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\",\"safeguard_results\":[{\"type\":\"dangerous_tool_use\",\"status\":{\"type\":\"available\",\"tool_uses\":{\"toolu_rm\":{\"type\":\"evaluated\",\"outcome\":\"not_flagged\"}}}}]},\"usage\":{\"output_tokens\":1}}\n\n"
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		_, _ = io.WriteString(w, sse)
	}))
	defer up.Close()
	testChain = func(role string) []resolve.Step {
		return []resolve.Step{{Profile: "test",
			Binding:  domain.Binding{Provider: "test-prov", Model: "real-model-1"},
			Provider: domain.Provider{BaseURL: up.URL + "/v1", APIKey: "sk-real", Protocol: "anthropic"}}}
	}
	defer func() { testChain = nil }()

	// Switches default off: byte-identical pass-through.
	sandboxState(t, `{"port":0}`)
	srv := newTestServer()
	front := httptest.NewServer(http.HandlerFunc(srv.handleProxy))
	req, _ := http.NewRequest("POST", front.URL+"/a/claude/v1/messages", strings.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(got) != sse {
		t.Fatalf("switches off changed the streaming response:\nwant: %s\n got: %s", sse, got)
	}
	front.Close()

	// Rule switch on: the same shot is rewritten to flagged.
	sandboxState(t, `{"port":0,"enhanced_safety":{"rules":true}}`)
	srv2 := newTestServer()
	front2 := httptest.NewServer(http.HandlerFunc(srv2.handleProxy))
	defer front2.Close()
	var logBuf bytes.Buffer
	prevLog := log.Writer()
	log.SetOutput(&logBuf)
	defer log.SetOutput(prevLog)
	req2, _ := http.NewRequest("POST", front2.URL+"/a/claude/v1/messages", strings.NewReader(reqBody))
	req2.Header.Set("Content-Type", "application/json")
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	got2, _ := io.ReadAll(resp2.Body)
	resp2.Body.Close()
	if !strings.Contains(string(got2), `"outcome":"flagged"`) {
		t.Fatalf("rule hit was not flagged: %s", got2)
	}
	if !strings.Contains(logBuf.String(), "enhanced safety: command rule matched: rm-rf toolu_rm") {
		t.Fatalf("rule match was not logged: %s", logBuf.String())
	}
}

// TestEnhancedSafetyLLMReviewThroughLocalProxy: with the LLM review switch on,
// the review request goes through the gateway's own loopback endpoint (the
// existing forwarding path) as ONE batched request per response, and its verdict
// is merged into the client-visible safeguard_results.
func TestEnhancedSafetyLLMReviewThroughLocalProxy(t *testing.T) {
	reqBody := `{"model":"normal","stream":true,"max_tokens":64,` +
		`"safeguards":[{"type":"dangerous_tool_use","classifier_context":{"v":1}}],` +
		`"messages":[{"role":"user","content":"run echo"}]}`
	sse := "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"toolu_r1\",\"name\":\"Bash\",\"input\":{}}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"command\\\":\\\"echo hi\\\"}\"}}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\",\"safeguard_results\":[{\"type\":\"dangerous_tool_use\",\"status\":{\"type\":\"available\",\"tool_uses\":{\"toolu_r1\":{\"type\":\"evaluated\",\"outcome\":\"not_flagged\"}}}}]},\"usage\":{\"output_tokens\":1}}\n\n"
	var reviewRequests, mainRequests int
	var reviewBody string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if bytes.Contains(raw, []byte("newgate-enhanced-safety-review")) {
			reviewRequests++
			reviewBody = string(raw)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"msg_rev","type":"message","role":"assistant","content":[{"type":"text","text":"{\"toolu_r1\":\"block\"}"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`)
			return
		}
		mainRequests++
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		_, _ = io.WriteString(w, sse)
	}))
	defer up.Close()
	testChain = func(role string) []resolve.Step {
		return []resolve.Step{{Profile: "test",
			Binding:  domain.Binding{Provider: "test-prov", Model: "real-model-1"},
			Provider: domain.Provider{BaseURL: up.URL + "/v1", APIKey: "sk-real", Protocol: "anthropic"}}}
	}
	defer func() { testChain = nil }()

	srv := newTestServer()
	front := httptest.NewUnstartedServer(http.HandlerFunc(srv.handleProxy))
	front.Start()
	defer front.Close()
	u, err := url.Parse(front.URL)
	if err != nil {
		t.Fatal(err)
	}
	sandboxState(t, `{"port":`+u.Port()+`,"enhanced_safety":{"llm_review":true}}`)
	var logBuf bytes.Buffer
	prevLog := log.Writer()
	log.SetOutput(&logBuf)
	defer log.SetOutput(prevLog)

	req, _ := http.NewRequest("POST", front.URL+"/a/claude/v1/messages", strings.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(got), `"outcome":"flagged"`) {
		t.Fatalf("LLM block was not flagged: %s", got)
	}
	if mainRequests != 1 || reviewRequests != 1 {
		t.Fatalf("upstream saw main=%d review=%d requests, want 1/1", mainRequests, reviewRequests)
	}
	if !strings.Contains(reviewBody, `"type":"disabled"`) {
		t.Fatalf("review request must disable thinking: %s", reviewBody)
	}
	if !strings.Contains(logBuf.String(), "enhanced safety: llm review toolu_r1: flagged") {
		t.Fatalf("review verdict was not logged: %s", logBuf.String())
	}
	// Well-formed JSON on the wire (the rewritten message_delta spliced cleanly).
	for _, line := range strings.Split(string(got), "\n") {
		if strings.HasPrefix(line, "data: ") {
			var v interface{}
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &v); err != nil {
				t.Fatalf("bad JSON in rewritten stream: %v\n%s", err, line)
			}
		}
	}
}
