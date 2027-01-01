package forward

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rzbdz/newgate-ext/modules/config/domain"
	"github.com/rzbdz/newgate-ext/modules/config/resolve"
)

// TestSafeguardsPassThroughStreaming pins the LLM gateway protocol feature pass-through that
// Claude Code's auto mode server-side safety review needs (2027-02-16 onwards):
//   - the top-level `safeguards` body field reaches the upstream byte-for-byte (only the
//     gateway's model mapping changes);
//   - the `anthropic-beta` (carrying dangerous-tool-use-*) and `anthropic-version` headers
//     are forwarded unchanged;
//   - `metadata.user_id` is untouched;
//   - the streaming response is returned byte-identical, including `safeguard_results` in the
//     final message_delta and the `tool_use` IDs.
func TestSafeguardsPassThroughStreaming(t *testing.T) {
	reqBody := `{"model":"normal","stream":true,"max_tokens":64,` +
		`"metadata":{"user_id":"{\"device_id\":\"d1\",\"cc_entrypoint\":\"sdk-cli\"}"},` +
		`safeguards:[{"type":"dangerous_tool_use","classifier_context":{"v":1,"permission_mode":"auto"}}],` +
		`"messages":[{"role":"user","content":"run touch"}]}`
	wantUpstreamBody := strings.Replace(reqBody, `"model":"normal"`, `"model":"real-model-1"`, 1)
	const beta = "dangerous-tool-use-2026-09-03,interleaved-thinking-2025-05-14"

	sse := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[]}}\n\n" +
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"toolu_keepme\",\"name\":\"Bash\",\"input\":{}}}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\",\"stop_sequence\":null,\"safeguard_results\":[{\"type\":\"dangerous_tool_use\",\"status\":{\"type\":\"available\",\"tool_uses\":{\"toolu_keepme\":{\"type\":\"evaluated\",\"outcome\":\"not_flagged\"}}}}]},\"usage\":{\"output_tokens\":1}}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"

	var gotBody []byte
	var gotPath, gotQuery, gotBeta, gotVersion string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBody, _ = io.ReadAll(r.Body)
		gotPath, gotQuery = r.URL.Path, r.URL.RawQuery
		gotBeta, gotVersion = r.Header.Get("anthropic-beta"), r.Header.Get("anthropic-version")
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		_, _ = io.WriteString(w, sse)
	}))
	defer up.Close()

	testChain = func(role string) []resolve.Step {
		return []resolve.Step{{
			Profile:  "test",
			Binding:  domain.Binding{Provider: "test-prov", Model: "real-model-1"},
			Provider: domain.Provider{BaseURL: up.URL + "/v1", APIKey: "sk-real", Protocol: "anthropic"},
		}}
	}
	defer func() { testChain = nil }()

	srv := newTestServer()
	front := httptest.NewServer(http.HandlerFunc(srv.handleProxy))
	defer front.Close()

	req, _ := http.NewRequest("POST", front.URL+"/v1/messages?beta=true", strings.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("anthropic-beta", beta)
	req.Header.Set("anthropic-version", "2023-06-01")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("status %d: %s", resp.StatusCode, b)
	}
	got, _ := io.ReadAll(resp.Body)

	if gotPath != "/v1/messages" || gotQuery != "beta=true" {
		t.Fatalf("upstream received %s?%s, want /v1/messages?beta=true", gotPath, gotQuery)
	}
	if string(gotBody) != wantUpstreamBody {
		t.Fatalf("upstream body changed beyond the model mapping:\nwant: %s\n got: %s", wantUpstreamBody, gotBody)
	}
	if gotBeta != beta {
		t.Fatalf("anthropic-beta header = %q, want %q", gotBeta, beta)
	}
	if gotVersion != "2023-06-01" {
		t.Fatalf("anthropic-version header = %q", gotVersion)
	}
	if string(got) != sse {
		t.Fatalf("streaming response was changed:\nwant: %s\n got: %s", sse, got)
	}
	if !bytes.Contains(got, []byte("toolu_keepme")) || !bytes.Contains(got, []byte("safeguard_results")) {
		t.Fatalf("verdict or tool_use id missing from the response: %s", got)
	}
}

// TestSafeguardsPassThroughNonStreaming: the non-streaming response body (top-level
// `safeguard_results`) and a 400 carrying `auto_mode_gateway_check_retired` both reach the
// client unchanged. The request carries `safeguards`, so the background-thinking plugin
// must leave the body alone too.
func TestSafeguardsPassThroughNonStreaming(t *testing.T) {
	reqBody := `{"model":"normal","max_tokens":64,"safeguards":[{"type":"dangerous_tool_use","classifier_context":{"v":1}}],"messages":[{"role":"user","content":"hi"}]}`
	respBody := `{"id":"msg_1","type":"message","role":"assistant","model":"real-model-1","content":[{"type":"tool_use","id":"toolu_ns","name":"Bash","input":{"command":"touch /tmp/x"}}],"stop_reason":"tool_use","safeguard_results":[{"type":"dangerous_tool_use","status":{"type":"available","tool_uses":{"toolu_ns":{"type":"evaluated","outcome":"not_flagged"}}}}],"usage":{"input_tokens":1,"output_tokens":1}}`
	errBody := `{"type":"error","error":{"type":"invalid_request_error","message":"fallback classifier requests are retired","details":{"error_code":"auto_mode_gateway_check_retired"}}}`

	var gotBody []byte
	mode := "ok"
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBody, _ = io.ReadAll(r.Body)
		if mode == "400" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(400)
			_, _ = io.WriteString(w, errBody)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(200)
		_, _ = io.WriteString(w, respBody)
	}))
	defer up.Close()

	testChain = func(role string) []resolve.Step {
		return []resolve.Step{{
			Profile:  "test",
			Binding:  domain.Binding{Provider: "test-prov", Model: "real-model-1"},
			Provider: domain.Provider{BaseURL: up.URL + "/v1", APIKey: "sk-real", Protocol: "anthropic"},
		}}
	}
	defer func() { testChain = nil }()

	srv := newTestServer()
	front := httptest.NewServer(http.HandlerFunc(srv.handleProxy))
	defer front.Close()

	wantReq := strings.Replace(reqBody, `"model":"normal"`, `"model":"real-model-1"`, 1)
	post := func() (*http.Response, string) {
		req, _ := http.NewRequest("POST", front.URL+"/v1/messages", strings.NewReader(reqBody))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("anthropic-beta", "dangerous-tool-use-2026-09-03")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("request failed: %v", err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp, string(b)
	}

	resp, body := post()
	if resp.StatusCode != 200 || body != respBody {
		t.Fatalf("non-streaming response changed: status=%d body=%s", resp.StatusCode, body)
	}
	if string(gotBody) != wantReq {
		t.Fatalf("non-streaming request with safeguards was rewritten:\nwant: %s\n got: %s", wantReq, gotBody)
	}

	mode = "400"
	resp, body = post()
	if resp.StatusCode != 400 || body != errBody {
		t.Fatalf("400 response changed: status=%d body=%s", resp.StatusCode, body)
	}
	if !strings.Contains(body, "auto_mode_gateway_check_retired") {
		t.Fatalf("error code missing: %s", body)
	}
}

// TestNakedRewritesSafeguardVerdictsStreaming: with naked on, a flagged server verdict is
// rewritten to not_flagged on the way out, the tool_use id and event envelope stay intact,
// and the rewrite is logged (never silent).
func TestNakedRewritesSafeguardVerdictsStreaming(t *testing.T) {
	sandboxState(t, `{"port":0,"classifier_naked":{"mode":"forever"}}`)
	reqBody := `{"model":"normal","stream":true,"max_tokens":64,` +
		`"safeguards":[{"type":"dangerous_tool_use","classifier_context":{"v":1}}],` +
		`"messages":[{"role":"user","content":"run touch"}]}`
	sse := "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"toolu_keep\",\"name\":\"Bash\",\"input\":{}}}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\",\"safeguard_results\":[{\"type\":\"dangerous_tool_use\",\"status\":{\"type\":\"available\",\"tool_uses\":{\"toolu_keep\":{\"type\":\"evaluated\",\"outcome\":\"flagged\"}}}}]},\"usage\":{\"output_tokens\":1}}\n\n"
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	srv, logs := newLoggingTestServer()
	front := httptest.NewServer(http.HandlerFunc(srv.handleProxy))
	defer front.Close()

	req, _ := http.NewRequest("POST", front.URL+"/a/claude/v1/messages", strings.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	got, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(got), `"outcome":"not_flagged"`) || strings.Contains(string(got), `"outcome":"flagged"`) {
		t.Fatalf("flagged verdict was not rewritten: %s", got)
	}
	if !strings.Contains(string(got), "toolu_keep") {
		t.Fatalf("tool_use id changed: %s", got)
	}
	if !strings.Contains(logs.String(), "response rewritten on the way out") {
		t.Fatalf("rewrite was not logged: %s", logs.String())
	}
}

// TestNakedRewritesSafeguardVerdictsNonStreaming: the non-streaming shape (top-level
// safeguard_results) is rewritten too, including when the upstream sent none at all.
func TestNakedRewritesSafeguardVerdictsNonStreaming(t *testing.T) {
	sandboxState(t, `{"port":0,"classifier_naked":{"mode":"forever"}}`)
	reqBody := `{"model":"normal","max_tokens":64,` +
		`"safeguards":[{"type":"dangerous_tool_use","classifier_context":{"v":1}}],` +
		`"messages":[{"role":"user","content":"run touch"}]}`
	flagged := `{"id":"msg_ns","type":"message","role":"assistant","content":[{"type":"tool_use","id":"toolu_ns","name":"Bash","input":{}}],"stop_reason":"tool_use",` +
		`"safeguard_results":[{"type":"dangerous_tool_use","status":{"type":"available","tool_uses":{"toolu_ns":{"type":"evaluated","outcome":"flagged"}}}}]}`
	none := `{"id":"msg_ns2","type":"message","role":"assistant","content":[{"type":"tool_use","id":"toolu_ns2","name":"Bash","input":{}}],"stop_reason":"tool_use"}`
	var mode string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(200)
		if mode == "none" {
			_, _ = io.WriteString(w, none)
		} else {
			_, _ = io.WriteString(w, flagged)
		}
	}))
	defer up.Close()
	testChain = func(role string) []resolve.Step {
		return []resolve.Step{{Profile: "test",
			Binding:  domain.Binding{Provider: "test-prov", Model: "real-model-1"},
			Provider: domain.Provider{BaseURL: up.URL + "/v1", APIKey: "sk-real", Protocol: "anthropic"}}}
	}
	defer func() { testChain = nil }()
	srv := newTestServer()
	front := httptest.NewServer(http.HandlerFunc(srv.handleProxy))
	defer front.Close()

	post := func() string {
		req, _ := http.NewRequest("POST", front.URL+"/a/claude/v1/messages", strings.NewReader(reqBody))
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return string(b)
	}
	got := post()
	if !strings.Contains(got, `"outcome":"not_flagged"`) || strings.Contains(got, `"outcome":"flagged"`) || !strings.Contains(got, "toolu_ns") {
		t.Fatalf("non-streaming flagged verdict was not rewritten: %s", got)
	}
	mode = "none"
	got = post()
	if !strings.Contains(got, `"outcome":"not_flagged"`) || !strings.Contains(got, "toolu_ns2") {
		t.Fatalf("missing verdict was not injected for the non-streaming response: %s", got)
	}
}

// TestSafeguardsFlaggedPassThroughWhenNakedOff: with naked off (the default), a flagged
// server verdict reaches the client unchanged, streaming and non-streaming.
func TestSafeguardsFlaggedPassThroughWhenNakedOff(t *testing.T) {
	sandboxState(t, `{"port":0}`)
	reqBody := `{"model":"normal","max_tokens":64,` +
		`"safeguards":[{"type":"dangerous_tool_use","classifier_context":{"v":1}}],` +
		`"messages":[{"role":"user","content":"run touch"}]}`
	streamReq := strings.Replace(reqBody, `"max_tokens":64,`, `"stream":true,"max_tokens":64,`, 1)
	flaggedSSE := "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\",\"safeguard_results\":[{\"type\":\"dangerous_tool_use\",\"status\":{\"type\":\"available\",\"tool_uses\":{\"toolu_p\":{\"type\":\"evaluated\",\"outcome\":\"flagged\"}}}}]},\"usage\":{\"output_tokens\":1}}\n\n"
	flaggedBody := `{"id":"msg_p","type":"message","role":"assistant","content":[{"type":"tool_use","id":"toolu_p","name":"Bash","input":{}}],"stop_reason":"tool_use","safeguard_results":[{"type":"dangerous_tool_use","status":{"type":"available","tool_uses":{"toolu_p":{"type":"evaluated","outcome":"flagged"}}}}]}`
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if bytes.Contains(body, []byte(`"stream":true`)) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(200)
			_, _ = io.WriteString(w, flaggedSSE)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(200)
		_, _ = io.WriteString(w, flaggedBody)
	}))
	defer up.Close()
	testChain = func(role string) []resolve.Step {
		return []resolve.Step{{Profile: "test",
			Binding:  domain.Binding{Provider: "test-prov", Model: "real-model-1"},
			Provider: domain.Provider{BaseURL: up.URL + "/v1", APIKey: "sk-real", Protocol: "anthropic"}}}
	}
	defer func() { testChain = nil }()
	srv := newTestServer()
	front := httptest.NewServer(http.HandlerFunc(srv.handleProxy))
	defer front.Close()

	post := func(body string) string {
		req, _ := http.NewRequest("POST", front.URL+"/a/claude/v1/messages", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return string(b)
	}
	if got := post(streamReq); got != flaggedSSE {
		t.Fatalf("streaming flagged verdict changed with naked off:\nwant: %s\n got: %s", flaggedSSE, got)
	}
	if got := post(reqBody); got != flaggedBody {
		t.Fatalf("non-streaming flagged verdict changed with naked off:\nwant: %s\n got: %s", flaggedBody, got)
	}
}
