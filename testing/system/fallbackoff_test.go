package system_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/rzbdz/newgate-ext/modules/config/store"
	"github.com/rzbdz/newgate-ext/modules/gateway/gatewaystate"
	"github.com/rzbdz/newgate-ext/testing/system"
)

// setFallback writes the gateway.fallback switch into the sandbox state and waits for the
// watcher to swap the snapshot (1s poll, see harness StartWith).
func setFallback(t *testing.T, on bool) {
	t.Helper()
	st := store.LoadState()
	if st.ModuleConfig == nil {
		st.ModuleConfig = map[string][]byte{}
	}
	raw := `{"fallback":true}`
	if !on {
		raw = `{"fallback":false}`
	}
	st.ModuleConfig[gatewaystate.Key] = []byte(raw)
	if err := store.SaveState(st); err != nil {
		t.Fatalf("writing the fallback switch: %v", err)
	}
	time.Sleep(1500 * time.Millisecond)
}

// TestFallbackOffNeverTripsTheBreaker: with fallback off the request goes straight to the
// chain head; upstream 403s/5xx are returned as-is and the breaker must never gate the next
// retry (the owner's requirement: "fallback off 了就不要熔断，让工具自己 retry").
func TestFallbackOffNeverTripsTheBreaker(t *testing.T) {
	h := system.Start(t)
	setFallback(t, false)

	const path = "/a/claude/v1/messages"
	for _, code := range []int{http.StatusForbidden, http.StatusForbidden, http.StatusInternalServerError, http.StatusInternalServerError, http.StatusInternalServerError} {
		h.Upstream.Reset()
		h.Upstream.FailNext(code)
		resp := h.Post(path, anthropicBody("normal"))
		body := system.ReadBody(t, resp)
		if resp.StatusCode != code {
			t.Fatalf("upstream returned %d with fallback off, want it passed through verbatim; got %d %q\n%s",
				code, resp.StatusCode, body, h.Logs())
		}
		if got := h.Upstream.Count(); got != 1 {
			t.Fatalf("fallback is off: the request should hit the chain head exactly once, hit %d times (code %d);\n%s",
				got, code, h.Logs())
		}
	}

	// The failures are still evidence in the ledger, but nothing is delisted.
	sawFailure := false
	for _, b := range h.Breaker().Snapshot() {
		if b.Fails > 0 {
			sawFailure = true
		}
		if b.Open || b.State == "open" || b.State == "half-open" {
			t.Errorf("fallback is off, yet %s/%s was tripped: %+v", b.Provider, b.Model, b)
		}
	}
	if !sawFailure {
		t.Error("failures while fallback is off disappeared from the ledger - evidence must still be recorded")
	}
}

// TestFallbackOnStillTripsTheBreaker is the control: with fallback on (default), repeated
// failures on the chain head still delist it (and the pre-trip diagnostic runs, see the log).
func TestFallbackOnStillTripsTheBreaker(t *testing.T) {
	h := system.Start(t) // fallback defaults to on

	// Take the upstream down for real: connection refused fails both the real request and
	// the pre-trip diagnostic, so the availability ledger opens after its threshold (2).
	h.Upstream.Close()
	for i := 0; i < 2; i++ {
		resp := h.Post("/a/claude/v1/messages", anthropicBody("normal"))
		system.ReadBody(t, resp)
	}

	tripped := false
	for _, b := range h.Breaker().Snapshot() {
		if b.Provider == "upstream-a" && b.Model == "model-medium" && b.Open {
			tripped = true
		}
	}
	if !tripped {
		t.Errorf("with fallback on, repeated failures on upstream-a/model-medium should have tripped it; snapshot=%+v",
			h.Breaker().Snapshot())
	}
}

// TestFallbackOffConcreteModelRoutesToTheModelThatWasPicked: the 2026-12-29 incident at the
// system layer. A session's active profile is cheap and fallback is off; the client sends a
// concrete model name that is bound in another profile (expensive.mid = model-large). The
// request must reach model-large -- before the fix fallback-off pinned the resolver to cheap
// and answered with cheap's mid model (model-medium) instead.
func TestFallbackOffConcreteModelRoutesToTheModelThatWasPicked(t *testing.T) {
	h := system.Start(t)
	setFallback(t, false)

	h.Upstream.Reset()
	resp := h.Post("/a/claude/v1/messages", anthropicBody("model-large"))
	body := system.ReadBody(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s\n%s", resp.StatusCode, body, h.Logs())
	}
	if got := lastUpstreamModel(t, h); got != "model-large" {
		t.Errorf("the picked model was not routed: upstream received %q, want model-large (the name the client sent)\n%s",
			got, h.Logs())
	}
	if got := resp.Header.Get("X-Newgate-Route"); !strings.Contains(got, "model-large") {
		t.Errorf("X-Newgate-Route = %q, want it to name model-large", got)
	}
}
