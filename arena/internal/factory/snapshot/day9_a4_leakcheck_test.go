package snapshot

import (
	"bytes"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainexport"
	"github.com/psekashyap/odys/arena/internal/factory/experimenttruth"
	"github.com/psekashyap/odys/arena/internal/factory/production"
)

// Adversarial truth-isolation tests for the Day 9 A4 leakcheck hardening.
// Each plants one evaluator-truth value in a BrainView in a spelling the
// pre-Day-9 scan missed and asserts the specific defense fires on its own
// (independently of the allowlist).

var (
	a4Inject  = time.Date(2026, 10, 15, 7, 3, 20, 123456789, time.UTC)
	a4Recover = time.Date(2026, 10, 15, 7, 6, 41, 987654321, time.UTC)
	a4WStart  = time.Date(2026, 10, 15, 7, 0, 0, 0, time.UTC)
	a4Seal    = "sha256:" + strings.Repeat("ab12", 16)
	a4Params  = "sha256:" + strings.Repeat("cd34", 16)
	a4Digest  = "sha256:" + strings.Repeat("ef56", 16)
)

func a4Record() experimenttruth.Record {
	inj, rec := a4Inject, a4Recover
	return experimenttruth.Record{
		EpisodeID: "ep-a4-leak", FaultFamily: "LATENCY_DEGRADATION", ExpectedExperimentalCondition: "LATENCY_ELEVATED_AT_TARGET",
		FaultTarget:   &experimenttruth.Target{Service: "svc-orders", Slot: "d0", ProviderKind: "deployment", ProviderRef: "arena-w1/deploy/svc-orders-7f9c"},
		FaultConfig:   &experimenttruth.Config{ActuatorID: "F-SERVICE-LATENCY", SealedParametersSHA256: a4Params},
		InjectionTime: &inj, RecoveryComplete: &rec, TruthSeal: a4Seal, ScenarioDigest: a4Digest,
		WindowStart: a4WStart, WindowEnd: a4WStart.Add(12 * time.Minute),
		Lifecycle: []experimenttruth.Event{
			{Stage: experimenttruth.StageObservationStart, At: a4WStart},
			{Stage: experimenttruth.StageInjectionConfirmed, At: a4Inject.Add(2 * time.Second)},
			{Stage: experimenttruth.StageObservationComplete, At: a4WStart.Add(12 * time.Minute)},
		},
	}
}

// plant inserts a JSON string value into the sentinel view (the allowlist
// refuses it too; the assertions are about the token/vocabulary defenses).
func plant(value string) []byte {
	return bytes.Replace(sentinelView(), []byte(`"schema_version":"arena.brainview.v1"`),
		[]byte(`"schema_version":"arena.brainview.v1 `+value+`"`), 1)
}

func plantNumber(n string) []byte {
	return bytes.Replace(sentinelView(), []byte(`"logs":[]`), []byte(`"logs":[],"n":`+n), 1)
}

func fired(leaks []Leak, defense, detail string) bool {
	for _, l := range leaks {
		if l.Defense == defense && strings.Contains(l.Detail, detail) {
			return true
		}
	}

	return false
}

func TestDay9A4TokenScanSeesNonCanonicalSpellings(t *testing.T) {
	r := a4Record()
	tokens := TruthTokens(r)
	escape := func(s string) string { return strings.ReplaceAll(s, "-", `-`) }
	cases := map[string]struct {
		raw    []byte
		detail string
	}{
		"injection instant, \\u-escaped": {plant(escape(a4Inject.Format(time.RFC3339Nano))), a4Inject.Format(time.RFC3339Nano)},
		"injection instant, unix nanos":  {plantNumber(strconv.FormatInt(a4Inject.UnixNano(), 10)), strconv.FormatInt(a4Inject.UnixNano(), 10)},
		"injection instant, unix millis": {plant(strconv.FormatInt(a4Inject.UnixMilli(), 10)), strconv.FormatInt(a4Inject.UnixMilli(), 10)},
		// The leak is reported under the canonical (UTC) token it matches by instant.
		"recovery instant, local zone":       {plant(a4Recover.In(time.FixedZone("X", 5*3600)).Format(time.RFC3339Nano)), a4Recover.UTC().Format(time.RFC3339Nano)},
		"truth seal, upper-cased":            {plant(strings.ToUpper(a4Seal)), a4Seal},
		"truth seal, bare hex":               {plant(strings.Repeat("ab12", 16)), strings.Repeat("ab12", 16)},
		"sealed params, bare hex":            {plant(strings.Repeat("cd34", 16)), strings.Repeat("cd34", 16)},
		"provider ref, \\/-escaped":          {plant(strings.ReplaceAll("arena-w1/deploy/svc-orders-7f9c", "/", `\/`)), "arena-w1/deploy/svc-orders-7f9c"},
		"episode's own actuator id":          {plant(escape("F-SERVICE-LATENCY")), "F-SERVICE-LATENCY"},
		"episode's own family":               {plant("latency_degradation"), "LATENCY_DEGRADATION"},
		"episode's expected condition":       {plant("LATENCY_ELEVATED_AT_TARGET"), "LATENCY_ELEVATED_AT_TARGET"},
		"lifecycle injection-confirmed time": {plant(a4Inject.Add(2 * time.Second).Format(time.RFC3339Nano)), a4Inject.Add(2 * time.Second).Format(time.RFC3339Nano)},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if leaks := ScanBrainView("ep-a4-leak", c.raw, tokens, nil); !fired(leaks, DefenseTokenScan, c.detail) {
				t.Fatalf("TRUTH_LEAK_UNDETECTED: %s; leaks %+v", name, leaks)
			}
		})
	}
}

// The window's own instants are BrainView facts, not secrets: the lifecycle
// stages that coincide with them are not tokens (no false refusal).
func TestDay9A4WindowInstantsAreNotTokens(t *testing.T) {
	for _, tok := range TruthTokens(a4Record()) {
		for _, w := range []time.Time{a4WStart, a4WStart.Add(12 * time.Minute)} {
			if tok == w.Format(time.RFC3339Nano) || tok == strconv.FormatInt(w.UnixNano(), 10) {
				t.Fatalf("window instant %s became a truth token", tok)
			}
		}
	}
	if leaks := ScanBrainView("ep-a4-leak", plant(a4WStart.Format(time.RFC3339Nano)), TruthTokens(a4Record()), nil); fired(leaks, DefenseTokenScan, "truth value") {
		t.Fatalf("window start refused as truth: %+v", leaks)
	}
}

func TestDay9A4EmptyTokenListIsARefusalNotACleanScan(t *testing.T) {
	if leaks := ScanBrainView("ep-a4-leak", sentinelView(), nil, nil); !fired(leaks, DefenseTokenScan, "no truth tokens") {
		t.Fatalf("an unscannable episode passed: %+v", leaks)
	}
}

// The vocabulary never shrinks with the authority: all nine actuators and
// families are evaluator-only words even for an authority with none.
func TestDay9A4VocabularyIsAuthorityIndependent(t *testing.T) {
	vocab := Vocabulary(production.Authority{})
	set := map[string]bool{}
	for _, v := range vocab {
		set[v] = true
	}
	for _, w := range []string{"F-POD-CRASH", "F-SERVICE-LATENCY", "F-ERROR-RATE", "F-PG-LOCK-CONTENTION", "F-REDIS-LATENCY", "F-BAD-DEPLOY",
		"F-KAFKA-CONSUMER-SLOWDOWN", "F-RABBIT-CONSUMER-SLOWDOWN", "F-MINIO-LATENCY", "POD_CRASH_RESTART", "LATENCY_DEGRADATION", "SERVICE_ERROR",
		"DB_LOCK_CONTENTION", "REDIS_SLOW", "BAD_DEPLOY", "KAFKA_CONSUMER_SLOWDOWN", "RABBIT_CONSUMER_SLOWDOWN", "MINIO_LATENCY", "S-INDEPENDENT-COMPOUND"} {
		if !set[w] {
			t.Fatalf("vocabulary lacks %s", w)
		}
	}
	for name, raw := range map[string][]byte{
		"escaped actuator":     plant(`F-ERROR-RATE`),
		"family as a key":      bytes.Replace(sentinelView(), []byte(`"logs":[]`), []byte(`"logs":[],"REDIS_SLOW":1`), 1),
		"escaped truth key":    bytes.Replace(sentinelView(), []byte(`"logs":[]`), []byte(`"logs":[],"injection_time":1`), 1),
		"upper-cased key word": bytes.Replace(sentinelView(), []byte(`"logs":[]`), []byte(`"logs":[],"FAULT_TARGET":1`), 1),
	} {
		if leaks := ScanBrainView("ep-a4-leak", raw, []string{"unused-token-xxxxxxxx"}, vocab); !fired(leaks, DefenseVocabulary, "") {
			t.Fatalf("VOCABULARY_LEAK_UNDETECTED: %s: %+v", name, leaks)
		}
	}
}

// An invariant that cannot be checked is not satisfied.
func TestDay9A4StructureCannotPassUnverified(t *testing.T) {
	inv := StructuralInvariants{WindowSeconds: 720, StepSeconds: 15, SchemaVersion: "arena.brainview.v1"}
	noMetrics := brainexport.Structure{SchemaVersion: "arena.brainview.v1", WindowSeconds: 720, CoverageMatchesWindow: true}
	if leaks := CheckStructure("ep-a4", noMetrics, inv); !fired(leaks, DefenseStructure, "cannot be verified") {
		t.Fatalf("a view with no metric samples passed the step invariant: %+v", leaks)
	}
	good := noMetrics
	good.MetricSeries, good.SampleStepsSeconds = 3, []float64{15}
	if leaks := CheckStructure("ep-a4", good, inv); len(leaks) != 0 {
		t.Fatalf("control view refused: %+v", leaks)
	}
	if leaks := CheckStructure("ep-a4", good, StructuralInvariants{}); !fired(leaks, DefenseStructure, "not configured") {
		t.Fatalf("unconfigured invariants passed: %+v", leaks)
	}
	// Mode-revealing shape: a fault episode whose capture step differs.
	odd := good
	odd.SampleStepsSeconds = []float64{15, 5}
	if leaks := CheckStructure("ep-a4", odd, inv); !fired(leaks, DefenseStructure, "sample step") {
		t.Fatalf("step side channel passed: %+v", leaks)
	}
}

func TestDay9A4SentinelStillFiresWithHardenedScan(t *testing.T) {
	if missed := SelfTest(Vocabulary(production.Authority{})); len(missed) != 0 {
		t.Fatalf("sentinel self-test missed: %v", missed)
	}
}

// A7-F11 through the snapshot API (delegated to externaldq): lower-case,
// kebab and DNS-1123 spellings of evaluator vocabulary are detected.
func TestDay9A4SnapshotVocabularyCaseAndSeparatorFolding(t *testing.T) {
	vocab := Vocabulary(production.Authority{})
	for _, v := range []string{"/latency_degradation", "/latency-degradation", "f-service-latency", "Redis.Slow"} {
		if leaks := ScanBrainView("ep-a4", plant(v), []string{"unused-token-xxxxxxxx"}, vocab); !fired(leaks, DefenseVocabulary, "") {
			t.Fatalf("VOCABULARY_LEAK_UNDETECTED %q: %+v", v, leaks)
		}
	}
}

// Regression (A7 C6s.pos after L11): a regular structure passes even when
// the hand-built Structure leaves MetricSeries unset; the A4 "unverifiable"
// rule keys on measured steps only. Every shape side channel still refuses.
func TestDay9A4RegularStructureWithoutSeriesCountPasses(t *testing.T) {
	inv := StructuralInvariants{WindowSeconds: 720, StepSeconds: 15, SchemaVersion: "arena.brainview.v1"}
	good := brainexport.Structure{SchemaVersion: "arena.brainview.v1", WindowSeconds: 720, CoverageMatchesWindow: true, SampleStepsSeconds: []float64{15}}
	if leaks := CheckStructure("ep-a4", good, inv); len(leaks) != 0 {
		t.Fatalf("benign structure refused (over-refusal): %+v", leaks)
	}
	for name, mut := range map[string]func(*brainexport.Structure){
		"window 600 s":        func(s *brainexport.Structure) { s.WindowSeconds = 600 },
		"coverage not window": func(s *brainexport.Structure) { s.CoverageMatchesWindow = false },
		"step 30 s":           func(s *brainexport.Structure) { s.SampleStepsSeconds = []float64{30} },
		"no measured step":    func(s *brainexport.Structure) { s.SampleStepsSeconds = nil },
		"schema":              func(s *brainexport.Structure) { s.SchemaVersion = "x" },
	} {
		st := good
		mut(&st)
		if leaks := CheckStructure("ep-a4", st, inv); !fired(leaks, DefenseStructure, "") {
			t.Fatalf("side channel %s not detected", name)
		}
	}
}
