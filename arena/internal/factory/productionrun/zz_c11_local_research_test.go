package productionrun

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/q01"
)

// C11 LOCAL-RESEARCH-1: local-research mode records no canonical INCLUDE;
// a slot every canonical gate passed closes REVIEW_CONTINUE with the
// withheld reason; a gated slot without an established Q01 is the ordinary
// Q01 REVIEW (never withheld); the mode needs its exact identity and the
// local principals, and a canonical run may not use them.

type localWriter struct{ memWriter }
type localReader struct{ memReader }

func (localWriter) Principal() string { return LocalUploaderPrincipal }
func (localReader) Principal() string { return LocalReaderPrincipal }
func (w localWriter) Put(ctx context.Context, key, p string, n int64, sha string) error {
	return w.memWriter.Put(ctx, key, p, n, sha)
}
func (r localReader) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	return r.memReader.Open(ctx, key)
}

func localHarness(t *testing.T) *d9Harness {
	d := newD9Harness(t, []string{famLatency})
	d.d9.Uploader, d.d9.Reader = localWriter{memWriter{d.store}}, localReader{memReader{d.store}}
	d.d9.LocalResearch = &LocalResearch{Schema: LocalResearchSchemaV1, Notice: LocalResearchNotice}
	d.d9.GateA = &stageQualifier{clock: d.sim.Clock}

	return d
}

func noCanonicalInclude(t *testing.T, d *d9Harness) {
	t.Helper()
	for _, e := range d.entries(KindClosed) {
		var r ClosedRecord
		if err := e.Decode(&r); err != nil {
			t.Fatal(err)
		}
		if r.OutcomeClass == ClassInclude {
			t.Fatalf("local-research mode recorded a canonical INCLUDE: %+v", r)
		}
	}
}

func TestC11LocalResearchWithholdsEveryCanonicalInclude(t *testing.T) {
	d := localHarness(t)
	d.d9.QuiescenceTolerances = q01Record(d)
	d.d9.q01Queues = func(production.Slot) (bool, error) { return false, nil }
	var seen []q01.Input
	d.d9.q01Evaluate = fixedQ01(q01.OutcomePass, &seen)
	if _, err := d.runD9(0, nil); err != nil && strings.Contains(err.Error(), "Q01") {
		t.Fatalf("a Q01 PASS stopped the local run: %v", err)
	}
	noCanonicalInclude(t, d)
	for _, seq := range []int64{d.slotSeq(factory.EpisodeModeHealthy, ""), 2} {
		c := d.closing(seq)
		if c == nil || c.Outcome != OutcomeAccepted || c.OutcomeClass != ClassReviewContinue || !hasLocalWithheld(c.Reasons) {
			t.Fatalf("slot %d closing %+v", seq, c)
		}
	}
	if q := d.state().Gen(2).Quiescence; q == nil || !q.Established {
		t.Fatalf("Q01 record %+v", q)
	}
	// Local custody received both trees of the closed slots.
	if len(d.entries(KindUploadVerified)) == 0 {
		t.Fatal("no local custody upload was verified")
	}
}

func TestC11LocalResearchQ01NotEstablishedIsReviewNotWithheld(t *testing.T) {
	d := localHarness(t)
	_, err := d.runD9(0, nil)
	d.assertStop(err, "Q01", 2)
	c := d.closing(2)
	if c.OutcomeClass != ClassReviewContinue || hasLocalWithheld(c.Reasons) {
		t.Fatalf("a gated slot without Q01 was withheld as if every gate passed: %+v", c)
	}
	noCanonicalInclude(t, d)
}

func TestC11LocalResearchIdentityAndPrincipals(t *testing.T) {
	for name, edit := range map[string]func(*d9Harness){
		"local mode, canonical principals": func(d *d9Harness) { d.d9.Uploader, d.d9.Reader = memWriter{d.store}, memReader{d.store} },
		"local mode, other notice":         func(d *d9Harness) { d.d9.LocalResearch.Notice = "local" },
		"local mode, other schema":         func(d *d9Harness) { d.d9.LocalResearch.Schema = "arena.d9.local-research.v0" },
		"canonical run, local principals": func(d *d9Harness) {
			d.d9.LocalResearch = nil
			d.d9.Uploader, d.d9.Reader = localWriter{memWriter{d.store}}, localReader{memReader{d.store}}
		},
	} {
		d := localHarness(t)
		edit(d)
		if _, err := d.runD9(0, nil); err == nil || !strings.Contains(err.Error(), "local-research") {
			t.Fatalf("%s: %v", name, err)
		}
		if len(d.entries(KindGateAStarted)) != 0 {
			t.Fatalf("%s: a Gate-A started", name)
		}
	}
}

func hasLocalWithheld(rs []string) bool {
	for _, r := range rs {
		if r == LocalResearchWithheld {
			return true
		}
	}
	return false
}

// C11 review MAJOR-1: the rolling stop rules see the canonical class of a
// withheld INCLUDE, so local research stops exactly where canonical does.
func TestC11WithheldIncludeIsIncludeToTheStopRules(t *testing.T) {
	d := localHarness(t)
	d.d9.QuiescenceTolerances = q01Record(d)
	d.d9.q01Queues = func(production.Slot) (bool, error) { return false, nil }
	var seen []q01.Input
	d.d9.q01Evaluate = fixedQ01(q01.OutcomePass, &seen)
	_, _ = d.runD9(0, nil)
	st := d.state()
	if len(st.Rows) == 0 {
		t.Fatal("no pattern rows")
	}
	for _, r := range st.Rows {
		if r.Class != ClassInclude || hasLocalWithheld(r.Reasons) {
			t.Fatalf("pattern row of a withheld slot %+v", r)
		}
		if c := d.closing(r.Sequence); !c.LocalResearchWithheld || c.OutcomeClass != ClassReviewContinue {
			t.Fatalf("closing %+v", c)
		}
	}
	// Three consecutive withheld slots never fire the consecutive-REVIEW
	// rule; three genuine REVIEWs do.
	row := st.Rows[0]
	withheld := []PatternRow{row, row, row}
	for i := range withheld {
		withheld[i].Sequence = int64(i + 1)
	}
	if s := EvaluatePatterns(d.s.Authority, withheld); len(s) != 0 {
		t.Fatalf("withheld INCLUDEs fired %+v", s)
	}
	review := append([]PatternRow{}, withheld...)
	for i := range review {
		review[i].Class = ClassReviewContinue
	}
	if s := EvaluatePatterns(d.s.Authority, review); len(s) == 0 {
		t.Fatal("control: three REVIEW rows fired nothing (the test would prove nothing)")
	}
}

// A withheld close is legal only as REVIEW_CONTINUE with the reason last.
func TestC11WithheldCloseLegality(t *testing.T) {
	g := &GenState{Phase: PhasePostflight}
	ok := ClosedRecord{Outcome: OutcomeAccepted, OutcomeClass: ClassReviewContinue, Reasons: []string{"x", LocalResearchWithheld}, LocalResearchWithheld: true}
	if err := legalClose(g, ok); err != nil {
		t.Fatal(err)
	}
	// A withheld gated slot needs an established Q01 evaluation, as a
	// canonical INCLUDE does.
	gated := &GenState{Phase: PhasePostflight, GateAStarted: true}
	if err := legalClose(gated, ok); err == nil {
		t.Fatal("a withheld gated slot without Q01 was legal")
	}
	gated.Quiescence = &QuiescenceRecord{Established: true, Contract: q01.ContractV1, Outcome: q01.OutcomePass}
	if err := legalClose(gated, ok); err != nil {
		t.Fatalf("a withheld gated slot with Q01 was refused: %v", err)
	}
	for name, r := range map[string]ClosedRecord{
		"withheld INCLUDE":        {Outcome: OutcomeAccepted, OutcomeClass: ClassInclude, Reasons: []string{LocalResearchWithheld}, LocalResearchWithheld: true},
		"withheld without reason": {Outcome: OutcomeAccepted, OutcomeClass: ClassReviewContinue, LocalResearchWithheld: true},
	} {
		if err := legalClose(g, r); err == nil {
			t.Fatalf("%s was legal", name)
		}
	}
}
