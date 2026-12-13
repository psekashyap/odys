package classify

import (
	"errors"
	"path/filepath"
	"testing"
)

func load(t *testing.T) *Set {
	t.Helper()
	s, err := Load(filepath.Join("..", "..", "CLASSIFICATION.json"))
	if err != nil {
		t.Fatal(err)
	}

	return s
}

// TestEveryKnownSourceIsClassified covers every archive member and case path
// named by the audit (episodestore archive.go member table; the Day 9 case
// layout in arena_factory.py / d9live / productionrun).
func TestEveryKnownSourceIsClassified(t *testing.T) {
	s := load(t)
	want := map[string]Class{
		"archive:brain/brainview.json":              Brain,
		"archive:brain/brainview-5s.json":           Brain,
		"archive:observation/brain-metrics-5s.json": Eval,
		"archive:manifest.json":                     Eval,
		"archive:meta/episode.json":                 Eval,
		"archive:evaluator/truth.json":              Eval,
		"archive:evaluator/truth.seal":              Eval,
		"archive:evaluator/outcome.json":            Eval,
		"archive:observation/logs.json":             Eval,
		"archive:observation/kubernetes.json":       Eval,
		"case:episodes/P000002/run/archive/episodes/ep-0123456789abcdef0123/archive.tar.zst": Container,
		"case:episodes/P000002/run/archive/episodes/ep-0123456789abcdef0123/archive.sha256":  Eval,
		"case:episodes/P000002/run/archive/episodes/ep-0123456789abcdef0123/COMPLETE":        Eval,
		"case:episodes/P000002/run/archive/episodes/ep-0123456789abcdef0123/FINALIZING":      Excluded,
		"case:episodes/P000001/run/archive/staging/ep-x/tmp":                                 Excluded,
		"case:episodes/P000001/run/archive/envelopes/ep-0123456789abcdef0123.json":           Eval,
		"case:episodes/P000001/run/world-artifacts/worlds/materialized-abc.json":             Eval,
		"case:episodes/P000001/run/dataset/ep-0123456789abcdef0123.json":                     Eval,
		"case:episodes/P000002/run/journal/ep-0123456789abcdef0123/F1.json":                  Eval,
		"case:episodes/P000002/prometheus-export/http_requests_total.json":                   Eval,
		"case:episodes/P000002/prometheus-export/SUMMARY.json":                               Eval,
		"case:episodes/P000002/state/GUARD-LEDGER.jsonl":                                     Eval,
		"case:episodes/P000002/plan/targets.json":                                            Eval,
		"case:episodes/P000002/config/LAUNCH.json":                                           Eval,
		"case:episodes/P000002/receipts/F-ERROR-RATE.json":                                   Eval,
		"case:episodes/P000002/gate-a/qual/QUAL-STEPS.json":                                  Eval,
		"case:episodes/P000002/gate-a-receipt-envelope.json":                                 Eval,
		"case:episodes/P000002/credentials/pg.env":                                           Excluded,
		"case:episodes/P000002/runner-stdout.log":                                            Excluded,
		"case:episodes/P000002/SHA256SUMS":                                                   Eval,
		"case:evaluator-private/P000002/q01/Q01-VERDICT.json":                                Eval,
		"case:evaluator-private/P000002/external-dq/out/dq.json":                             Eval,
		"case:evaluator-private/P000002/experiment-truth/ep-0123456789abcdef0123.json":       Eval,
		"case:control/RUN.lock":                                                              Excluded,
		"case:ledger/E0001.jsonl":                                                            Eval,
		"record:CASE-RESULT.json":                                                            Eval,
		"record:CATALOGUE.json":                                                              Eval,
		"record:LR-INSPECT-C13.json":                                                         Eval,
		"record:DAY9-ML-FEATURES.csv":                                                        Eval,
	}
	for p, c := range want {
		got, _, err := s.Classify(p)
		if err != nil || got != c {
			t.Errorf("%s: got %q (%v), want %q", p, got, err, c)
		}
	}
}

// TestDefaultDeny: anything unknown is refused, and nothing but the two
// BRAIN-class archive members (brain/brainview.json and the dual-cadence
// brain/brainview-5s.json) is ever Brain-class.
func TestDefaultDeny(t *testing.T) {
	s := load(t)
	for _, p := range []string{"archive:brain/other.json", "archive:brain/brainview.json.bak", "archive:brain/brainview-15s.json", "archive:brain/brainview-5s.json.bak", "case:episodes/P000001/new-file.bin",
		"case:somewhere/else", "record:UNKNOWN.json", "evidence:x", "archive:../evaluator/truth.json", "case:/etc/passwd", "nonamespace"} {
		c, _, err := s.Classify(p)
		if !errors.Is(err, ErrUnclassified) || c == Brain {
			t.Errorf("%s: class %q err %v", p, c, err)
		}
	}
	brain := []string{}
	for _, r := range s.Rules {
		if r.Class == Brain {
			brain = append(brain, r.Pattern)
		}
	}
	if len(brain) != 2 || brain[0] != "archive:brain/brainview.json" || brain[1] != "archive:brain/brainview-5s.json" {
		t.Fatalf("BRAIN rules %v", brain)
	}
}
