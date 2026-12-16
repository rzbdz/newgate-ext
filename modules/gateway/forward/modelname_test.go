package forward

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/rzbdz/newgate-ext/modules/gateway/thinkcache"
)

// modelNameRig runs the real data plane against a real on-disk config and a fake upstream
// that records the model string it receives. It exists to prove model-name resolution BY
// NAME through the same path a client uses, not only as a pure function.
type modelNameRig struct {
	srv   *Server
	logs  *syncBuffer
	front *httptest.Server
	got   chan string
	hits  int64
}

func newModelNameRig(t *testing.T) *modelNameRig {
	t.Helper()
	isolate(t)
	dir := os.Getenv("NEWGATE_HOME")
	write := func(rel, body string) {
		t.Helper()
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got := make(chan string, 32)
	var hits int64
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(&hits, 1)
		var body struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		select {
		case got <- body.Model:
		default:
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	t.Cleanup(up.Close)

	raw, _ := json.Marshal(map[string]interface{}{
		"providers": map[string]interface{}{
			"ds":  map[string]interface{}{"base_url": up.URL, "api_key": "sk-ds"},
			"glm": map[string]interface{}{"base_url": up.URL, "api_key": "sk-glm", "models": []string{"glm-5.3", "glm-4.6"}},
		},
	})
	write("providers.json", string(raw))
	write("state.json", `{"default_profile":"ds","chain":{"max_attempts":5}}`)
	write("mappings/ds.kv", "heavy=ds/pro-model\nnormal=ds/deepseek-flash\nmid=ds/mini-model\n")
	write("mappings/glm.kv", "prio=20\nmid=glm/glm-5.3\nlight=glm/glm-4.5-air\n")

	thinkcache.Default = thinkcache.New(32<<20, 0)
	srv, logs := newLoggingTestServer()
	front := httptest.NewServer(http.HandlerFunc(srv.handleProxy))
	t.Cleanup(front.Close)
	return &modelNameRig{srv: srv, logs: logs, front: front, got: got, hits: hits}
}

func (r *modelNameRig) postModel(t *testing.T, path, model string) (int, string) {
	t.Helper()
	resp, err := http.Post(r.front.URL+path, "application/json",
		strings.NewReader(`{"model":`+mustJSONString(model)+`,"messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp.StatusCode, string(body)
}

func mustJSONString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestModelNameResolutionExactFuzzyAndPrefixed(t *testing.T) {
	r := newModelNameRig(t)
	cases := []struct {
		in, want string
	}{
		{"deepseek-flash", "deepseek-flash"}, // exact
		{"DeepSeek-Flash", "deepseek-flash"}, // case-insensitive
		{"deepseek", "deepseek-flash"},       // prefix -> normal (active profile first)
		{"dsf", "deepseek-flash"},            // fuzzy subsequence
		{"gpt", ""},                          // no such model here
		{"glm", "glm-5.3"},                   // provider alias -> mid's model
		{"sol", ""},                          // absent
		{"glm-4.6", "glm-4.6"},               // provider-declared, not bound: direct route
		{"glm/glm-4.6", "glm-4.6"},           // provider prefix
	}
	for _, tc := range cases {
		code, body := r.postModel(t, "/a/claude/v1/messages", tc.in)
		if tc.want == "" {
			if code != 404 {
				t.Errorf("%q: should 404, got %d %q", tc.in, code, body)
			}
			continue
		}
		if code != 200 {
			t.Errorf("%q: status %d %q", tc.in, code, body)
			continue
		}
		select {
		case got := <-r.got:
			if got != tc.want {
				t.Errorf("%q routed to %q, want %q", tc.in, got, tc.want)
			}
		default:
			t.Errorf("%q: upstream was not hit", tc.in)
		}
	}
}

func TestModelNameAmbiguousIs404WithCandidates(t *testing.T) {
	r := newModelNameRig(t)
	// Add two models sharing the "glm" token; the request "glm-4" names neither exactly.
	dir := os.Getenv("NEWGATE_HOME")
	if err := os.WriteFile(filepath.Join(dir, "mappings", "glm.kv"),
		[]byte("prio=20\nmid=glm/glm-5.3\nlight=glm/glm-4.5-air, glm/glm-4.6\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, body := r.postModel(t, "/a/claude/v1/messages", "glm-4")
	if code != 404 {
		t.Fatalf("ambiguous request should 404, got %d %q", code, body)
	}
	if !strings.Contains(body, "ambiguous") || !strings.Contains(body, "glm-4.5-air") {
		t.Errorf("404 should name the ambiguity and candidates: %q", body)
	}
	if atomic.LoadInt64(&r.hits) != 0 {
		t.Error("an ambiguous match must not hit any upstream")
	}
}

func TestModelNameFuzzyResolutionIsLogged(t *testing.T) {
	r := newModelNameRig(t)
	if code, body := r.postModel(t, "/a/claude/v1/messages", "dsf"); code != 200 {
		t.Fatalf("status %d %q", code, body)
	}
	log := r.logs.String()
	if !strings.Contains(log, "matched") || !strings.Contains(log, "deepseek-flash") {
		t.Errorf("a fuzzy match must leave a trace in the log (not silent):\n%s", log)
	}
}
