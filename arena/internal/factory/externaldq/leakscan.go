package externaldq

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainexport"
	"github.com/psekashyap/odys/arena/internal/factory/experimenttruth"
)

// This file is the leaf truth-leak scanner (Day 9 A4, A7-F8/F11). It lives
// here, and not in factory/snapshot, because snapshot imports productionrun:
// the controller can import this package but not snapshot. snapshot's
// leakcheck.go delegates to it, so both layers apply one scan.

// Leak defenses reported by ScanBrainViewLeaks (same names as snapshot's).
const (
	LeakDefenseAllowlist  = "ALLOWLIST_CANONICAL_BRAINVIEW"
	LeakDefenseTokenScan  = "PER_EPISODE_TRUTH_TOKEN_SCAN"
	LeakDefenseVocabulary = "GLOBAL_EVALUATOR_VOCABULARY_SCAN"
)

// LeakFinding is one truth-leak finding. Any finding is F04 for the
// controller.
type LeakFinding struct {
	Defense string `json:"defense"`
	Detail  string `json:"detail"`
}

// staticVocabulary: evaluator-only words whatever an authority lists — the
// nine authoritative actuators and families (lineage map §4), every
// catalogue scenario ID, and the evaluator truth's own keys and modes.
var staticVocabulary = []string{
	"F-POD-CRASH", "F-SERVICE-LATENCY", "F-ERROR-RATE", "F-PG-LOCK-CONTENTION", "F-REDIS-LATENCY", "F-BAD-DEPLOY",
	"F-KAFKA-CONSUMER-SLOWDOWN", "F-RABBIT-CONSUMER-SLOWDOWN", "F-MINIO-LATENCY",
	"POD_CRASH_RESTART", "LATENCY_DEGRADATION", "SERVICE_ERROR", "DB_LOCK_CONTENTION", "REDIS_SLOW", "BAD_DEPLOY",
	"KAFKA_CONSUMER_SLOWDOWN", "RABBIT_CONSUMER_SLOWDOWN", "MINIO_LATENCY",
	"S-HEALTHY", "S-HEALTHY-UNDER-LOAD", "S-DEPENDENCY-TIMEOUT-CASCADE", "S-DB-CONTENTION", "S-DB-CONTENTION-UNDER-LOAD",
	"S-BAD-DEPLOY", "S-BAD-DEPLOY-UNDER-LOAD", "S-INDEPENDENT-COMPOUND", "S-KAFKA-BACKLOG", "S-KAFKA-BACKLOG-GROWTH",
	"S-KAFKA-CONSUMER-RESTART-RECOVERY", "S-PROVIDER-DEGRADATION-UNDER-LOAD", "S-RABBIT-BACKLOG", "S-RABBIT-BACKLOG-GROWTH",
	"PG_LOCK_CONTENTION", "REDIS_CLIENT_PATH_LATENCY", "SERVICE_ERROR_RATE", "SERVICE_LATENCY",
	"episode_mode", "fault_family", "fault_target", "fault_config", "injection_time", "expected_experimental_condition",
	"recovery_start", "recovery_complete", "harness_recovery", "brain_remediation", "controlled_fault", "sealed_parameters",
	"truth_seal", "EXPERIMENT_RESTORATION",
}

// StaticVocabulary returns a copy of the authority-independent vocabulary.
func StaticVocabulary() []string { return append([]string(nil), staticVocabulary...) }

// normalizeLeakText folds case and treats the separators _ - . / and
// space as one, so LATENCY_DEGRADATION, latency-degradation,
// /latency.degradation and f-service-latency (the DNS-1123 form of an
// actuator ID) all compare equal to their canonical spelling (A7-F11).
func normalizeLeakText(b []byte) []byte {
	out := bytes.ToLower(b)
	for i, c := range out {
		switch c {
		case '-', '.', '/', ' ':
			out[i] = '_'
		}
	}

	return out
}

// TruthTokens are one episode's own evaluator-truth values in every spelling
// a scan must catch: provider locator, truth-bearing instants (RFC 3339 in
// UTC and in the recorded zone, unix milli/nanoseconds), truth seal,
// scenario and sealed-parameter digests (with and without the algorithm
// prefix), the episode's own actuator, family and expected condition.
// Window/baseline lifecycle instants are BrainView facts and never tokens.
func TruthTokens(r experimenttruth.Record) []string {
	var out []string
	add := func(s string) {
		if s != "" {
			out = append(out, s)
		}
	}
	add(r.TruthSeal)
	add(r.ScenarioDigest)
	add(r.FaultFamily)
	add(r.ExpectedExperimentalCondition)
	if t := r.FaultTarget; t != nil {
		add(t.ProviderRef)
	}
	digests := []string{r.TruthSeal, r.ScenarioDigest}
	if c := r.FaultConfig; c != nil {
		add(c.SealedParametersSHA256)
		add(c.ActuatorID)
		digests = append(digests, c.SealedParametersSHA256)
	}
	for _, d := range digests {
		if _, hexPart, ok := strings.Cut(d, ":"); ok && len(hexPart) >= 32 {
			add(hexPart)
		}
	}
	instants := []*time.Time{r.InjectionTime, r.RecoveryStart, r.RecoveryComplete, r.FaultRemovedAt}
	for i := range r.Lifecycle {
		switch r.Lifecycle[i].Stage {
		case experimenttruth.StageInjectionStart, experimenttruth.StageInjectionConfirmed,
			experimenttruth.StageHarnessRecoveryStart, experimenttruth.StageHarnessRecoveryComplete:
			instants = append(instants, &r.Lifecycle[i].At)
		}
	}
	for _, t := range instants {
		if t == nil || t.IsZero() {
			continue
		}
		add(t.UTC().Format(time.RFC3339Nano))
		add(t.Format(time.RFC3339Nano))
		add(strconv.FormatInt(t.UnixNano(), 10))
		add(strconv.FormatInt(t.UnixMilli(), 10))
	}
	seen := map[string]bool{}
	dedup := out[:0]
	for _, t := range out {
		if !seen[t] {
			seen[t] = true
			dedup = append(dedup, t)
		}
	}

	return dedup
}

// decodedText returns every object key and string value of a JSON document,
// decoded (so \u escapes and "\/" are seen as the text they stand for), plus
// every number literal. nil when the document does not parse.
func decodedText(raw []byte) []string {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return nil
	}
	var out []string
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			for k, e := range x {
				out = append(out, k)
				walk(e)
			}
		case []any:
			for _, e := range x {
				walk(e)
			}
		case string:
			out = append(out, x)
		case json.Number:
			out = append(out, x.String())
		}
	}
	walk(doc)

	return out
}

// ScanBrainViewLeaks applies the canonical allowlist, the per-episode token
// scan and the vocabulary scan to one archived BrainView. Matching is done
// on the raw bytes and on the decoded keys/strings/numbers, case-folded and
// separator-normalized; RFC 3339 instants are compared by value. An empty
// token list is itself a finding: the per-episode scan cannot run.
func ScanBrainViewLeaks(raw []byte, tokens, vocabulary []string) []LeakFinding {
	var out []LeakFinding
	add := func(def, detail string) { out = append(out, LeakFinding{Defense: def, Detail: detail}) }
	if err := brainexport.CheckAllowlisted(raw); err != nil {
		add(LeakDefenseAllowlist, err.Error())
	}
	if len(tokens) == 0 {
		add(LeakDefenseTokenScan, "no truth tokens to scan: the per-episode scan cannot run")
	}
	decoded := decodedText(raw)
	hay := [][]byte{normalizeLeakText(raw)}
	var instants []time.Time
	for _, d := range decoded {
		hay = append(hay, normalizeLeakText([]byte(d)))
		for _, f := range strings.Fields(d) {
			if at, err := time.Parse(time.RFC3339Nano, f); err == nil {
				instants = append(instants, at)
			}
		}
	}
	contains := func(needle string) bool {
		n := normalizeLeakText([]byte(needle))
		if len(n) == 0 {
			return false
		}
		for _, h := range hay {
			if bytes.Contains(h, n) {
				return true
			}
		}

		return false
	}
	for _, t := range tokens {
		if t == "" {
			continue
		}
		hit := contains(t)
		if at, err := time.Parse(time.RFC3339Nano, t); err == nil && !hit {
			for _, x := range instants {
				if x.Equal(at) {
					hit = true

					break
				}
			}
		}
		if hit {
			add(LeakDefenseTokenScan, "truth value "+t)
		}
	}
	vs := append([]string(nil), vocabulary...)
	sort.Strings(vs)
	for _, v := range vs {
		if v != "" && contains(v) {
			add(LeakDefenseVocabulary, "evaluator vocabulary "+v)
		}
	}

	return out
}

// BrainViewReader is the controller-side seam (A7 §5): it returns the
// archived, verified BrainView bytes of one episode so the controller can
// scan for truth leaks itself instead of trusting the manifest's reasons.
type BrainViewReader interface {
	BrainView(runDir, episodeID string) (raw []byte, sha256 string, err error)
}

// FileBrainViewReader reads <runDir>/archive through brainexport, which
// verifies the archive, its sidecar digest and the canonical BrainView.
type FileBrainViewReader struct{}

// BrainView implements BrainViewReader.
func (FileBrainViewReader) BrainView(runDir, episodeID string) ([]byte, string, error) {
	exp, err := brainexport.ReadBrainView(filepath.Join(runDir, "archive"), episodeID)
	if err != nil {
		return nil, "", err
	}

	return exp.Raw, exp.BrainViewSHA256, nil
}
