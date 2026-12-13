package odysrec

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A score that carries parity_evidence (M5_SHADOW_COMPUTATIONAL_PARITY) is
// shown with its class and limitations, never as PRODUCER_ATTESTED; an M5
// SCORED record without it is read but shown UNVERIFIED; M1-M4 are unchanged. SYNTHETIC records of
// gen_incident_records.py (the Python verdicts in python-parity/MANIFEST.json).
func TestParityEvidenceIsNeverShownAsGoldenAttested(t *testing.T) {
	load := func(name string) *Score {
		raw, err := os.ReadFile(filepath.Join("testdata", "python-parity", name))
		if err != nil {
			t.Fatal(err)
		}
		if p := Problems(raw); len(p) != 0 {
			t.Fatalf("%s: %v", name, p)
		}
		var sc Score
		if err := json.Unmarshal(raw, &sc); err != nil {
			t.Fatal(err)
		}
		return &sc
	}
	stream := func(scs ...*Score) (parity, detail string) {
		sc := scs[0]
		s := &Set{}
		for i, x := range scs {
			s.records = append(s.records, &record{contract: ContractScore, id: string(rune('a' + i)), score: x})
		}
		s.buildObservability()
		for _, st := range s.obs.Streams {
			if st.StreamID == sc.Stream.StreamID {
				return st.Parity, st.Detail
			}
		}
		t.Fatalf("no stream %s", sc.Stream.StreamID)
		return "", ""
	}

	with := load("score-parity-evidence-ok.json")
	if with.ParityEvidence == nil || with.Status != "SCORED" {
		t.Fatal("fixture: expected a SCORED record with parity_evidence")
	}
	parity, detail := stream(with)
	if parity != ShadowComputationalParity {
		t.Fatalf("parity %q, want %q", parity, ShadowComputationalParity)
	}
	for _, want := range []string{"SHADOW only", "NOT historical golden-vector parity", with.ParityEvidence.Limitations[0]} {
		if !strings.Contains(detail, want) {
			t.Fatalf("detail %q lacks %q", detail, want)
		}
	}

	// a later abstaining record of the same stream does not hide the class
	later := *with
	later.Status, later.Score, later.Verdict, later.ParityEvidence = "NOT_SCOREABLE", nil, nil, nil
	later.NotScoreable = &struct {
		Reason string `json:"reason"`
		Detail string `json:"detail"`
	}{Reason: "FEATURE_CADENCE_MISMATCH", Detail: "a 15 s view"}
	later.ProducedAt = with.ProducedAt + "~later"
	parity, detail = stream(with, &later)
	if parity != ShadowComputationalParity || !strings.Contains(detail, "NOT historical golden-vector parity") ||
		!strings.Contains(detail, "Latest record: FEATURE_CADENCE_MISMATCH") {
		t.Fatalf("with a later abstention: parity %q detail %q", parity, detail)
	}

	// an M5 SCORED record WITHOUT parity_evidence (an old record or another
	// producer) is read, but never shown as attested
	without := load("ok-score.json")
	if without.ParityEvidence != nil || without.Status != "SCORED" || without.Stream.StreamID != "M5-D01" {
		t.Fatal("fixture: expected an M5-D01 SCORED record without parity_evidence")
	}
	parity, detail = stream(without)
	if parity != "UNVERIFIED" || !strings.Contains(detail, "without parity_evidence") {
		t.Fatalf("M5 without parity_evidence: parity %q detail %q, want UNVERIFIED", parity, detail)
	}
	// both kinds in one stream: the class is shown, and the unattested ones are counted
	parity, detail = stream(with, without)
	if parity != ShadowComputationalParity || !strings.Contains(detail, "1 SCORED record(s) without parity_evidence are not attested") {
		t.Fatalf("mixed M5 stream: parity %q detail %q", parity, detail)
	}

	// M1-M4 are unchanged: a SCORED record (golden parity) is PRODUCER_ATTESTED
	m1 := *without
	m1.Stream.StreamID = "M1"
	if parity, _ := stream(&m1); parity != "PRODUCER_ATTESTED" {
		t.Fatalf("M1 SCORED: parity %q, want PRODUCER_ATTESTED (unchanged)", parity)
	}
}
