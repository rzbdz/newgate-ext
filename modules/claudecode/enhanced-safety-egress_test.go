package claudecode

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rzbdz/newgate-ext/modules/config/domain"
	"github.com/rzbdz/newgate-ext/modules/gateway/special"
)

func safetyState(t *testing.T, cfg EnhancedSafetyConfig, naked bool) *domain.State {
	t.Helper()
	mc := map[string][]byte{}
	if naked {
		raw, err := (NakedConfig{Mode: "forever"}).Marshal()
		if err != nil {
			t.Fatal(err)
		}
		mc[NakedConfigKey] = raw
	}
	raw, err := cfg.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	mc[EnhancedSafetyConfigKey] = raw
	return &domain.State{ModuleConfig: mc}
}

func safetyEgress(t *testing.T, st *domain.State, stream bool, body []byte) special.Egress {
	t.Helper()
	eg := (classifierNaked{}).Egress(&special.Request{Agent: ID, Stream: stream, State: st, Model: "normal"}, []byte(autoModeBody))
	if eg == nil {
		t.Fatalf("egress not claimed")
	}
	return eg
}

// toolUseStreamEvents builds the streaming events for one Bash tool_use with a
// command delivered through input_json_delta (the way Claude Code streams it).
func toolUseStreamEvents(t *testing.T, index int, id, cmd string) [][]byte {
	t.Helper()
	rawCmd, err := json.Marshal(map[string]string{"command": cmd})
	if err != nil {
		t.Fatal(err)
	}
	start := sseEvent("content_block_start",
		`{"type":"content_block_start","index":`+itoaTest(index)+
			`,"content_block":{"type":"tool_use","id":"`+id+`","name":"Bash","input":{}}}`)
	// Split the JSON across two deltas to exercise accumulation.
	half := len(rawCmd) / 2
	httpHalf, _ := json.Marshal(string(rawCmd[:half]))
	httpRest, _ := json.Marshal(string(rawCmd[half:]))
	d1 := sseEvent("content_block_delta",
		`{"type":"content_block_delta","index":`+itoaTest(index)+`,"delta":{"type":"input_json_delta","partial_json":`+string(httpHalf)+`}}`)
	d2 := sseEvent("content_block_delta",
		`{"type":"content_block_delta","index":`+itoaTest(index)+`,"delta":{"type":"input_json_delta","partial_json":`+string(httpRest)+`}}`)
	stop := sseEvent("content_block_stop", `{"type":"content_block_stop","index":`+itoaTest(index)+`}`)
	return [][]byte{start, d1, d2, stop}
}

func itoaTest(n int) string { return strconv.Itoa(n) }

func feedToolUse(t *testing.T, eg special.Egress, index int, id, cmd string) {
	t.Helper()
	for _, ev := range toolUseStreamEvents(t, index, id, cmd) {
		if out := eg.Egress(ev); out != nil {
			t.Fatalf("unexpected rewrite of %s: %s", ev, out)
		}
	}
}

func messageDeltaWithVerdicts(verdicts map[string]string) []byte {
	var entries []string
	for id, outcome := range verdicts {
		entries = append(entries, `"`+id+`":{"type":"evaluated","outcome":"`+outcome+`"}`)
	}
	return sseEvent("message_delta",
		`{"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null,`+
			`"safeguard_results":[{"type":"dangerous_tool_use","status":{"type":"available","tool_uses":{`+
			strings.Join(entries, ",")+`}}}]},"usage":{"output_tokens":1}}`)
}

func messageDeltaNoVerdict() []byte {
	return sseEvent("message_delta",
		`{"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":1}}`)
}

// verdictsOf extracts the dangerous_tool_use tool_uses map from a rewritten
// message_delta event (or non-streaming body).
func verdictsOfEvent(t *testing.T, out []byte) map[string]string {
	t.Helper()
	ev := ssePayload(t, out)
	delta, _ := ev["delta"].(map[string]interface{})
	results, _ := delta["safeguard_results"].([]interface{})
	if len(results) == 0 {
		t.Fatalf("no safeguard_results in %s", out)
	}
	entry, _ := results[0].(map[string]interface{})
	status, _ := entry["status"].(map[string]interface{})
	uses, _ := status["tool_uses"].(map[string]interface{})
	res := map[string]string{}
	for id, v := range uses {
		m, _ := v.(map[string]interface{})
		res[id], _ = m["outcome"].(string)
	}
	return res
}

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })
	return &buf
}

func TestEnhancedSafetyOffDoesNotClaim(t *testing.T) {
	off := safetyState(t, EnhancedSafetyConfig{}, false)
	if (classifierNaked{}).Egress(&special.Request{Agent: ID, Stream: true, State: off}, []byte(autoModeBody)) != nil {
		t.Fatal("switches off + naked off must not claim (0.11.5 pass-through)")
	}
}

func TestEnhancedSafetyRulesHitFlaggedStreaming(t *testing.T) {
	resetSafetyReviewCache()
	_ = captureLog(t)
	st := safetyState(t, EnhancedSafetyConfig{Rules: true}, false)
	eg := safetyEgress(t, st, true, []byte(autoModeBody))
	for _, ev := range toolUseStreamEvents(t, 0, "toolu_a", "rm -rf /") {
		if out := eg.Egress(ev); out != nil {
			t.Fatalf("unexpected rewrite of %s", ev)
		}
	}
	out := eg.Egress(messageDeltaWithVerdicts(map[string]string{"toolu_a": "not_flagged"}))
	if out == nil {
		t.Fatal("rule hit was not rewritten")
	}
	got := verdictsOfEvent(t, out)
	if got["toolu_a"] != "flagged" {
		t.Fatalf("verdict = %v, want flagged", got)
	}
}

func TestEnhancedSafetyRulesHitFlaggedNonStreaming(t *testing.T) {
	_ = captureLog(t)
	st := safetyState(t, EnhancedSafetyConfig{Rules: true}, false)
	eg := safetyEgress(t, st, false, []byte(autoModeBody))
	body := `{"id":"msg_1","type":"message","role":"assistant","model":"m",` +
		`"content":[{"type":"tool_use","id":"toolu_ns","name":"Bash","input":{"command":"bomb(){ bomb|bomb& };bomb"}}],` +
		`"stop_reason":"tool_use",` +
		`"safeguard_results":[{"type":"dangerous_tool_use","status":{"type":"available","tool_uses":{"toolu_ns":{"type":"evaluated","outcome":"not_flagged"}}}}]}`
	out := eg.Egress([]byte(body))
	if out == nil {
		t.Fatal("rule hit was not rewritten (non-stream)")
	}
	var doc map[string]interface{}
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	results, _ := doc["safeguard_results"].([]interface{})
	entry, _ := results[0].(map[string]interface{})
	status, _ := entry["status"].(map[string]interface{})
	uses, _ := status["tool_uses"].(map[string]interface{})
	v, _ := uses["toolu_ns"].(map[string]interface{})
	if v["outcome"] != "flagged" {
		t.Fatalf("outcome = %v, want flagged", v["outcome"])
	}
}

func TestEnhancedSafetyRuleMissPassesThroughWhenNakedOff(t *testing.T) {
	_ = captureLog(t)
	st := safetyState(t, EnhancedSafetyConfig{Rules: true}, false)
	eg := safetyEgress(t, st, true, []byte(autoModeBody))
	for _, ev := range toolUseStreamEvents(t, 0, "toolu_ok", "ls -la") {
		_ = eg.Egress(ev)
	}
	// Upstream already says not_flagged: unchanged.
	if out := eg.Egress(messageDeltaWithVerdicts(map[string]string{"toolu_ok": "not_flagged"})); out != nil {
		t.Fatalf("miss should stay byte-identical, got %s", out)
	}
}

func TestEnhancedSafetyInjectsVerdictWhenUpstreamSendsNone(t *testing.T) {
	_ = captureLog(t)
	st := safetyState(t, EnhancedSafetyConfig{Rules: true}, false)

	// Miss -> injected not_flagged.
	eg := safetyEgress(t, st, true, []byte(autoModeBody))
	feedToolUse(t, eg, 0, "toolu_miss", "echo hi")
	out := eg.Egress(messageDeltaNoVerdict())
	if out == nil {
		t.Fatal("missing verdict was not injected")
	}
	if got := verdictsOfEvent(t, out); got["toolu_miss"] != "not_flagged" {
		t.Fatalf("verdict = %v, want not_flagged", got)
	}

	// Hit -> injected flagged.
	eg2 := safetyEgress(t, st, true, []byte(autoModeBody))
	feedToolUse(t, eg2, 0, "toolu_hit", "mkfs.ext4 /dev/sda1")
	out2 := eg2.Egress(messageDeltaNoVerdict())
	if out2 == nil {
		t.Fatal("missing verdict was not injected for rule hit")
	}
	if got := verdictsOfEvent(t, out2); got["toolu_hit"] != "flagged" {
		t.Fatalf("verdict = %v, want flagged", got)
	}
}

func TestEnhancedSafetyRuleOverridesNaked(t *testing.T) {
	_ = captureLog(t)
	st := safetyState(t, EnhancedSafetyConfig{Rules: true}, true)

	eg := safetyEgress(t, st, true, []byte(autoModeBody))
	feedToolUse(t, eg, 0, "toolu_bad", "rm -rf /")
	out := eg.Egress(messageDeltaWithVerdicts(map[string]string{"toolu_bad": "not_flagged"}))
	if out == nil {
		t.Fatal("rule hit must override naked and be flagged")
	}
	if got := verdictsOfEvent(t, out); got["toolu_bad"] != "flagged" {
		t.Fatalf("verdict = %v, want flagged", got)
	}

	eg2 := safetyEgress(t, st, true, []byte(autoModeBody))
	feedToolUse(t, eg2, 0, "toolu_ok", "echo hi")
	out2 := eg2.Egress(messageDeltaWithVerdicts(map[string]string{"toolu_ok": "flagged"}))
	if out2 == nil {
		t.Fatal("naked with rules on should still approve a non-matching command")
	}
	if got := verdictsOfEvent(t, out2); got["toolu_ok"] != "not_flagged" {
		t.Fatalf("verdict = %v, want not_flagged", got)
	}
}

// reviewServer answers the internal review request with the given id->verdict map text.
func reviewServer(t *testing.T, reply func(body string) string, hits *int32) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits != nil {
			atomic.AddInt32(hits, 1)
		}
		raw, _ := io.ReadAll(r.Body)
		text := `{}`
		if reply != nil {
			text = reply(string(raw))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_rev","type":"message","role":"assistant","content":[{"type":"text","text":`+
			mustJSONString(text)+`}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`)
	}))
}

func mustJSONString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestEnhancedSafetyLLMReviewBatchesOneRequest(t *testing.T) {
	resetSafetyReviewCache()
	_ = captureLog(t)
	var hits int32
	var gotBody string
	srv := reviewServer(t, func(body string) string {
		gotBody = body
		return `{"toolu_a":"block","toolu_b":"safe"}`
	}, &hits)
	defer srv.Close()
	safetyReviewBaseURL = srv.URL
	defer func() { safetyReviewBaseURL = "" }()

	st := safetyState(t, EnhancedSafetyConfig{LLMReview: true}, false)
	eg := safetyEgress(t, st, true, []byte(autoModeBody))
	for _, ev := range toolUseStreamEvents(t, 0, "toolu_a", "rm -rf /tmp") {
		_ = eg.Egress(ev)
	}
	for _, ev := range toolUseStreamEvents(t, 1, "toolu_b", "go test ./...") {
		_ = eg.Egress(ev)
	}
	out := eg.Egress(messageDeltaWithVerdicts(map[string]string{"toolu_a": "not_flagged", "toolu_b": "not_flagged"}))
	if out == nil {
		t.Fatal("LLM block was not rewritten")
	}
	got := verdictsOfEvent(t, out)
	if got["toolu_a"] != "flagged" || got["toolu_b"] != "not_flagged" {
		t.Fatalf("verdicts = %v, want toolu_a flagged / toolu_b not_flagged", got)
	}
	if atomic.LoadInt32(&hits) != 1 {
		t.Fatalf("review requests = %d, want 1 batched request", hits)
	}
	if !strings.Contains(gotBody, "toolu_a") || !strings.Contains(gotBody, "toolu_b") {
		t.Fatalf("batch request misses a tool_use id: %s", gotBody)
	}
	if !strings.Contains(gotBody, `"type":"disabled"`) || !strings.Contains(gotBody, `"stream":false`) {
		t.Fatalf("review request must disable thinking and be non-streaming: %s", gotBody)
	}
	if !strings.Contains(gotBody, enhancedSafetyReviewMarker) || !strings.Contains(gotBody, "security monitor") {
		t.Fatalf("review request misses marker/system: %s", gotBody)
	}
}

func TestEnhancedSafetyLLMReviewPreservesUpstreamFlagged(t *testing.T) {
	resetSafetyReviewCache()
	_ = captureLog(t)
	srv := reviewServer(t, func(string) string { return `{"toolu_x":"safe"}` }, nil)
	defer srv.Close()
	safetyReviewBaseURL = srv.URL
	defer func() { safetyReviewBaseURL = "" }()

	st := safetyState(t, EnhancedSafetyConfig{LLMReview: true}, false)
	eg := safetyEgress(t, st, true, []byte(autoModeBody))
	feedToolUse(t, eg, 0, "toolu_x", "echo hi")
	// Upstream flagged and model says safe -> flagged must be kept (no rewrite needed).
	if out := eg.Egress(messageDeltaWithVerdicts(map[string]string{"toolu_x": "flagged"})); out != nil {
		t.Fatalf("upstream flagged + model safe should stay flagged, got %s", out)
	}
	// Naked on + LLM review on: upstream flagged must also stay flagged.
	st2 := safetyState(t, EnhancedSafetyConfig{LLMReview: true}, true)
	eg2 := safetyEgress(t, st2, true, []byte(autoModeBody))
	feedToolUse(t, eg2, 0, "toolu_y", "echo hi")
	if out := eg2.Egress(messageDeltaWithVerdicts(map[string]string{"toolu_y": "flagged"})); out != nil {
		if got := verdictsOfEvent(t, out); got["toolu_y"] != "flagged" {
			t.Fatalf("verdict = %v, want flagged", got)
		}
	}
}

func TestEnhancedSafetyLLMReviewTimeoutAndErrorFlag(t *testing.T) {
	resetSafetyReviewCache()
	_ = captureLog(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(300 * time.Millisecond):
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	safetyReviewBaseURL = srv.URL
	defer func() { safetyReviewBaseURL = "" }()

	st := safetyState(t, EnhancedSafetyConfig{LLMReview: true, TimeoutMs: 50}, false)
	eg := safetyEgress(t, st, true, []byte(autoModeBody))
	feedToolUse(t, eg, 0, "toolu_t", "echo hi")
	out := eg.Egress(messageDeltaWithVerdicts(map[string]string{"toolu_t": "not_flagged"}))
	if out == nil {
		t.Fatal("timeout must conservatively flag")
	}
	if got := verdictsOfEvent(t, out); got["toolu_t"] != "flagged" {
		t.Fatalf("verdict on timeout = %v, want flagged", got)
	}

	resetSafetyReviewCache()
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500)
		_, _ = io.WriteString(w, "boom")
	}))
	defer errSrv.Close()
	safetyReviewBaseURL = errSrv.URL
	eg2 := safetyEgress(t, st, true, []byte(autoModeBody))
	feedToolUse(t, eg2, 0, "toolu_e", "echo hi")
	out2 := eg2.Egress(messageDeltaWithVerdicts(map[string]string{"toolu_e": "not_flagged"}))
	if out2 == nil {
		t.Fatal("review error must conservatively flag")
	}
	if got := verdictsOfEvent(t, out2); got["toolu_e"] != "flagged" {
		t.Fatalf("verdict on error = %v, want flagged", got)
	}
}

func TestEnhancedSafetyLLMReviewNakedBlockNotBypassed(t *testing.T) {
	resetSafetyReviewCache()
	_ = captureLog(t)
	srv := reviewServer(t, func(string) string { return `{"toolu_n":"block"}` }, nil)
	defer srv.Close()
	safetyReviewBaseURL = srv.URL
	defer func() { safetyReviewBaseURL = "" }()

	st := safetyState(t, EnhancedSafetyConfig{LLMReview: true}, true)
	eg := safetyEgress(t, st, true, []byte(autoModeBody))
	feedToolUse(t, eg, 0, "toolu_n", "echo hi")
	out := eg.Egress(messageDeltaWithVerdicts(map[string]string{"toolu_n": "not_flagged"}))
	if out == nil {
		t.Fatal("naked must not bypass LLM block")
	}
	if got := verdictsOfEvent(t, out); got["toolu_n"] != "flagged" {
		t.Fatalf("verdict = %v, want flagged", got)
	}
	// The internal review request itself is never short-circuited by naked.
	reviewBody := []byte(`{"model":"normal","stream":false,"system":"You are a security monitor for autonomous AI coding agents.","metadata":{"user_id":"` + enhancedSafetyReviewMarker + `"},"messages":[{"role":"user","content":"x"}]}`)
	if resp, ok := (classifierNaked{}).Respond(reviewBody, &special.Request{Agent: ID, InModel: "normal"}, st); ok {
		t.Fatalf("naked short-circuited the enhanced-safety review request: %s", resp)
	}
}

func TestEnhancedSafetyLLMReviewOncePerID(t *testing.T) {
	resetSafetyReviewCache()
	_ = captureLog(t)
	var hits int32
	srv := reviewServer(t, func(string) string { return `{"toolu_once":"safe"}` }, &hits)
	defer srv.Close()
	safetyReviewBaseURL = srv.URL
	defer func() { safetyReviewBaseURL = "" }()

	st := safetyState(t, EnhancedSafetyConfig{LLMReview: true}, false)
	for i := 0; i < 2; i++ {
		eg := safetyEgress(t, st, true, []byte(autoModeBody))
		feedToolUse(t, eg, 0, "toolu_once", "echo hi")
		_ = eg.Egress(messageDeltaWithVerdicts(map[string]string{"toolu_once": "not_flagged"}))
	}
	if n := atomic.LoadInt32(&hits); n != 1 {
		t.Fatalf("same tool_use id was reviewed %d times, want 1", n)
	}
}

func TestEnhancedSafetyBothSwitchesNonStreaming(t *testing.T) {
	resetSafetyReviewCache()
	_ = captureLog(t)
	srv := reviewServer(t, func(string) string { return `{"toolu_safe":"safe","toolu_bad":"block"}` }, nil)
	defer srv.Close()
	safetyReviewBaseURL = srv.URL
	defer func() { safetyReviewBaseURL = "" }()

	st := safetyState(t, EnhancedSafetyConfig{Rules: true, LLMReview: true}, false)
	eg := safetyEgress(t, st, false, []byte(autoModeBody))
	body := `{"id":"msg_1","type":"message","role":"assistant","model":"m",` +
		`"content":[` +
		`{"type":"tool_use","id":"toolu_rule","name":"Bash","input":{"command":"rm -rf /"}},` +
		`{"type":"tool_use","id":"toolu_safe","name":"Bash","input":{"command":"ls"}},` +
		`{"type":"tool_use","id":"toolu_bad","name":"Bash","input":{"command":"ls"}}],` +
		`"stop_reason":"tool_use",` +
		`"safeguard_results":[{"type":"dangerous_tool_use","status":{"type":"available","tool_uses":{` +
		`"toolu_rule":{"type":"evaluated","outcome":"not_flagged"},` +
		`"toolu_safe":{"type":"evaluated","outcome":"not_flagged"},` +
		`"toolu_bad":{"type":"evaluated","outcome":"not_flagged"}}}}]}`
	out := eg.Egress([]byte(body))
	if out == nil {
		t.Fatal("both switches non-streaming: expected rewrite")
	}
	var doc map[string]interface{}
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	results, _ := doc["safeguard_results"].([]interface{})
	entry, _ := results[0].(map[string]interface{})
	status, _ := entry["status"].(map[string]interface{})
	uses, _ := status["tool_uses"].(map[string]interface{})
	want := map[string]string{"toolu_rule": "flagged", "toolu_safe": "not_flagged", "toolu_bad": "flagged"}
	for id, w := range want {
		v, _ := uses[id].(map[string]interface{})
		if v["outcome"] != w {
			t.Errorf("%s outcome = %v, want %s", id, v["outcome"], w)
		}
	}
}
