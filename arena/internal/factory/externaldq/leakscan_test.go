package externaldq

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainexport/brainexporttest"
	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/factory/experimenttruth"
)

var lsStart = time.Date(2026, 10, 15, 7, 0, 0, 0, time.UTC)

// lsEpisode matches the production episode-id pattern brainexport enforces.
const lsEpisode = "ep-0123456789abcdef0123"

func lsTruth() experimenttruth.Record {
	inj := lsStart.Add(200*time.Second + 123456789)
	return experimenttruth.Record{
		EpisodeID: "ep-ls", FaultFamily: "LATENCY_DEGRADATION", ExpectedExperimentalCondition: "SERVICE_LATENCY",
		FaultTarget:   &experimenttruth.Target{Service: "svc-001", ProviderRef: "target/ls-sl-svc001-300"},
		FaultConfig:   &experimenttruth.Config{ActuatorID: "F-SERVICE-LATENCY", SealedParametersSHA256: "sha256:" + strings.Repeat("9a", 32)},
		InjectionTime: &inj, TruthSeal: "sha256:" + strings.Repeat("7c", 32), ScenarioDigest: "sha256:" + strings.Repeat("5e", 32),
	}
}

// view builds a canonical (allowlist-clean) BrainView with one extra
// series whose label values are chosen by the test: a leak that survives
// the strict allowlist because it sits in a pattern-valid field.
func view(t *testing.T, labels map[string]string) []byte {
	t.Helper()
	var extra []brainview.RawSeries
	if labels != nil {
		l := map[string]string{"__name__": "http_requests_total", "service": "svc-002", "endpoint": "/work", "status": "200"}
		for k, v := range labels {
			l[k] = v
		}
		extra = append(extra, brainview.RawSeries{Labels: l, Samples: []brainview.RawSample{{At: lsStart.Add(15 * time.Second), Value: "1"}}})
	}
	raw, err := brainexporttest.View(lsStart, 720*time.Second, extra...)
	if err != nil {
		t.Fatalf("test view: %v", err)
	}

	return raw
}

func vocab() []string { return StaticVocabulary() }

func has(fs []LeakFinding, def, detail string) bool {
	for _, f := range fs {
		if f.Defense == def && strings.Contains(f.Detail, detail) {
			return true
		}
	}

	return false
}

// Control: a clean canonical view yields no finding with real tokens and
// the full vocabulary (no false refusal from case folding or separators).
func TestLeakScanCleanViewHasNoFinding(t *testing.T) {
	if fs := ScanBrainViewLeaks(view(t, nil), TruthTokens(lsTruth()), vocab()); len(fs) != 0 {
		t.Fatalf("clean view refused: %+v", fs)
	}
}

// A7 C6f–C6h and variants: case and separator re-spellings of evaluator
// vocabulary inside allowlist-valid label values.
func TestLeakScanCaseAndSeparatorVariants(t *testing.T) {
	for name, c := range map[string]struct {
		labels map[string]string
		word   string
	}{
		"C6f lower-case family in endpoint": {map[string]string{"endpoint": "/latency_degradation"}, "LATENCY_DEGRADATION"},
		"C6g DNS-1123 actuator as service":  {map[string]string{"service": "f-service-latency"}, "F-SERVICE-LATENCY"},
		"C6h kebab family in endpoint":      {map[string]string{"endpoint": "/latency-degradation"}, "LATENCY_DEGRADATION"},
		"path-separated family":             {map[string]string{"endpoint": "/redis/slow"}, "REDIS_SLOW"},
		"dotted condition":                  {map[string]string{"endpoint": "/pg.lock.contention"}, "PG_LOCK_CONTENTION"},
		"kebab scenario id as service":      {map[string]string{"service": "s-db-contention"}, "S-DB-CONTENTION"},
		"lower-case unverified actuator":    {map[string]string{"service": "f-minio-latency"}, "F-MINIO-LATENCY"},
		"kebab truth key in endpoint":       {map[string]string{"endpoint": "/fault-target"}, "fault_target"},
	} {
		t.Run(name, func(t *testing.T) {
			fs := ScanBrainViewLeaks(view(t, c.labels), TruthTokens(lsTruth()), vocab())
			if has(fs, LeakDefenseAllowlist, "") {
				t.Fatalf("precondition: the planted view must be allowlist-clean: %+v", fs)
			}
			if !has(fs, LeakDefenseVocabulary, c.word) && !has(fs, LeakDefenseTokenScan, "") {
				t.Fatalf("VOCABULARY_LEAK_UNDETECTED: %s; findings %+v", name, fs)
			}
		})
	}
}

// Truth tokens in re-cased / re-separated spellings (provider ref kebab vs
// snake, digest upper-cased) are caught by the token scan.
func TestLeakScanTokenVariants(t *testing.T) {
	for name, labels := range map[string]map[string]string{
		"provider ref snake-cased": {"endpoint": "/target_ls_sl_svc001_300"},
		"own condition kebab":      {"endpoint": "/service-latency"},
	} {
		fs := ScanBrainViewLeaks(view(t, labels), TruthTokens(lsTruth()), nil)
		if !has(fs, LeakDefenseTokenScan, "truth value") {
			t.Fatalf("TRUTH_TOKEN_UNDETECTED: %s: %+v", name, fs)
		}
	}
	if fs := ScanBrainViewLeaks(view(t, nil), nil, nil); !has(fs, LeakDefenseTokenScan, "no truth tokens") {
		t.Fatal("empty token list passed as a clean scan")
	}
}

// The controller seam: FileBrainViewReader reads a verified archive under
// <runDir>/archive, and the scan runs on what it returns.
func TestFileBrainViewReaderFeedsTheScan(t *testing.T) {
	runDir := t.TempDir()
	raw := view(t, map[string]string{"endpoint": "/latency-degradation"})
	if err := brainexporttest.Write(filepath.Join(runDir, "archive"), lsEpisode, raw, map[string][]byte{"evaluator/truth.json": []byte(`{}`)}, ""); err != nil {
		t.Fatal(err)
	}
	got, sum, err := FileBrainViewReader{}.BrainView(runDir, lsEpisode)
	if err != nil || len(sum) != 64 || string(got) != string(raw) {
		t.Fatalf("reader: %v %q", err, sum)
	}
	if fs := ScanBrainViewLeaks(got, TruthTokens(lsTruth()), vocab()); !has(fs, LeakDefenseVocabulary, "LATENCY_DEGRADATION") {
		t.Fatalf("leak through the reader not found: %+v", fs)
	}
	if _, _, err := (FileBrainViewReader{}).BrainView(runDir, "ep-ffffffffffffffffffff"); err == nil {
		t.Fatal("an absent archive must be an error, never an empty view")
	}
}
