package science

import (
	"bytes"
	"encoding/json"
	"reflect"
	"sort"
	"time"
)

// Guard ledger schemas (day8eng/c4-commander guard; factory/guardbridge).
const (
	GuardLedgerSchema = "day8-live02.guard-ledger.v1"
	GuardResultSchema = "day8-live02.guard-result.v1"
)

// GuardRecord is one hash-chained ledger line.
type GuardRecord struct {
	At             string          `json:"at"`
	Data           json.RawMessage `json:"data"`
	PreviousSHA256 *string         `json:"previous_sha256"`
	Schema         string          `json:"schema"`
	Seq            *int64          `json:"seq"`
	Stage          string          `json:"stage"`
	Step           string          `json:"step"`
}

// GuardResult mirrors GUARD-RESULT.json.
type GuardResult struct {
	Schema           string          `json:"schema"`
	Step             string          `json:"step"`
	Namespace        string          `json:"namespace"`
	Outcome          string          `json:"outcome"`
	Breaches         json.RawMessage `json:"breaches,omitempty"`
	ExperimentStop   string          `json:"experiment_stop,omitempty"`
	CleanupVerified  bool            `json:"cleanup_verified"`
	LedgerHeadSHA256 string          `json:"ledger_head_sha256"`
}

// GuardTick is a TICK row projected for display: the observed host and
// workload headroom values and the checks breaching at that tick.
type GuardTick struct {
	At        time.Time          `json:"at"`
	Phase     string             `json:"phase"`
	Observed  map[string]float64 `json:"observed"`
	Breaching []string           `json:"breaching"`
}

// Guard is a verified guard ledger with its result.
type Guard struct {
	Step         string      `json:"step"`
	Namespace    string      `json:"namespace"`
	Outcome      string      `json:"outcome"`
	Cleanup      bool        `json:"cleanup_verified"`
	LedgerHead   string      `json:"ledger_head_sha256"`
	Records      int         `json:"records"`
	Stages       []string    `json:"stages"`
	Ticks        []GuardTick `json:"ticks"`
	LedgerSHA256 string      `json:"ledger_sha256"`
	ResultSHA256 string      `json:"result_sha256"`
}

// VerifyGuard mirrors guardbridge.parseLedger (the chain over raw line
// bytes, contiguous seq, one step, non-decreasing time) and binds
// GUARD-RESULT to the GUARD_FINISHED record. A broken chain is refused with
// E_GUARD_CHAIN_BROKEN.
func VerifyGuard(ledger, result []byte) (Guard, error) {
	broken := func(format string, args ...any) (Guard, error) {
		return Guard{}, refuse("guard", EGuardChainBroken, format, args...)
	}
	var res GuardResult
	if err := strict("guard-result", result, &res); err != nil {
		return Guard{}, err
	}
	if res.Schema != GuardResultSchema {
		return Guard{}, refuse("guard-result", EUnsupportedSchema, "schema %q", res.Schema)
	}
	if len(ledger) == 0 || ledger[len(ledger)-1] != '\n' {
		return broken("ledger is empty or does not end with a newline")
	}
	var recs []GuardRecord
	var last time.Time
	prev := ""
	for _, line := range bytes.SplitAfter(ledger, []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		var r GuardRecord
		if err := strict("guard-ledger", line, &r); err != nil {
			return broken("record %d: %v", len(recs)+1, err)
		}
		if r.Seq == nil || r.PreviousSHA256 == nil || r.Data == nil || r.Stage == "" || r.At == "" {
			return broken("record %d: missing field", len(recs)+1)
		}
		if r.Schema != GuardLedgerSchema {
			return Guard{}, refuse("guard-ledger", EUnsupportedSchema, "schema %q", r.Schema)
		}
		if *r.Seq != int64(len(recs)+1) {
			return broken("record %d has seq %d", len(recs)+1, *r.Seq)
		}
		if *r.PreviousSHA256 != prev {
			return broken("record %d previous_sha256 %q, chain wants %q", *r.Seq, *r.PreviousSHA256, prev)
		}
		if r.Step != res.Step {
			return broken("record %d belongs to step %q", *r.Seq, r.Step)
		}
		at, err := time.Parse(time.RFC3339Nano, r.At)
		if err != nil || (len(recs) > 0 && at.Before(last)) {
			return broken("record %d time", *r.Seq)
		}
		last = at
		recs = append(recs, r)
		prev = SHA256Hex(line)
	}
	if len(recs) < 2 || recs[0].Stage != "GUARD_STARTED" || recs[len(recs)-1].Stage != "GUARD_FINISHED" {
		return broken("ledger must run from GUARD_STARTED to GUARD_FINISHED")
	}
	fin := recs[len(recs)-1]
	if res.LedgerHeadSHA256 != *fin.PreviousSHA256 {
		return broken("GUARD-RESULT ledger head does not match the chain")
	}
	// GUARD_FINISHED.data is GUARD-RESULT without its schema
	var finData, resData map[string]any
	if json.Unmarshal(fin.Data, &finData) != nil || json.Unmarshal(result, &resData) != nil {
		return broken("GUARD_FINISHED data")
	}
	delete(resData, "schema")
	if !reflect.DeepEqual(finData, resData) {
		return broken("GUARD-RESULT differs from the GUARD_FINISHED record")
	}

	g := Guard{Step: res.Step, Namespace: res.Namespace, Outcome: res.Outcome, Cleanup: res.CleanupVerified, LedgerHead: res.LedgerHeadSHA256,
		Records: len(recs), Stages: []string{}, Ticks: []GuardTick{}, LedgerSHA256: SHA256Hex(ledger), ResultSHA256: SHA256Hex(result)}
	seen := map[string]bool{}
	for _, r := range recs {
		if !seen[r.Stage] {
			seen[r.Stage] = true
			g.Stages = append(g.Stages, r.Stage)
		}
		if r.Stage != "TICK" {
			continue
		}
		var d struct {
			Phase     string                     `json:"phase"`
			Observed  map[string]json.RawMessage `json:"observed"`
			Breaching map[string]json.RawMessage `json:"breaching"`
		}
		if json.Unmarshal(r.Data, &d) != nil {
			return broken("TICK %d data", *r.Seq)
		}
		at, _ := time.Parse(time.RFC3339Nano, r.At)
		t := GuardTick{At: at.UTC(), Phase: d.Phase, Observed: map[string]float64{}, Breaching: []string{}}
		flatten(t.Observed, "", d.Observed)
		for k := range d.Breaching {
			t.Breaching = append(t.Breaching, k)
		}
		sort.Strings(t.Breaching)
		g.Ticks = append(g.Ticks, t)
	}

	return g, nil
}

// flatten keeps the numeric observations (nested objects as a.b keys).
func flatten(out map[string]float64, prefix string, m map[string]json.RawMessage) {
	for k, raw := range m {
		var f float64
		if json.Unmarshal(raw, &f) == nil {
			out[prefix+k] = f

			continue
		}
		var sub map[string]json.RawMessage
		if json.Unmarshal(raw, &sub) == nil {
			flatten(out, prefix+k+".", sub)
		}
	}
}
