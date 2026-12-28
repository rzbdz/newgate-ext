package breaker

import (
	"strings"
	"testing"
	"time"

	"github.com/rzbdz/newgate-ext/modules/config/domain"
	"github.com/rzbdz/newgate-ext/modules/gateway/gatewaystate"
	gwpolicy "github.com/rzbdz/newgate-ext/modules/gateway/policy"
)

// With fallback off there is no next candidate to steer to: the breaker must count failures as
// evidence but never trip, never gate admission, and never keep an old delisting. The request
// goes straight to the upstream and the client retries its real error itself.

// fallbackOffState builds a snapshot whose gateway section has fallback explicitly off.
func fallbackOffState() *domain.State {
	return &domain.State{ModuleConfig: map[string][]byte{
		gatewaystate.Key: []byte(`{"fallback":false}`),
	}}
}

// fallbackOnState builds a snapshot with fallback explicitly on (the default, stated so the
// control case cannot silently share the off path).
func fallbackOnState() *domain.State {
	return &domain.State{ModuleConfig: map[string][]byte{
		gatewaystate.Key: []byte(`{"fallback":true}`),
	}}
}

func TestFallbackOffCountsFailuresWithoutTripping(t *testing.T) {
	table, clock := clocked()
	p := pausedPlane(table, fallbackOffState())

	// 403 (config ledger threshold 1), 500 (availability threshold 2) and connection errors:
	// none of them may open the breaker while fallback is off.
	outs := []gwpolicy.Outcome{
		{Provider: "codex-troy", Model: "gpt-6.3-astra", Kind: gwpolicy.RejectedStatus, Status: 403, IsLast: true},
		{Provider: "codex-troy", Model: "gpt-6.3-astra", Kind: gwpolicy.RejectedStatus, Status: 500, IsLast: true},
		{Provider: "codex-troy", Model: "gpt-6.3-astra", Kind: gwpolicy.RejectedStatus, Status: 500, IsLast: true},
		{Provider: "codex-troy", Model: "gpt-6.3-astra", Kind: gwpolicy.ConnectionFailed, IsLast: true},
		{Provider: "codex-troy", Model: "gpt-6.3-astra", Kind: gwpolicy.StreamCut, ResponseStarted: true, IsLast: true},
	}
	for i, out := range outs {
		v := p.Judge(out)
		if len(v.Metrics) != 0 {
			t.Errorf("outcome %d (%s %d): fallback is off, yet the verdict carries metrics %v (breaker.opened?)",
				i, out.Kind, out.Status, v.Metrics)
		}
		if !v.Attribute {
			t.Errorf("outcome %d (%s %d): fallback is off, the failure must still be counted as evidence",
				i, out.Kind, out.Status)
		}
		if !v.Stop {
			t.Errorf("outcome %d (%s %d): IsLast means the chain ends there; the verdict must stop",
				i, out.Kind, out.Status)
		}
		clock(time.Second)

		if ok, why := p.Admit("codex-troy", "gpt-6.3-astra"); !ok {
			t.Fatalf("outcome %d: fallback is off, the binding must stay admitted (got reason %q)", i, why)
		}
		row := rowOf(table, "codex-troy", "gpt-6.3-astra")
		if row.Open || row.State != "closed" {
			t.Fatalf("outcome %d: fallback is off, yet the binding was tripped: %+v", i, row)
		}
	}

	// Still evidence: the ledger shows the failures even though nothing was delisted.
	row := rowOf(table, "codex-troy", "gpt-6.3-astra")
	if row.Fails == 0 {
		t.Error("failures while fallback is off must still be recorded in the ledger (evidence, not a verdict)")
	}
	if row.Grade == ProbeUnavailable {
		t.Error("a real failure is not a probe grade; the ledger should not mark it unavailable")
	}
}

func TestFallbackOffSkipsPreTripDiagnostic(t *testing.T) {
	table, _ := clocked()
	verifyCalls := 0
	table.SetVerifier(func(string, string) bool {
		verifyCalls++
		return false
	})
	p := pausedPlane(table, fallbackOffState())

	for i := 0; i < 5; i++ {
		p.Judge(gwpolicy.Outcome{Provider: "p", Model: "m", Kind: gwpolicy.ConnectionFailed, IsLast: true})
	}
	if verifyCalls != 0 {
		t.Errorf("fallback is off: the pre-trip diagnostic ran %d times, but nothing can be delisted anyway", verifyCalls)
	}
	if ok, _ := p.Admit("p", "m"); !ok {
		t.Error("fallback is off, yet the binding is not admitted after repeated failures")
	}
}

func TestFallbackOffClearsExistingDelisting(t *testing.T) {
	table, clock := clocked()

	// Create a real delisting while fallback is still on.
	on := pausedPlane(table, fallbackOnState())
	on.Judge(gwpolicy.Outcome{Provider: "codex-troy", Model: "gpt-6.3-astra", Kind: gwpolicy.RejectedStatus, Status: 403, IsLast: true})
	if ok, _ := on.Admit("codex-troy", "gpt-6.3-astra"); ok {
		t.Fatal("setup: the config ledger should have delisted the binding while fallback is on")
	}
	clock(time.Second)

	off := pausedPlane(table, fallbackOffState())
	if ok, why := off.Admit("codex-troy", "gpt-6.3-astra"); !ok {
		t.Fatalf("fallback is off: an already-delisted binding must be admitted again (got reason %q)", why)
	}
	if row := rowOf(table, "codex-troy", "gpt-6.3-astra"); row.Open || row.State != "closed" {
		t.Errorf("fallback is off: the old delisting was not cleared from the table: %+v", row)
	}
	// Doc must never advertise a tripped binding while fallback is off.
	raw := off.Doc()["breakers"]
	if strings.Contains(string(raw), `"open":true`) {
		t.Errorf("fallback is off, yet the status document still reports a tripped binding: %s", raw)
	}
}

func TestFallbackOffHalfOpenTrialFailureDoesNotReopen(t *testing.T) {
	table, clock := clocked()
	on := pausedPlane(table, fallbackOnState())

	// Trip with the availability ledger (two consecutive connection failures).
	for i := 0; i < 2; i++ {
		on.Judge(gwpolicy.Outcome{Provider: "p", Model: "m", Kind: gwpolicy.ConnectionFailed, IsLast: true})
		clock(time.Second)
	}
	if ok, _ := on.Admit("p", "m"); ok {
		t.Fatal("setup: two failures should have tripped the availability ledger")
	}

	// Cooldown expires -> half-open. Now flip fallback off and report the trial's failure: it
	// must not reopen the breaker, and the next request must still be admitted.
	clock(61 * time.Second)
	off := pausedPlane(table, fallbackOffState())
	if ok, why := off.Admit("p", "m"); !ok {
		t.Fatalf("fallback is off: a half-open binding must be admitted (got reason %q)", why)
	}
	v := off.Judge(gwpolicy.Outcome{Provider: "p", Model: "m", Kind: gwpolicy.ConnectionFailed, IsLast: true})
	if len(v.Metrics) != 0 {
		t.Errorf("half-open trial failed while fallback is off, yet metrics=%v", v.Metrics)
	}
	if ok, why := off.Admit("p", "m"); !ok {
		t.Fatalf("fallback is off: the failed trial reopened the breaker (got reason %q)", why)
	}
	if row := rowOf(table, "p", "m"); row.Open || row.State != "closed" {
		t.Errorf("fallback is off: the failed trial left the binding delisted: %+v", row)
	}
}

func TestFallbackOffObserveProbesDoesNotGate(t *testing.T) {
	table, clock := clocked()

	// First trip the binding while fallback is on, so ObserveProbes sees a pre-existing open row.
	on := pausedPlane(table, fallbackOnState())
	on.Judge(gwpolicy.Outcome{Provider: "p", Model: "m", Kind: gwpolicy.RejectedStatus, Status: 403, IsLast: true})
	if ok, _ := on.Admit("p", "m"); ok {
		t.Fatal("setup: a 403 should have tripped the config ledger")
	}
	clock(time.Second)

	off := pausedPlane(table, fallbackOffState())
	acks := off.ObserveProbes([]gwpolicy.ProbeObservation{{
		Provider: "p", Model: "m", Status: 500, Error: "connect refused", SlowAfter: time.Second,
	}})
	if len(acks) != 1 || acks[0].Opened {
		t.Fatalf("fallback is off: a failed probe must not report opened: %+v", acks)
	}
	if ok, why := off.Admit("p", "m"); !ok {
		t.Fatalf("fallback is off: a failed probe gated the binding (got reason %q)", why)
	}
	if row := rowOf(table, "p", "m"); row.Open {
		t.Errorf("fallback is off: a failed probe left a delisting in place: %+v", row)
	}
	// The grade is still recorded as evidence (never silent).
	if got := rowOf(table, "p", "m").Grade; got != ProbeUnavailable {
		t.Errorf("probe grade = %q, want %q (evidence is still recorded)", got, ProbeUnavailable)
	}
}

func TestFallbackOffAtBindClearsLoadedDelistings(t *testing.T) {
	table, _ := clocked()
	table.records[bindingKey("p", "m")] = &record{
		fails: 1, bucket: BucketConfig,
		openedAt:  time.Date(2026, 9, 17, 11, 0, 0, 0, time.UTC),
		openUntil: time.Date(2026, 9, 17, 12, 30, 0, 0, time.UTC),
		reason:    "consecutive real-traffic failures (Config)",
	}

	logged := 0
	p := &plane{t: table}
	p.BindEnv(envStub{
		logf:  func(string, ...any) { logged++ },
		probe: func(string, string) bool { return false },
		state: fallbackOffState(),
	})

	if row := rowOf(table, "p", "m"); row.Open || row.State != "closed" {
		t.Errorf("fallback is off at BindEnv: a loaded delisting must be cleared: %+v", row)
	}
	if !p.bypassed.Load() {
		t.Error("fallback is off at BindEnv: Admit's transition flag should already be set (avoid a second clear/log)")
	}

	// And a plain fallback-on snapshot does not touch the state machine.
	table2, _ := clocked()
	table2.records[bindingKey("p", "m")] = &record{fails: 1, bucket: BucketConfig,
		openedAt:  time.Date(2026, 9, 17, 11, 0, 0, 0, time.UTC),
		openUntil: time.Date(2026, 9, 17, 12, 30, 0, 0, time.UTC)}
	(&plane{t: table2}).BindEnv(envStub{
		logf:  func(string, ...any) { logged++ },
		probe: func(string, string) bool { return false },
		state: fallbackOnState(),
	})
	if row := rowOf(table2, "p", "m"); !row.Open {
		t.Error("fallback on: BindEnv must leave existing delistings untouched")
	}
}

// TestFallbackOnKeepsTripping is the control: with fallback on (the factory default) the
// breaker behaves exactly as before, including the half-open backoff.
func TestFallbackOnKeepsTripping(t *testing.T) {
	table, clock := clocked()
	p := pausedPlane(table, fallbackOnState())

	first := p.Judge(gwpolicy.Outcome{Provider: "p", Model: "m", Kind: gwpolicy.ConnectionFailed, IsLast: true})
	if len(first.Metrics) != 0 {
		t.Fatalf("first failure: threshold is 2, got metrics %v", first.Metrics)
	}
	if ok, _ := p.Admit("p", "m"); !ok {
		t.Fatal("first failure must not delist")
	}
	second := p.Judge(gwpolicy.Outcome{Provider: "p", Model: "m", Kind: gwpolicy.ConnectionFailed, IsLast: true})
	if len(second.Metrics) != 1 || second.Metrics[0] != "breaker.opened" {
		t.Fatalf("second consecutive failure should report breaker.opened, got %v", second.Metrics)
	}
	if ok, why := p.Admit("p", "m"); ok || why != "circuit open" {
		t.Fatalf("fallback on: the binding must be delisted after the threshold, got (%v, %q)", ok, why)
	}

	// Half-open trial failure reopens with backoff, unchanged.
	clock(61 * time.Second)
	if ok, _ := p.Admit("p", "m"); !ok {
		t.Fatal("after the cooldown one half-open trial should be admitted")
	}
	v := p.Judge(gwpolicy.Outcome{Provider: "p", Model: "m", Kind: gwpolicy.ConnectionFailed, IsLast: true})
	if len(v.Metrics) != 1 || v.Metrics[0] != "breaker.opened" {
		t.Fatalf("fallback on: a failed half-open trial should reopen, got metrics %v", v.Metrics)
	}
	clock(61 * time.Second)
	if ok, _ := p.Admit("p", "m"); ok {
		t.Error("fallback on: the doubled cooldown should still hold the binding back")
	}
}
