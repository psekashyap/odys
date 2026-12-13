package quiescence

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// Contract v3 non-retroactivity replay. TestC13SealedE2Replay re-evaluates the sealed
// earlier (v1/v2) LR E2 stages named by Q01_C13_CASES (comma-separated case
// directories under Q01_C13_ROOTS) with THIS tree's code under each stage's
// OWN pinned record (v1 or v2, chosen by the sealed verdict's
// tolerances_sha256 among the records in Q01_C13_APPROVED), and requires the
// verdict to be byte-identical to the sealed Q01-VERDICT.json. Every input is
// read from the sealed case root itself, never from the verdict:
//
//   - the slot: the ledger's GATE_A_QUIESCENCE record carrying the verdict
//     sha (its sequence names evaluator-private/P<seq>/q01/Q01-VERDICT.json
//     and episodes/P<seq>);
//   - episode id and seed: the slot's SLOT_SELECTED record;
//   - actuator and target service / slot: its GATE_A_STARTED binding;
//   - the Gate-A end: the at of its GATE_A_VERDICT record (as the production runner reads it);
//   - campaign: PRODUCTION_INIT campaign_id; cluster: D9-ROOT-BINDING.json;
//   - queues declared: the sealed materialized world's world.json declares
//     queues, the same field production.WorldDeclaresQueues reads from the
//     regenerated world (a wrong derivation could only break byte-identity,
//     never fake it).
//
// With Q01_C13_V3_RECORD (an UNSIGNED v3 template) it ALSO evaluates each
// stage under that template completed in memory for analysis (human fields
// filled with a non-signature marker, campaign/cluster bound to the stage).
// That result is NON-BINDING analysis, never a verdict: no sealed verdict is
// re-judged, and nothing is written into a case root. With Q01_C13_OUT the
// table is also written there as JSON. Skipped without Q01_C13_ROOTS.
func TestC13SealedE2Replay(t *testing.T) {
	roots, approved, cases := os.Getenv("Q01_C13_ROOTS"), os.Getenv("Q01_C13_APPROVED"), os.Getenv("Q01_C13_CASES")
	if roots == "" || approved == "" || cases == "" {
		t.Skip("Q01_C13_ROOTS / Q01_C13_APPROVED / Q01_C13_CASES not set")
	}
	records := map[string]Tolerances{}
	for _, p := range []string{filepath.Join(approved, "Q01-TOLERANCES.json"), filepath.Join(approved, "C12", "Q01-V2-TOLERANCES.json")} {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		tol, err := ParseTolerances(raw)
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		records[sha256Hex(raw)] = tol
	}
	var v3tmpl *Tolerances
	if p := os.Getenv("Q01_C13_V3_RECORD"); p != "" {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		var x Tolerances
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&x); err != nil {
			t.Fatal(err)
		}
		if err := x.Validate(); err == nil {
			t.Fatal("the v3 template validated as it stands: it must be UNSIGNED")
		}
		v3tmpl = &x
	}
	type row struct {
		Case              string                        `json:"case"`
		Slot              string                        `json:"slot"`
		Actuator          string                        `json:"actuator"`
		Contract          string                        `json:"sealed_contract"`
		SealedOutcome     string                        `json:"sealed_outcome"`
		SealedSHA256      string                        `json:"sealed_verdict_sha256"`
		ReplaySHA256      string                        `json:"replay_verdict_sha256"`
		ByteIdentical     bool                          `json:"byte_identical"`
		V3Outcome         string                        `json:"v3_analysis_outcome,omitempty"`
		V3NotPass         []string                      `json:"v3_analysis_not_pass,omitempty"`
		V3ExceptionMarker []string                      `json:"v3_analysis_exception_markers,omitempty"`
		V3Values          map[string]map[string]float64 `json:"v3_analysis_values,omitempty"`
	}
	var table []row
	for _, c := range strings.Split(cases, ",") {
		dir := filepath.Join(roots, c)
		in, verdictPath, err := replayInput(dir)
		if err != nil {
			t.Fatalf("%s: %v", c, err)
		}
		sealed, err := os.ReadFile(verdictPath)
		if err != nil {
			t.Fatal(err)
		}
		var sv Verdict
		if err := json.Unmarshal(sealed, &sv); err != nil {
			t.Fatal(err)
		}
		tol, ok := records[sv.TolerancesSHA256]
		if !ok {
			t.Fatalf("%s: the sealed verdict's record %s is not an approved record", c, sv.TolerancesSHA256)
		}
		in.Tolerances, in.TolerancesSHA256 = tol, sv.TolerancesSHA256
		v := Evaluate(in)
		got, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, '\n')
		r := row{Case: c, Slot: filepath.Base(filepath.Dir(filepath.Dir(verdictPath))), Actuator: in.ActuatorID, Contract: sv.Contract,
			SealedOutcome: sv.Outcome, SealedSHA256: sha256Hex(sealed), ReplaySHA256: sha256Hex(got), ByteIdentical: bytes.Equal(got, sealed)}
		if !r.ByteIdentical {
			t.Errorf("%s: the replay under its own %s record is not byte-identical to the sealed verdict:\n%s", c, sv.Contract, got)
		}
		if v3tmpl != nil {
			x := analysisRecord(*v3tmpl, in)
			a := Evaluate(Input{StageDir: in.StageDir, GateAEnd: in.GateAEnd, EpisodeID: in.EpisodeID, Seed: in.Seed, ActuatorID: in.ActuatorID,
				TargetService: in.TargetService, TargetSlot: in.TargetSlot, QueuesDeclared: in.QueuesDeclared, CampaignID: in.CampaignID,
				ClusterUID: in.ClusterUID, Tolerances: x, TolerancesSHA256: "ANALYSIS-ONLY"})
			r.V3Outcome = a.Outcome
			for _, ch := range a.Checks {
				if ch.Status != StatusPass {
					d := ch.Detail
					if len(d) > 400 {
						d = d[:400] + "..."
					}
					r.V3NotPass = append(r.V3NotPass, fmt.Sprintf("%s %s: %s", ch.ID, ch.Status, d))
				}
				if strings.HasPrefix(ch.Detail, "ANCHORED_RECOVERY_EXCEPTION") || strings.HasPrefix(ch.Detail, "QUEUE_DRAIN") {
					r.V3ExceptionMarker = append(r.V3ExceptionMarker, ch.ID)
				}
				if ch.ID == "Q01-QUEUE-DRAIN" && ch.Status == StatusPass {
					r.V3ExceptionMarker = append(r.V3ExceptionMarker, ch.ID)
				}
				switch ch.ID {
				case "Q01-RECOVERY", "Q01-QUEUE-DRAIN", "Q01-POST-RECOVERY", "Q01-FAMILY-RECOVERY":
					if len(ch.Values) > 0 {
						if r.V3Values == nil {
							r.V3Values = map[string]map[string]float64{}
						}
						r.V3Values[ch.ID] = ch.Values
					}
				}
			}
			if sv.Outcome == OutcomePass && a.Outcome != OutcomePass {
				t.Errorf("%s: a sealed v2 PASS is not a PASS under the v3 template: %v", c, r.V3NotPass)
			}
		}
		t.Logf("%s %s %s sealed %s %s replay byte-identical=%t v3-analysis=%s %v", c, r.Slot, r.Actuator, sv.Contract, sv.Outcome, r.ByteIdentical, r.V3Outcome, r.V3NotPass)
		table = append(table, r)
	}
	if out := os.Getenv("Q01_C13_OUT"); out != "" {
		raw, _ := json.MarshalIndent(map[string]any{"schema": "day9.c13.q01-replay.v1", "binding": "NON-BINDING for the v3 analysis columns; the byte_identical column is the non-retroactivity proof",
			"rows": table}, "", " ")
		if err := os.WriteFile(filepath.Join(out, "REPLAY-TABLE.json"), append(raw, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// analysisRecord completes the UNSIGNED v3 template in memory for analysis
// only: never a signature, never written.
func analysisRecord(tmpl Tolerances, in Input) Tolerances {
	x := tmpl
	x.Status, x.PreregisteredBy, x.PreregisteredAt = StatusPreregistered, "Retrospective analysis (not a signature)", "2026-10-24T00:00:00Z"
	x.CampaignID, x.ClusterUID = in.CampaignID, in.ClusterUID

	return x
}

func sha256Hex(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

// replayInput derives a sealed case's Q01 input from its own ledger, root
// binding and stage (see TestC13SealedE2Replay).
func replayInput(dir string) (Input, string, error) {
	type entry struct {
		Kind     string          `json:"kind"`
		At       time.Time       `json:"at"`
		Sequence int64           `json:"sequence"`
		Record   json.RawMessage `json:"record"`
	}
	ledgers, _ := filepath.Glob(filepath.Join(dir, "ledger", "*.jsonl"))
	sort.Strings(ledgers)
	var es []entry
	for _, p := range ledgers {
		f, err := os.Open(p)
		if err != nil {
			return Input{}, "", err
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 1<<20), 1<<26)
		for sc.Scan() {
			var e entry
			if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
				f.Close()
				return Input{}, "", err
			}
			es = append(es, e)
		}
		f.Close()
	}
	var in Input
	var seq int64 = -1
	for _, e := range es {
		switch e.Kind {
		case "PRODUCTION_INIT":
			var r struct {
				CampaignID string `json:"campaign_id"`
			}
			_ = json.Unmarshal(e.Record, &r)
			in.CampaignID = r.CampaignID
		case "GATE_A_QUIESCENCE":
			var r struct {
				VerdictSHA256 string `json:"verdict_sha256"`
			}
			_ = json.Unmarshal(e.Record, &r)
			if r.VerdictSHA256 != "" {
				if seq >= 0 && seq != e.Sequence {
					return Input{}, "", fmt.Errorf("more than one Q01-judged slot")
				}
				seq = e.Sequence
			}
		}
	}
	if seq < 0 {
		return Input{}, "", fmt.Errorf("no Q01-judged slot in the ledger")
	}
	for _, e := range es {
		if e.Sequence != seq {
			continue
		}
		switch e.Kind {
		case "SLOT_SELECTED":
			var r struct {
				EpisodeID string `json:"episode_id"`
				Seed      int64  `json:"seed"`
			}
			_ = json.Unmarshal(e.Record, &r)
			in.EpisodeID, in.Seed = r.EpisodeID, r.Seed
		case "GATE_A_STARTED":
			var r struct {
				Binding struct {
					ActuatorID string
					Target     struct{ Service, Slot string }
				} `json:"binding"`
			}
			_ = json.Unmarshal(e.Record, &r)
			in.ActuatorID, in.TargetService, in.TargetSlot = r.Binding.ActuatorID, r.Binding.Target.Service, r.Binding.Target.Slot
		case "GATE_A_VERDICT":
			in.GateAEnd = e.At
		}
	}
	var rb struct {
		ClusterUID string `json:"cluster_uid"`
	}
	if err := readJSON(filepath.Join(dir, "D9-ROOT-BINDING.json"), &rb); err != nil {
		return Input{}, "", err
	}
	in.ClusterUID = rb.ClusterUID
	slot := fmt.Sprintf("P%06d", seq)
	in.StageDir = filepath.Join(dir, "episodes", slot)
	worlds, _ := filepath.Glob(filepath.Join(in.StageDir, "run", "world-artifacts", "worlds", "*.json"))
	if len(worlds) != 1 {
		return Input{}, "", fmt.Errorf("%d materialized worlds", len(worlds))
	}
	var w struct {
		WorldFiles map[string][]byte `json:"WorldFiles"` // base64 file bytes
	}
	if err := readJSON(worlds[0], &w); err != nil {
		return Input{}, "", err
	}
	var world struct {
		Queues []json.RawMessage `json:"queues"`
	}
	if err := json.Unmarshal(w.WorldFiles["world.json"], &world); err != nil {
		return Input{}, "", fmt.Errorf("sealed world.json: %w", err)
	}
	in.QueuesDeclared = len(world.Queues) > 0
	if in.EpisodeID == "" || in.ActuatorID == "" || in.GateAEnd.IsZero() || in.CampaignID == "" || in.ClusterUID == "" {
		return Input{}, "", fmt.Errorf("incomplete sealed input %+v", in)
	}

	return in, filepath.Join(dir, "evaluator-private", slot, "q01", "Q01-VERDICT.json"), nil
}
