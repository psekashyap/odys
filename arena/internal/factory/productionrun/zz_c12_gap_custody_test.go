package productionrun

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/q01"
	"github.com/psekashyap/odys/arena/internal/factory/slotgatea"
)

// C12 at the controller: a gated episode never starts inside the
// pre-registered Q01 Gate-A gap; the gap evidence is in START; custody keys
// carry the campaign, case, slot and episode identities.

func startOf(t *testing.T, d *d9Harness, seq int64) (Entry, StartRecord) {
	t.Helper()
	for _, e := range d.entries(KindStart) {
		if e.Sequence == seq {
			var r StartRecord
			if err := json.Unmarshal(e.Record, &r); err != nil {
				t.Fatal(err)
			}
			return e, r
		}
	}
	t.Fatalf("no START for P%06d", seq)

	return Entry{}, StartRecord{}
}

func entryAt(t *testing.T, d *d9Harness, kind string, seq int64) time.Time {
	t.Helper()
	for _, e := range d.entries(kind) {
		if e.Sequence == seq {
			return e.At
		}
	}
	t.Fatalf("no %s for P%06d", kind, seq)

	return time.Time{}
}

// The episode starts only after the pre-registered gap plus the margin,
// measured from the ledgered Gate-A verdict that Q01 itself reads; the
// preflight before START is fresh (after the wait). Q01 still receives the
// same Gate-A end, so the gap is never redefined.
func TestC12GatedEpisodeWaitsTheGateAGap(t *testing.T) {
	d := newD9Harness(t, []string{famLatency})
	d.d9.GateA = &stageQualifier{clock: d.sim.Clock}
	d.d9.QuiescenceTolerances = q01Record(d)
	d.d9.q01Queues = func(production.Slot) (bool, error) { return false, nil }
	var seen []q01.Input
	d.d9.q01Evaluate = fixedQ01(q01.OutcomePass, &seen)
	if _, err := d.runD9(0, nil); err != nil && strings.Contains(err.Error(), "Q01") {
		t.Fatalf("stopped: %v", err)
	}
	verdict := entryAt(t, d, KindGateAVerdict, 2)
	e, start := startOf(t, d, 2)
	need := 120*time.Second + GateAGapMargin
	if e.At.Sub(verdict) < need || start.GateAGap == nil || start.GateAGap.RequiredSeconds != 120 || start.GateAGap.MarginSeconds != GateAGapMargin.Seconds() ||
		start.GateAGap.ElapsedSeconds < need.Seconds() || !start.GateAGap.GateAVerdictAt.Equal(verdict) {
		t.Fatalf("START %s after the Gate-A verdict %s (need %s): %+v", e.At, verdict, need, start.GateAGap)
	}
	if pre := entryAt(t, d, KindPreflightOK, 2); pre.Sub(verdict) < need {
		t.Fatalf("the preflight %s ran inside the gap (verdict %s)", pre, verdict)
	}
	if len(seen) != 1 || !seen[0].GateAEnd.Equal(verdict) {
		t.Fatalf("Q01 Gate-A end %v, ledgered verdict %v", seen, verdict)
	}
	// The healthy slot never waits and carries no gap evidence.
	if _, h := startOf(t, d, d.slotSeq("HEALTHY", "")); h.GateAGap != nil {
		t.Fatalf("healthy START carries a Gate-A gap %+v", h.GateAGap)
	}
}

// The wait reads the pinned record's own minimum (never a separate knob).
func TestC12GapWaitFollowsThePinnedRecord(t *testing.T) {
	d := newD9Harness(t, []string{famLatency})
	d.d9.GateA = &stageQualifier{clock: d.sim.Clock}
	rec := q01Record(d)
	rec.Record.Timing.MinGateAGapSeconds = 300
	d.d9.QuiescenceTolerances = rec
	d.d9.q01Queues = func(production.Slot) (bool, error) { return false, nil }
	var seen []q01.Input
	d.d9.q01Evaluate = fixedQ01(q01.OutcomePass, &seen)
	_, _ = d.runD9(0, nil)
	e, start := startOf(t, d, 2)
	if got := e.At.Sub(entryAt(t, d, KindGateAVerdict, 2)); got < 305*time.Second || start.GateAGap.RequiredSeconds != 300 {
		t.Fatalf("START %s after the verdict, record %+v", got, start.GateAGap)
	}
}

// Without a pinned Q01 record (C9 behaviour: every gated episode REVIEW)
// there is nothing to wait for and START carries no gap evidence.
func TestC12NoRecordNoWait(t *testing.T) {
	d := newD9Harness(t, []string{famLatency})
	d.d9.GateA = &stageQualifier{clock: d.sim.Clock}
	_, _ = d.runD9(0, nil)
	if _, start := startOf(t, d, 2); start.GateAGap != nil {
		t.Fatalf("gap evidence without a record: %+v", start.GateAGap)
	}
}

// gateDone wraps the qualifier so a test knows the Gate-A world is gone.
type gateDone struct {
	*stageQualifier
	done bool
}

func (g *gateDone) Qualify(ctx context.Context, req slotgatea.Request) error {
	err := g.stageQualifier.Qualify(ctx, req)
	g.done = true
	return err
}

// A human STOP that arrives during the wait is honoured: the slot closes
// consumed (S01), no episode starts and Q01 is never evaluated.
func TestC12StopRequestDuringTheGapWait(t *testing.T) {
	d := newD9Harness(t, []string{famLatency})
	q := &gateDone{stageQualifier: &stageQualifier{clock: d.sim.Clock}}
	d.d9.GateA = q
	d.d9.QuiescenceTolerances = q01Record(d)
	d.d9.q01Queues = func(production.Slot) (bool, error) { return false, nil }
	var seen []q01.Input
	d.d9.q01Evaluate = fixedQ01(q01.OutcomePass, &seen)
	written := false
	_, err := d.runD9(0, func(c *Config) {
		inner := c.After
		c.After = func(dd time.Duration) <-chan time.Time {
			if q.done && !written {
				written = true
				d.writeStopRequest(ReasonHumanStop)
			}
			if inner == nil {
				return d.sim.Clock.After(dd)
			}
			return inner(dd)
		}
	})
	s := d.assertStop(err, "S01", 2)
	if !written || len(seen) != 0 {
		t.Fatalf("stop %+v written %t Q01 calls %d", s, written, len(seen))
	}
	for _, e := range d.entries(KindStart) {
		if e.Sequence == 2 {
			t.Fatal("an episode started after a STOP during the gap wait")
		}
	}
	if c := d.closing(2); c == nil || c.Outcome != OutcomeStopped {
		t.Fatalf("closing %+v", c)
	}
}

// Custody keys: campaign / case / slot / episode, every segment a plain
// identity. Two cases whose slots share a sequence number (every case's
// slots are P000001, P000002) never share a key; the C11 layout did.
func TestC12CustodyKeysAreCaseAndEpisodeScoped(t *testing.T) {
	a, err := CustodyKeyBase("day9-private/lr/evaluator", "D9_MULTISEED_PILOT_V1", "lr-case-p24", 1, "ep-5e00019c5e5e5e5e5e5e")
	if err != nil || a != "day9-private/lr/evaluator/D9_MULTISEED_PILOT_V1/lr-case-p24/P000001/ep-5e00019c5e5e5e5e5e5e" {
		t.Fatalf("%q %v", a, err)
	}
	b, _ := CustodyKeyBase("day9-private/lr/evaluator", "D9_MULTISEED_PILOT_V1", "lr-case-p25", 1, "ep-0000000000aaaaaaaaaa")
	same, _ := CustodyKeyBase("day9-private/lr/evaluator", "D9_MULTISEED_PILOT_V1", "lr-case-p25", 1, "ep-5e00019c5e5e5e5e5e5e")
	if a == b || a == same || strings.HasPrefix(b, a) || strings.HasPrefix(a, b) {
		t.Fatalf("two cases' P000001 share a key: %q %q %q", a, b, same)
	}
	if n, _ := CustodyKeyBase("p", "camp", "", 2, "ep-1"); n != "p/camp/P000002/ep-1" {
		t.Fatalf("no case partition: %q", n)
	}
	for _, bad := range [][2]string{{"../x", "ep-1"}, {"a/b", "ep-1"}, {"case", ""}, {"case", ".."}, {"case", "ep/1"}, {"case", "a..b"}, {" case", "ep-1"}} {
		if k, err := CustodyKeyBase("p", "camp", bad[0], 1, bad[1]); err == nil {
			t.Fatalf("segments %q accepted: %q", bad, k)
		}
	}
	if _, err := CustodyKeyBase("p", "", "c", 1, "ep-1"); err == nil {
		t.Fatal("empty campaign accepted")
	}
}

// End to end: a production uploads under the case-and-episode-scoped key,
// and a second production of the same identity into the same store is a
// deliberate key collision: refused at the boundary (C02), the first
// production's objects byte-identical afterwards.
func TestC12CustodyCollisionIsRefusedNeverOverwritten(t *testing.T) {
	d := newD9Harness(t, nil)
	if _, err := d.runD9(0, nil); err != nil && !strings.Contains(err.Error(), "stopped") {
		t.Logf("first run: %v", err)
	}
	first := map[string]string{}
	for k, v := range d.store.objects {
		first[k] = string(v)
		if !regexp.MustCompile(`/D9_MULTISEED_PILOT_V1/P[0-9]{6}/ep-[0-9a-f]{20}/(episode|private)/`).MatchString(k) {
			t.Fatalf("object %s is not under a slot/episode-scoped key", k)
		}
	}
	if len(first) == 0 {
		t.Fatal("nothing uploaded")
	}
	e := newD9Harness(t, nil)
	e.store = d.store
	e.d9.Uploader, e.d9.Reader = memWriter{d.store}, memReader{d.store}
	_, err := e.runD9(0, nil)
	if err == nil || !strings.Contains(err.Error(), "C02") {
		t.Fatalf("a colliding upload was not refused: %v", err)
	}
	for k, v := range first {
		if string(d.store.objects[k]) != v {
			t.Fatalf("object %s changed by the colliding production", k)
		}
	}
}
