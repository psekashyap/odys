package remediation

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

type srcFunc func() ([]HandoffRequest, error)

func (f srcFunc) Requests(context.Context) ([]HandoffRequest, error) { return f() }

var hoNow = time.Date(2026, 11, 24, 12, 10, 0, 0, time.UTC)

func hoReq() HandoffRequest {
	return HandoffRequest{Schema: HandoffSchema, EpisodeID: "ep-1", DecisionID: "d-1", VerdictSHA256: strings.Repeat("a", 64),
		GrantSHA256: strings.Repeat("b", 64), Action: ActionRestartWorkload, Target: "svc-a",
		IssuedAt: hoNow.Add(-time.Minute), ExpiresAt: hoNow.Add(4 * time.Minute)}
}

func hoDecision() Decision {
	return Decision{ActuatorID: "F-ERROR-RATE", Target: "svc-a", Action: ActionRestartWorkload, Execute: true, Reason: ReasonSelected}
}

func gate(t *testing.T, reqs []HandoffRequest, stopped bool) (Decision, *HandoffRecord, *Handoff) {
	t.Helper()
	h, err := NewHandoff(srcFunc(func() ([]HandoffRequest, error) { return reqs, nil }), "ep-1", func() bool { return stopped })
	if err != nil {
		t.Fatal(err)
	}
	d, rec := h.Gate(context.Background(), hoDecision(), hoNow.Add(-2*time.Minute), func() time.Time { return hoNow })

	return d, rec, h
}

func TestHandoffGateApprovesOnlyAnExactLiveRequestOnce(t *testing.T) {
	d, rec, h := gate(t, []HandoffRequest{hoReq()}, false)
	if !d.Execute || d.Reason != ReasonHandoffApproved || rec.DecisionID != "d-1" || rec.IssuedAt == nil {
		t.Fatalf("%+v %+v", d, rec)
	}
	// the per-episode blast-radius budget: a second fault gets nothing
	if d2, _ := h.Gate(context.Background(), hoDecision(), hoNow.Add(-2*time.Minute), func() time.Time { return hoNow }); d2.Execute || d2.Reason != ReasonHandoffBudget {
		t.Fatalf("second action %+v", d2)
	}
}

func TestHandoffGateRefusesEveryMismatch(t *testing.T) {
	for why, mut := range map[string]func(*HandoffRequest){
		"schema":                  func(r *HandoffRequest) { r.Schema = "odys.recovery-request.v0" },
		"another episode":         func(r *HandoffRequest) { r.EpisodeID = "ep-2" },
		"identity":                func(r *HandoffRequest) { r.VerdictSHA256 = "x" },
		"action differs":          func(r *HandoffRequest) { r.Action = ActionRolloutUndo },
		"target differs":          func(r *HandoffRequest) { r.Target = "svc-b" },
		"lifetime":                func(r *HandoffRequest) { r.ExpiresAt = r.IssuedAt.Add(MaxHandoffTTL + time.Second) },
		"issued before the fault": func(r *HandoffRequest) { r.IssuedAt = hoNow.Add(-3 * time.Minute) },
		"issued in the future":    func(r *HandoffRequest) { r.IssuedAt = hoNow.Add(time.Second) },
		"expired":                 func(r *HandoffRequest) { r.IssuedAt, r.ExpiresAt = hoNow.Add(-90*time.Second), hoNow },
	} {
		r := hoReq()
		mut(&r)
		d, rec, _ := gate(t, []HandoffRequest{r}, false)
		if d.Execute || d.Reason != ReasonHandoffNoRequest || len(rec.Refusals) != 1 || !strings.Contains(rec.Refusals[0], why) {
			t.Fatalf("%s: %+v %+v", why, d, rec)
		}
	}
	// a duplicate decision id is used once
	d, rec, _ := gate(t, []HandoffRequest{hoReq(), hoReq()}, false)
	if !d.Execute || rec.Considered != 2 {
		t.Fatalf("%+v %+v", d, rec)
	}
}

func TestHandoffGateFailsClosed(t *testing.T) {
	if d, _, _ := gate(t, []HandoffRequest{hoReq()}, true); d.Execute || d.Reason != ReasonHandoffStop {
		t.Fatalf("STOP: %+v", d)
	}
	h, _ := NewHandoff(srcFunc(func() ([]HandoffRequest, error) { return nil, errors.New("unreadable") }), "ep-1", func() bool { return false })
	if d, rec := h.Gate(context.Background(), hoDecision(), hoNow, func() time.Time { return hoNow }); d.Execute || d.Reason != ReasonHandoffUnreadable || rec.Error == "" {
		t.Fatalf("unreadable: %+v", d)
	}
	pd := hoDecision()
	pd.Action, pd.ActuatorID = ActionRolloutUndo, "F-BAD-DEPLOY"
	r := hoReq()
	r.Action = ActionRolloutUndo
	h, _ = NewHandoff(srcFunc(func() ([]HandoffRequest, error) { return []HandoffRequest{r}, nil }), "ep-1", func() bool { return false })
	if d, _ := h.Gate(context.Background(), pd, hoNow.Add(-2*time.Minute), func() time.Time { return hoNow }); d.Execute || d.Reason != ReasonHandoffProtected {
		t.Fatalf("protected rollback: %+v", d)
	}
	// a decision the catalogue did not select is passed through, nothing read
	nd := hoDecision()
	nd.Execute, nd.Reason = false, ReasonObserveOnly
	if d, rec := h.Gate(context.Background(), nd, hoNow, func() time.Time { return hoNow }); d != nd || rec != nil {
		t.Fatalf("pass-through: %+v %+v", d, rec)
	}
	if _, err := NewHandoff(nil, "ep-1", func() bool { return false }); err == nil {
		t.Fatal("a handoff without a source")
	}
}

// Compound episodes gate from concurrent fault drivers: still one action.
func TestHandoffGateIsOneActionUnderConcurrency(t *testing.T) {
	a, b := hoReq(), hoReq()
	b.DecisionID, b.Target = "d-2", "svc-b"
	h, _ := NewHandoff(srcFunc(func() ([]HandoffRequest, error) { return []HandoffRequest{a, b}, nil }), "ep-1", func() bool { return false })
	var wg sync.WaitGroup
	got := make(chan bool, 2)
	for _, target := range []string{"svc-a", "svc-b"} {
		wg.Add(1)
		go func(target string) {
			defer wg.Done()
			d := hoDecision()
			d.Target = target
			d, _ = h.Gate(context.Background(), d, hoNow.Add(-2*time.Minute), func() time.Time { return hoNow })
			got <- d.Execute
		}(target)
	}
	wg.Wait()
	close(got)
	n := 0
	for x := range got {
		if x {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d actions approved", n)
	}
	// a zero application instant (never APPLIED) refuses
	h2, _ := NewHandoff(srcFunc(func() ([]HandoffRequest, error) { return []HandoffRequest{hoReq()}, nil }), "ep-1", func() bool { return false })
	if d, _ := h2.Gate(context.Background(), hoDecision(), time.Time{}, func() time.Time { return hoNow }); d.Execute {
		t.Fatal("approved without an application instant")
	}
}

// The lock serializes only the in-memory arbitration: one driver's read that
// stalls never holds up another driver's gate, and a read that stalls past
// the read budget refuses (UNREADABLE) instead of holding its own driver.
func TestHandoffGateHoldsNoLockDuringTheRead(t *testing.T) {
	a, b := hoReq(), hoReq()
	b.DecisionID, b.Target = "d-2", "svc-b"
	release := make(chan struct{})
	entered := make(chan struct{})
	var calls sync.Mutex
	n := 0
	h, _ := NewHandoff(srcFunc(func() ([]HandoffRequest, error) {
		calls.Lock()
		n++
		first := n == 1
		calls.Unlock()
		if first { // driver A's read stalls until released
			close(entered)
			<-release
		}

		return []HandoffRequest{a, b}, nil
	}), "ep-1", func() bool { return false })
	h.readBudget = time.Minute
	gateFor := func(target string) Decision {
		d := hoDecision()
		d.Target = target
		d, _ = h.Gate(context.Background(), d, hoNow.Add(-2*time.Minute), func() time.Time { return hoNow })

		return d
	}
	aDone := make(chan Decision, 1)
	go func() { aDone <- gateFor("svc-a") }()
	<-entered
	bDone := make(chan Decision, 1)
	go func() { bDone <- gateFor("svc-b") }()
	select {
	case d := <-bDone:
		if !d.Execute || d.Reason != ReasonHandoffApproved {
			t.Fatalf("B %+v", d)
		}
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("driver B's gate waited on driver A's stalled read")
	}
	close(release)
	if d := <-aDone; d.Execute || d.Reason != ReasonHandoffBudget {
		t.Fatalf("A after B took the one action: %+v", d)
	}

	stall := make(chan struct{})
	defer close(stall)
	h2, _ := NewHandoff(srcFunc(func() ([]HandoffRequest, error) { <-stall; return []HandoffRequest{hoReq()}, nil }), "ep-1", func() bool { return false })
	h2.readBudget = 50 * time.Millisecond
	t0 := time.Now()
	d, rec := h2.Gate(context.Background(), hoDecision(), hoNow.Add(-2*time.Minute), func() time.Time { return hoNow })
	if d.Execute || d.Reason != ReasonHandoffUnreadable || !strings.Contains(rec.Error, "deadline") || time.Since(t0) > 2*time.Second {
		t.Fatalf("stalled read: %+v %+v after %s", d, rec, time.Since(t0))
	}
}
