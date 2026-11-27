// Package guardbridge maps the guard v5 verdict into the Day 9 stop
// rules (E4):
//
//	B03 GUARD_CEILING_BREACH  (PAUSE) the guard decided an abort (a ceiling, floor,
//	                                  timeout or invariant check breached on
//	                                  `consecutive` ticks), or it could not verify
//	                                  cleanup of the planned namespace
//	B04 GUARD_VERDICT_MISSING (PAUSE) there is no trustworthy verdict: files absent,
//	                                  unparseable, stale, from the wrong guard sha,
//	                                  wrong config/step/namespace, weakened ceilings,
//	                                  a broken ledger chain, an inconsistent
//	                                  result/ledger/ABORT triple, or the guard
//	                                  itself failed (GUARD_ERROR_ABORT)
//
// The guard (day8eng/c4-commander/guard_v5_def010.py, sha256 GuardV5SHA256;
// versioned from guard v4 by derive_guard_v5_def010.py, IC-1 list-order fix)
// is not modified and stays the episode's safety owner: it decides and
// executes the abort. This package only reads its evidence afterwards (or
// at any time, for staleness) and fails closed.
//
// Guard output format (read from the guard source):
//
//	state/GUARD-LEDGER.jsonl  one record per line, json.dumps(sort_keys=True,
//	                          separators=(',', ':')) + '\n', keys
//	                          {at,data,previous_sha256,schema,seq,stage,step};
//	                          previous_sha256 = sha256(previous raw line incl.
//	                          '\n'), "" for seq 1; first stage GUARD_STARTED
//	                          (data: config_sha256, thresholds, interval_s,
//	                          consecutive, pid); last stage GUARD_FINISHED (data =
//	                          GUARD-RESULT minus schema)
//	state/GUARD-RESULT.json   {schema: day8-live02.guard-result.v1, step, namespace,
//	                          outcome: EXPERIMENT_EXITED|ABORTED|GUARD_ERROR_ABORT,
//	                          breaches?, experiment_stop?, cleanup_verified,
//	                          ledger_head_sha256}
//	state/ABORT.json          present iff an abort was decided
//	                          {schema: day8-live02.abort.v1, step, at, breaches,
//	                          observed, policy{interval_s, consecutive}}
//
// The guard's ceilings are not in its source: it reads them from the runner
// config ("thresholds"). They are pinned here (Ceilings) to the Day 8 live
// runner configuration (make_stages_c4.py runner_config) and checked against
// the GUARD_STARTED record of every verdict, so a verdict from a guard run
// with weakened ceilings is B04.
//
// What this does NOT prove: the ledger is hash-chained, not signed. A
// same-UID or root-equivalent actor can write a fully consistent fake
// GUARD-LEDGER/GUARD-RESULT pair, and the guard sha is measured by the
// caller, not attested by an independent party. This is a consistency and
// fail-closed check, not an authenticity boundary.
package guardbridge

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"syscall"
	"time"
)

// Reserved rule IDs (DAY9-INTERFACE-CONTRACT §2).
const (
	RuleNone           = ""
	RuleCeilingBreach  = "B03"
	RuleVerdictMissing = "B04"
)

// GuardV5SHA256 is the only guard identity whose verdict is accepted
// (day8eng/c4-commander/guard_v5_def010.py).
const GuardV5SHA256 = "4e42f9c691fbc1971974cdbb119fa421f5d849885156402256fe39d9a1a30d69"

// GuardV4SHA256 is the superseded guard v4 (guard_v4_def010.py, kept in the
// tree for reproducibility; its ReplicaSet-before-pod list order produced the
// IC-1 false positive, docs/odys-integration/IC1-GUARD-ADJUDICATION.md). It is
// recorded for diagnostics only and is refused (B04).
const GuardV4SHA256 = "bdaf7c99ef3580ee55430c0d5fab3f59ed567b5fcb6d14a9c54ce07ad1ea0102"

// GuardV2SHA256 is the guard most Day 8 stages actually ran (26 of 27 runner
// configs pin it; v4 with no bad_deploy_allow is code-equivalent). It is
// recorded for diagnostics only and is refused (B04).
const GuardV2SHA256 = "5958e23ce863dfd893e440658540bd0ea4607ae73b42929c3c381da172ee3597"

// Guard output schemas and live policy.
const (
	LedgerSchema      = "day8-live02.guard-ledger.v1"
	ResultSchema      = "day8-live02.guard-result.v1"
	AbortSchema       = "day8-live02.abort.v1"
	LiveIntervalS     = 15
	LiveConsecutive   = 2
	OutcomeExited     = "EXPERIMENT_EXITED"
	OutcomeAborted    = "ABORTED"
	OutcomeGuardError = "GUARD_ERROR_ABORT"
)

// Ceilings are the unchanged guard v4/v5 ceilings (Day 8 live runner config):
// internal HTTP 300 rps, downstream retries 30/s, queue depth 500, trace
// 400k spans x 0.8 retained, cumulative HTTP 120000, front-door 3.0 rps.
// Every verdict's GUARD_STARTED thresholds must carry exactly these values.
var Ceilings = map[string]float64{
	"internal_http_rps_max":        300,
	"downstream_retry_rps_max":     30,
	"queue_depth_max":              500,
	"trace_max_spans":              400000,
	"trace_retained_fraction_max":  0.8,
	"cumulative_http_requests_max": 120000,
	"ingress_rps_max":              3.0,
}

// MinFloors are lower bounds on the guard's host floors (not weaker than the
// Day 8 live runner config). OperationalKeys must be present and > 0.
var (
	MinFloors       = map[string]float64{"disk_floor_gib": 12, "mem_available_floor_gib": 4}
	OperationalKeys = []string{"wall_clock_s", "startup_timeout_s", "abort_wait_s", "cleanup_wait_s", "teardown_timeout_s"}
)

// breachKind classifies the guard's check names (guard v5 evaluate(), same as v4).
var breachKind = map[string]string{
	"ingress_rps": "ceiling", "internal_http_rps": "ceiling", "retry_rps": "ceiling", "queue_depth": "ceiling",
	"cumulative_http_requests": "ceiling", "trace_capacity": "ceiling",
	"disk_floor": "floor", "memory_floor": "floor",
	"wall_clock": "timeout", "startup_timeout": "timeout", "teardown_stalled": "timeout",
	"runner_alive": "invariant", "namespace_scope": "invariant", "image_identity": "invariant",
	"attempt_telemetry": "telemetry", "queue_depth_known": "telemetry", "telemetry_targets": "telemetry",
}

// Expect is what the caller (A1) binds the verdict to.
type Expect struct {
	// GuardSHA256 is the sha256 the caller measured of the exact guard file
	// it passed to the interpreter. It must equal GuardV5SHA256.
	GuardSHA256 string
	// ConfigSHA256 is the sha256 of the runner config the caller wrote for
	// this guard run; GUARD_STARTED.config_sha256 must equal it.
	ConfigSHA256 string
	Step         string
	Namespace    string
	// NotBefore is the time the caller started the guard; every ledger
	// record must be at or after it (a verdict from an earlier run is stale).
	NotBefore time.Time
	// Now and MaxAge bound staleness: GUARD_FINISHED must be no older than
	// MaxAge at Now, and no record may be after Now.
	Now    time.Time
	MaxAge time.Duration
}

// Breach is one fired guard check.
type Breach struct {
	Check  string          `json:"check"`
	Kind   string          `json:"kind"`
	Detail json.RawMessage `json:"detail"`
}

// Verdict is the bridge verdict.
type Verdict struct {
	RuleID          string   `json:"rule_id"`
	Outcome         string   `json:"outcome,omitempty"`
	Breaches        []Breach `json:"breaches,omitempty"`
	CleanupVerified bool     `json:"cleanup_verified"`
	LedgerHead      string   `json:"ledger_head_sha256,omitempty"`
	Reasons         []string `json:"reasons,omitempty"`
}

// OK reports a clean pass (EXPERIMENT_EXITED, cleanup verified, no breach).
func (v Verdict) OK() bool { return v.RuleID == RuleNone }

func missing(format string, args ...any) Verdict {
	return Verdict{RuleID: RuleVerdictMissing, Reasons: []string{fmt.Sprintf(format, args...)}}
}

// MaxFileBytes bounds every evidence file read.
const MaxFileBytes = 64 << 20

// Files are the raw guard evidence. Abort is nil when ABORT.json is absent.
type Files struct {
	Ledger []byte
	Result []byte
	Abort  []byte
}

// ReadState reads the guard evidence from stateDir, refusing symlinks,
// non-regular files and oversize files. ABORT.json may be absent.
func ReadState(stateDir string) (Files, error) {
	var f Files
	var err error
	if f.Ledger, err = readRegular(filepath.Join(stateDir, "GUARD-LEDGER.jsonl")); err != nil {
		return f, err
	}
	if f.Result, err = readRegular(filepath.Join(stateDir, "GUARD-RESULT.json")); err != nil {
		return f, err
	}
	f.Abort, err = readRegular(filepath.Join(stateDir, "ABORT.json"))
	if errors.Is(err, os.ErrNotExist) {
		f.Abort, err = nil, nil
	}

	return f, err
}

func readRegular(path string) ([]byte, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, syscall.ENOENT) {
			return nil, fmt.Errorf("%s: %w", path, os.ErrNotExist)
		}

		return nil, fmt.Errorf("%s: %w (symlinks are refused)", path, err)
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file (%s)", path, st.Mode())
	}
	if st.Size() > MaxFileBytes {
		return nil, fmt.Errorf("%s is %d bytes (> %d)", path, st.Size(), MaxFileBytes)
	}
	raw, err := io.ReadAll(io.LimitReader(f, MaxFileBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > MaxFileBytes {
		return nil, fmt.Errorf("%s grew beyond %d bytes", path, MaxFileBytes)
	}

	return raw, nil
}

// Read reads stateDir and evaluates it. Any read error is B04.
func Read(stateDir string, want Expect) Verdict {
	f, err := ReadState(stateDir)
	if err != nil {
		return missing("guard evidence unreadable: %v", err)
	}

	return Evaluate(f, want)
}

type record struct {
	At             string          `json:"at"`
	Data           json.RawMessage `json:"data"`
	PreviousSHA256 *string         `json:"previous_sha256"`
	Schema         string          `json:"schema"`
	Seq            *int64          `json:"seq"`
	Stage          string          `json:"stage"`
	Step           string          `json:"step"`
	at             time.Time
	raw            []byte
}

func strictUnmarshal(raw []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("trailing data")
	}

	return nil
}

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)

	return hex.EncodeToString(s[:])
}

// parseLedger verifies the chain and returns the records.
func parseLedger(raw []byte, step string) ([]record, string, error) {
	if len(raw) == 0 || raw[len(raw)-1] != '\n' {
		return nil, "", errors.New("ledger is empty or does not end with a newline")
	}
	var out []record
	prev := ""
	// Split exactly on '\n' (no CR stripping): the chain is over raw bytes.
	for _, line := range bytes.SplitAfter(raw, []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		var r record
		if err := strictUnmarshal(line, &r); err != nil {
			return nil, "", fmt.Errorf("ledger line %d: %v", len(out)+1, err)
		}
		if r.Seq == nil || r.PreviousSHA256 == nil || r.Data == nil || r.Stage == "" || r.At == "" {
			return nil, "", fmt.Errorf("ledger line %d: missing field", len(out)+1)
		}
		if r.Schema != LedgerSchema {
			return nil, "", fmt.Errorf("ledger line %d: schema %q", len(out)+1, r.Schema)
		}
		if *r.Seq != int64(len(out)+1) {
			return nil, "", fmt.Errorf("ledger line %d: seq %d", len(out)+1, *r.Seq)
		}
		if *r.PreviousSHA256 != prev {
			return nil, "", fmt.Errorf("ledger line %d: previous_sha256 %q, chain wants %q", len(out)+1, *r.PreviousSHA256, prev)
		}
		if r.Step != step {
			return nil, "", fmt.Errorf("ledger line %d: step %q, want %q", len(out)+1, r.Step, step)
		}
		at, err := time.Parse(time.RFC3339Nano, r.At)
		if err != nil {
			return nil, "", fmt.Errorf("ledger line %d: at %q: %v", len(out)+1, r.At, err)
		}
		if len(out) > 0 && at.Before(out[len(out)-1].at) {
			return nil, "", fmt.Errorf("ledger line %d: time runs backwards", len(out)+1)
		}
		r.at, r.raw = at, line
		out = append(out, r)
		prev = sha256Hex(line)
	}

	return out, prev, nil
}

type started struct {
	ConfigSHA256 string                     `json:"config_sha256"`
	Consecutive  *int                       `json:"consecutive"`
	IntervalS    *float64                   `json:"interval_s"`
	PID          *int64                     `json:"pid"`
	Thresholds   map[string]json.RawMessage `json:"thresholds"`
}

type result struct {
	Schema          string                     `json:"schema"`
	Step            string                     `json:"step"`
	Namespace       string                     `json:"namespace"`
	Outcome         string                     `json:"outcome"`
	Breaches        map[string]json.RawMessage `json:"breaches,omitempty"`
	ExperimentStop  *string                    `json:"experiment_stop,omitempty"`
	CleanupVerified *bool                      `json:"cleanup_verified"`
	LedgerHead      string                     `json:"ledger_head_sha256"`
}

type abortDoc struct {
	Schema   string                     `json:"schema"`
	Step     string                     `json:"step"`
	At       string                     `json:"at"`
	Breaches map[string]json.RawMessage `json:"breaches"`
	Observed json.RawMessage            `json:"observed"`
	Policy   struct {
		IntervalS   float64 `json:"interval_s"`
		Consecutive int     `json:"consecutive"`
	} `json:"policy"`
}

func checkThresholds(th map[string]json.RawMessage) []string {
	var bad []string
	num := func(k string) (float64, bool) {
		raw, ok := th[k]
		if !ok {
			return 0, false
		}
		var v float64
		if err := json.Unmarshal(raw, &v); err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, false
		}

		return v, true
	}
	keys := make([]string, 0, len(Ceilings))
	for k := range Ceilings {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if v, ok := num(k); !ok || v != Ceilings[k] {
			bad = append(bad, fmt.Sprintf("ceiling %s=%s, pinned %v", k, th[k], Ceilings[k]))
		}
	}
	for k, min := range MinFloors {
		if v, ok := num(k); !ok || v < min {
			bad = append(bad, fmt.Sprintf("floor %s=%s, must be >= %v", k, th[k], min))
		}
	}
	for _, k := range OperationalKeys {
		if v, ok := num(k); !ok || v <= 0 {
			bad = append(bad, fmt.Sprintf("operational %s=%s, must be > 0", k, th[k]))
		}
	}
	sort.Strings(bad)

	return bad
}

func canonEqual(a, b json.RawMessage) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}

	return reflect.DeepEqual(x, y)
}

// Evaluate is the pure verdict over the raw guard evidence.
func Evaluate(f Files, want Expect) Verdict {
	switch {
	case want.GuardSHA256 != GuardV5SHA256:
		label := "unknown"
		switch want.GuardSHA256 {
		case GuardV2SHA256:
			label = "guard v2 (Day 8 default)"
		case GuardV4SHA256:
			label = "guard v4 (superseded by v5)"
		}

		return missing("guard sha256 %q (%s) is not the pinned guard v5 %s", want.GuardSHA256, label, GuardV5SHA256)
	case len(want.ConfigSHA256) != 64 || want.Step == "" || want.Namespace == "":
		return missing("expectation incomplete: config sha, step and namespace are required")
	case want.NotBefore.IsZero() || want.Now.IsZero() || want.MaxAge <= 0 || want.NotBefore.After(want.Now):
		return missing("expectation clock incomplete or inconsistent: not_before=%v now=%v max_age=%s", want.NotBefore, want.Now, want.MaxAge)
	}
	recs, head, err := parseLedger(f.Ledger, want.Step)
	if err != nil {
		return missing("guard ledger: %v", err)
	}
	if len(recs) < 2 || recs[0].Stage != "GUARD_STARTED" || recs[len(recs)-1].Stage != "GUARD_FINISHED" {
		return missing("guard ledger does not run GUARD_STARTED .. GUARD_FINISHED (%d records)", len(recs))
	}
	first, last := recs[0], recs[len(recs)-1]
	if first.at.Before(want.NotBefore) {
		return missing("stale: GUARD_STARTED at %s is before this run's start %s", first.At, want.NotBefore.Format(time.RFC3339Nano))
	}
	if last.at.After(want.Now) {
		return missing("GUARD_FINISHED at %s is in the future of %s", last.At, want.Now.Format(time.RFC3339Nano))
	}
	if want.Now.Sub(last.at) > want.MaxAge {
		return missing("stale: GUARD_FINISHED at %s is older than %s", last.At, want.MaxAge)
	}
	var st started
	if err := json.Unmarshal(first.Data, &st); err != nil {
		return missing("GUARD_STARTED data: %v", err)
	}
	if st.ConfigSHA256 != want.ConfigSHA256 {
		return missing("GUARD_STARTED config_sha256 %q is not this run's config %s", st.ConfigSHA256, want.ConfigSHA256)
	}
	if st.IntervalS == nil || *st.IntervalS != LiveIntervalS || st.Consecutive == nil || *st.Consecutive != LiveConsecutive {
		return missing("guard policy is not the live 15 s x 2 consecutive")
	}
	if bad := checkThresholds(st.Thresholds); len(bad) > 0 {
		return missing("guard ran with non-pinned thresholds: %s", strings.Join(bad, "; "))
	}
	var res result
	if err := strictUnmarshal(f.Result, &res); err != nil {
		return missing("GUARD-RESULT.json: %v", err)
	}
	if res.Schema != ResultSchema || res.Step != want.Step || res.Namespace != want.Namespace || res.CleanupVerified == nil {
		return missing("GUARD-RESULT schema/step/namespace/cleanup_verified mismatch (%q %q %q)", res.Schema, res.Step, res.Namespace)
	}
	// GUARD_FINISHED.data must equal the result minus its schema; the result's
	// ledger head is the hash of the line before GUARD_FINISHED.
	var resMap map[string]json.RawMessage
	_ = json.Unmarshal(f.Result, &resMap)
	delete(resMap, "schema")
	resNoSchema, _ := json.Marshal(resMap)
	if !canonEqual(resNoSchema, last.Data) {
		return missing("GUARD_FINISHED data does not match GUARD-RESULT.json")
	}
	if res.LedgerHead != *last.PreviousSHA256 {
		return missing("GUARD-RESULT ledger_head_sha256 %s is not the chain head before GUARD_FINISHED %s", res.LedgerHead, *last.PreviousSHA256)
	}
	v := Verdict{Outcome: res.Outcome, CleanupVerified: *res.CleanupVerified, LedgerHead: head}
	decided := 0
	var lastTick *record
	for i := range recs {
		switch recs[i].Stage {
		case "ABORT_DECIDED":
			decided++
		case "TICK":
			if decided == 0 {
				lastTick = &recs[i]
			}
		}
	}
	switch res.Outcome {
	case OutcomeExited:
		if decided != 0 || f.Abort != nil || len(res.Breaches) != 0 {
			return missing("EXPERIMENT_EXITED but the evidence records an abort (decided=%d abort.json=%t breaches=%d)", decided, f.Abort != nil, len(res.Breaches))
		}
	case OutcomeAborted, OutcomeGuardError:
		if decided != 1 || f.Abort == nil {
			return missing("%s needs exactly one ABORT_DECIDED and ABORT.json (decided=%d abort.json=%t)", res.Outcome, decided, f.Abort != nil)
		}
		var ab abortDoc
		if err := strictUnmarshal(f.Abort, &ab); err != nil {
			return missing("ABORT.json: %v", err)
		}
		if ab.Schema != AbortSchema || ab.Step != want.Step {
			return missing("ABORT.json schema/step mismatch")
		}
		abJSON, _ := json.Marshal(ab.Breaches)
		if res.Outcome == OutcomeGuardError {
			v.RuleID = RuleVerdictMissing
			v.Reasons = append(v.Reasons, fmt.Sprintf("the guard itself failed and aborted the experiment (%s): no trustworthy verdict", abJSON))

			return v
		}
		resJSON, _ := json.Marshal(res.Breaches)
		if len(res.Breaches) == 0 || !canonEqual(abJSON, resJSON) {
			return missing("ABORTED breaches are empty or differ between GUARD-RESULT and ABORT.json")
		}
		if ab.Policy.IntervalS != LiveIntervalS || ab.Policy.Consecutive != LiveConsecutive {
			return missing("ABORT.json policy is not the live 15 s x 2")
		}
		// Every fired check must have reached the consecutive streak on the
		// last TICK before the decision (guard main(): fired = streak >= consecutive).
		var tick struct {
			Streak map[string]int `json:"streak"`
		}
		if lastTick == nil || json.Unmarshal(lastTick.Data, &tick) != nil {
			return missing("ABORTED without a TICK before ABORT_DECIDED")
		}
		names := make([]string, 0, len(res.Breaches))
		for k := range res.Breaches {
			names = append(names, k)
		}
		sort.Strings(names)
		for _, k := range names {
			if tick.Streak[k] < LiveConsecutive {
				return missing("breach %s fired with streak %d < %d on the last TICK", k, tick.Streak[k], LiveConsecutive)
			}
			kind, ok := breachKind[k]
			if !ok {
				kind = "unknown"
			}
			v.Breaches = append(v.Breaches, Breach{Check: k, Kind: kind, Detail: res.Breaches[k]})
		}
		v.RuleID = RuleCeilingBreach
		v.Reasons = append(v.Reasons, fmt.Sprintf("guard v5 aborted the experiment on %s", strings.Join(names, ",")))
	default:
		return missing("unknown guard outcome %q", res.Outcome)
	}
	if !v.CleanupVerified {
		v.RuleID = RuleCeilingBreach
		v.Breaches = append(v.Breaches, Breach{Check: "cleanup_verified", Kind: "cleanup", Detail: json.RawMessage("false")})
		v.Reasons = append(v.Reasons, "the guard could not verify that the planned namespace is gone (A1 must also fire H08/H09 from its own observation)")
	}

	return v
}
