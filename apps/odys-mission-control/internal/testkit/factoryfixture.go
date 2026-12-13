package testkit

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/archive"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/factoryeval"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/odysrec"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/synth"
)

// A LABELLED SYNTHETIC Factory V2 episode source in the FACTORY_V2_EPISODE
// layout, for exporter and server tests. It is built from the
// synthetic Day 9 generator's FAULTED slot (its CP6 archive, world, journal
// and guard ledger), a lifecycle record and event chain stamped as the
// Factory stamps them, an evidence pack and the SYNTHETIC contract-revision
// 2 ODYS records of internal/odysrec/testdata. Every evaluator source
// carries a planted canary. It carries every synthetic signature
// (ODYS-SYNTHETIC-SOURCE.json, odys-synth authorization, odys-synthetic
// plan, campaign and experiment ids, generator odys-synth): an export of
// it is always SYNTHETIC_TEST. Nothing here is evidence.

// Factory fixture canaries: each lives in exactly one evaluator source.
const (
	FactoryCanaryScenario = "CANARY-SCENARIO-Q7X9"
	FactoryCanaryFamily   = "F9Z"
	FactoryCanaryActuator = "CANARY-ACTUATOR-K2P8"
	FactoryCanaryCompound = "CANARY-COMPOUND-M4R2"
	FactoryCanaryEvalNote = "CANARY-EVALUATION-W3T6"
)

// FactoryCanaries are the planted evaluator tokens, plus the sealed fault
// parameter names, which the synthetic truth carries.
func FactoryCanaries() []string {
	return []string{FactoryCanaryScenario, FactoryCanaryActuator, FactoryCanaryCompound, FactoryCanaryEvalNote, "added_latency_ms", "error_permille"}
}

// FactorySource locates a written fixture source.
type FactorySource struct {
	Root, Factory, ODYS, Pack string
	EpisodeID                 string
	ViewSHA256                string
	// View5sSHA256 is the dual-cadence fixture's BRAIN_5S view ("" without)
	View5sSHA256 string
}

// FactoryPlant edits the fixture before it is sealed (canary placement for
// the leak tests). view may be edited in place; records maps an odys:
// relative path to its JSON bytes and is resealed after the edit.
type FactoryPlant struct {
	View    func(v *brainplane.ArenaView)
	Records func(records map[string][]byte)
	// Dual makes the fixture dual-cadence (dualfixture.go)
	Dual *DualPlant
	// SeqEval edits the independent evaluator's sequence evaluation before it is stamped
	// (src carries the view digests, ds is the dataset record's sha256)
	SeqEval func(se map[string]any, src FactorySource, ds string)
	// PostSealV2, when set, writes eval-seq/POST-SEAL-LEAKAGE.v2.json: a
	// LEAK-VERDICT-V2 verdict (ok:true, status PASS) bound to the stamped
	// sequence evaluation, its view binding (the 15 s view for v1) and
	// truth, with its governance coverage (A2) VERIFIED and bound to the
	// governance sequence governance-seq/SEQUENCE-GOVERNANCE.json the
	// fixture then also writes; the hook may edit it before it is stamped
	PostSealV2 func(v map[string]any)
}

// WriteFactoryFixture writes the fixture under dir (which must not exist).
func WriteFactoryFixture(t testing.TB, dir string, plant FactoryPlant) FactorySource {
	t.Helper()
	src, err := BuildFactoryFixture(dir, plant)
	if err != nil {
		t.Fatal(err)
	}

	return src
}

// fixtureErr carries a builder failure out of the nested helpers.
type fixtureErr struct{ err error }

// BuildFactoryFixture is WriteFactoryFixture for programs (testsrc/gen).
func BuildFactoryFixture(dir string, plant FactoryPlant) (src FactorySource, err error) {
	defer func() {
		if r := recover(); r != nil {
			fe, ok := r.(fixtureErr)
			if !ok {
				panic(r)
			}
			err = fe.err
		}
	}()
	scratch, err := os.MkdirTemp("", "odys-factory-fixture-scratch-")
	if err != nil {
		return src, err
	}
	defer os.RemoveAll(scratch)
	src = buildFactoryFixture(dir, scratch, plant)

	return src, nil
}

func must(err error) {
	if err != nil {
		panic(fixtureErr{err})
	}
}

func fatalf(format string, args ...any) { panic(fixtureErr{fmt.Errorf(format, args...)}) }

func buildFactoryFixture(dir, scratch string, plant FactoryPlant) FactorySource {
	ev, err := synth.WriteEvidence(filepath.Join(scratch, "ev"), synth.Default)
	must(err)
	// the FAULTED slot
	var slot, ep string
	var v *archive.Verified
	for i, id := range ev.ArenaIDs {
		s := fmt.Sprintf("P%06d", i+1)
		store, err := os.OpenRoot(filepath.Join(ev.CaseRoot, "episodes", s, "run", "archive"))
		must(err)
		x, err := archive.Open(store, id, archive.Options{})
		store.Close()
		must(err)
		if x.Truth.Arm == "FAULTED" {
			slot, ep, v = s, id, x
		}
	}
	if v == nil {
		fatalf("synthetic evidence has no FAULTED slot")
	}
	stage := filepath.Join(ev.CaseRoot, "episodes", slot)
	src := FactorySource{Root: dir, Factory: filepath.Join(dir, "factory"), ODYS: filepath.Join(dir, "odys"), Pack: filepath.Join(dir, "pack"), EpisodeID: ep}
	write := func(p string, b []byte) {
		must(os.MkdirAll(filepath.Dir(p), 0o755))
		must(os.WriteFile(p, b, 0o644))
	}
	jsonOut := func(x any) []byte {
		b, err := json.MarshalIndent(x, "", " ")
		must(err)
		return append(b, '\n')
	}
	write(filepath.Join(dir, "ODYS-EVIDENCE-ROOT.json"), jsonOut(map[string]string{"schema": "odys.evidence-root.v1",
		"authorized_by": synth.SyntheticGenerator + " (labelled synthetic Factory V2 test fixture)",
		"statement": "Isolated synthetic FACTORY_V2_EPISODE source for exporter tests; contains no evidence.", "copy_of": "(synthetic)"}))
	marker := jsonOut(map[string]string{"schema": "odys.synthetic-source.v1", "generator": synth.SyntheticGenerator,
		"statement": "SYNTHETIC TEST FIXTURE (Factory V2 episode layout). Not evidence; exports of it are always SYNTHETIC_TEST."})
	write(filepath.Join(src.Factory, synth.SyntheticMarker), marker)

	// 1. archive (the BrainView may carry a planted canary)
	view := v.BrainView
	if plant.View != nil {
		plant.View(&view)
	}
	runDir := filepath.Join(src.Factory, "run", "state", "run")
	ae := archive.Episode{ID: ep, History: []string{"PLANNED", "TRUTH_SEALED", "OBSERVING", "ARCHIVED"}, Truth: v.Truth, Outcome: v.Outcome, BrainView: view}
	var view5Bytes []byte
	if d := plant.Dual; d != nil && d.archived() {
		v5 := Make5sView(view)
		b, err := brainplane.MarshalArenaViewShape(v5, brainplane.ShapeRC5S)
		must(err)
		if _, err := brainplane.DecodeArenaViewShape(b, brainplane.ShapeRC5S); err != nil {
			fatalf("fixture 5 s view: %v", err)
		}
		view5Bytes = b
		if !d.OmitView {
			ae.BrainView5s = &v5
		}
		if !d.OmitRecord {
			ae.Observations = map[string][]byte{"observation/brain-metrics-5s.json": raw5sRecord()}
		}
	}
	archSHA, err := archive.WriteEpisode(filepath.Join(runDir, "archive"), ae)
	must(err)
	viewBytes, err := brainplane.MarshalArenaView(view)
	must(err)
	src.ViewSHA256 = hexSHA(viewBytes)
	if view5Bytes != nil {
		src.View5sSHA256 = hexSHA(view5Bytes)
	}

	// 2. the run records of the synthetic stage, in the Factory layout
	copyFile := func(from, to string) []byte {
		b, err := os.ReadFile(from)
		must(err)
		write(to, b)
		return b
	}
	worlds, _ := filepath.Glob(filepath.Join(stage, "run", "world-artifacts", "worlds", "materialized-*.json"))
	if len(worlds) != 1 {
		fatalf("synthetic world artifact")
	}
	copyFile(worlds[0], filepath.Join(runDir, "world-artifacts", "worlds", filepath.Base(worlds[0])))
	journals, _ := filepath.Glob(filepath.Join(stage, "run", "journal", ep, "*.json"))
	for _, j := range journals {
		copyFile(j, filepath.Join(runDir, "journal", ep, filepath.Base(j)))
	}
	copyFile(filepath.Join(stage, "state", "GUARD-LEDGER.jsonl"), filepath.Join(src.Factory, "run", "state", "GUARD-LEDGER.jsonl"))
	copyFile(filepath.Join(stage, "state", "GUARD-RESULT.json"), filepath.Join(src.Factory, "run", "state", "GUARD-RESULT.json"))
	dsRaw, err := os.ReadFile(filepath.Join(stage, "run", "dataset", ep+".json"))
	must(err)
	var ds factoryeval.Dataset72427b7
	must(json.Unmarshal(dsRaw, &ds))
	ds.ArchiveSHA256, ds.BrainViewSHA256 = archSHA, src.ViewSHA256
	if d := plant.Dual; d != nil {
		ds.BrainView5sStatus = d.status()
		if d.status() == "ARCHIVED" {
			ds.BrainView5sSHA256 = src.View5sSHA256
		}
	}
	rem := map[string]any{"factory_auto_remediation": false, "faults": []any{}}
	for _, f := range v.Truth.Faults {
		rem["faults"] = append(rem["faults"].([]any), map[string]any{"fault_id": f.FaultID,
			"decision": map[string]any{"actuator_id": FactoryCanaryActuator, "action": "none", "execute": false, "reason": "MODE_DISABLED_BRAIN_VALIDATION"}})
	}
	ds.Remediation, _ = json.Marshal(rem)
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	must(enc.Encode(ds))
	dsBytes := buf.Bytes()
	write(filepath.Join(runDir, "dataset", ep+".json"), dsBytes)
	if _, err := factoryeval.DecodeDataset(dsBytes); err != nil {
		fatalf("fixture dataset: %v", err)
	}

	// 3. the stage seal over every run record
	stateDir := filepath.Join(src.Factory, "run", "state")
	var sums []string
	must(filepath.WalkDir(stateDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(stateDir, p)
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		sums = append(sums, hexSHA(b)+"  "+filepath.ToSlash(rel))
		return nil
	}))
	sort.Slice(sums, func(i, j int) bool { return sums[i][66:] < sums[j][66:] })
	sumsBytes := []byte(strings.Join(sums, "\n") + "\n")
	write(filepath.Join(stateDir, "SHA256SUMS"), sumsBytes)
	runDirSHA := hexSHA(sumsBytes)

	// 4. lifecycle record and event chain (common.stamp / sha256_obj)
	ws := ds.WindowStart
	events := []map[string]any{}
	seq, prev := 0, strings.Repeat("0", 64)
	add := func(at time.Time, kind string, kv ...string) {
		seq++
		e := map[string]any{"at": at.UTC().Format(time.RFC3339), "kind": kind, "seq": seq, "prev": prev}
		for i := 0; i+1 < len(kv); i += 2 {
			e[kv[i]] = kv[i+1]
		}
		e["sha256"] = stamp(e, "sha256")
		prev = e["sha256"].(string)
		events = append(events, e)
	}
	add(ws.Add(-3*time.Minute), "RUN_START")
	for i, ph := range []string{"DISCOVERY", "ADMISSION", "BASELINE", "FAULT_INJECTION", "OBSERVATION", "RECOVERY_EVALUATION", "CLEANUP"} {
		at := ws.Add(time.Duration(i) * time.Minute)
		add(at, "PHASE_ENTER", "phase", ph)
		add(at.Add(30*time.Second), "PHASE_EXIT", "phase", ph, "status", "OK")
	}
	head, count := prev, seq
	add(ws.Add(10*time.Minute), "RUN_END", "outcome", "COMPLETE")
	var evLines bytes.Buffer
	for _, e := range events {
		b, _ := json.Marshal(e)
		evLines.Write(b)
		evLines.WriteByte('\n')
	}
	write(filepath.Join(src.Factory, "lifecycle", "EVENTS.jsonl"), evLines.Bytes())
	target := v.Truth.Faults[0].Target.Service
	lc := map[string]any{"schema": factoryeval.LifecycleSchema, "experiment_id": "odys-synthetic-experiment-factory-fixture",
		"execution_mode": "FACTORY", "outcome": "COMPLETE", "workflow_status": "COMPLETE", "experiment_success": true, "factory_auto_remediation": false,
		"seed": json.Number(fmt.Sprint(ds.EpisodeSeed)), "spec_sha256": hexSHA([]byte("odys-synthetic spec")),
		"profile":        map[string]any{"profile_id": "synthetic-small", "sha256": hexSHA([]byte("odys-synthetic profile")), "version": 1},
		"events":         map[string]any{"count": count, "head": head, "path": "EVENTS.jsonl"},
		"evidence":       map[string]any{"sealed": map[string]any{"files": len(sums), "sha256": runDirSHA, "status": "OK"}, "verdict_sha256": hexSHA([]byte("odys-synthetic verdict"))},
		"episode_result": map[string]any{"fault_manifestation": "OBSERVED", "reasons": []string{}, "result": "VALID_EPISODE"},
		"cleanup":        map[string]any{"guard_cleanup_verified": true, "namespace_present_now": false, "status": "CLEAN"},
		"remediation":    map[string]any{"mode": false, "result": map[string]any{"reason": "MODE_DISABLED_BRAIN_VALIDATION", "status": "NOT_PERFORMED"}},
		"phases": map[string]any{"ADMISSION": map[string]any{"status": "ADMISSIBLE"}, "BASELINE": map[string]any{"status": "MEASURED"},
			"FAULT_INJECTION": map[string]any{"status": "OK"}, "OBSERVATION": map[string]any{"status": "OK"}, "RECOVERY_EVALUATION": map[string]any{"status": "RECOVERED"},
			"REMEDIATION": map[string]any{"status": "NOT_PERFORMED"}},
		"steps": []any{map[string]any{"family": FactoryCanaryFamily, "step_id": "a", "target": map[string]any{"selector": map[string]any{"name": target}}}},
		"verdict": map[string]any{"baseline": "MEASURED", "episode_id": ep, "execution_validity": "VALID", "failures": []string{}, "fault_manifestation": "OBSERVED",
			"fault_removed": true, "guard_outcome": "EXPERIMENT_EXITED", "injection": "INJECTED", "missing": []string{}, "recovery": "RECOVERED",
			"scientific_qualification": "NOT_CLAIMED", "seal_sha256": runDirSHA, "training_eligibility": "NOT_ASSESSED", "verdict": "VALID_EXECUTION"}}
	lc["content_sha256"] = stamp(lc, "content_sha256")
	lcBytes := jsonOut(lc)
	write(filepath.Join(src.Factory, "lifecycle", "EPISODE.json"), lcBytes)

	// 5. the evidence pack
	write(filepath.Join(src.Pack, "brain", ep+".brainview.json"), viewBytes)
	entry := map[string]any{"brainview_sha256": src.ViewSHA256, "episode_id": ep, "file": ep + ".brainview.json", "leakage_precheck": "PASS",
		"leakage_problems": []string{}}
	if d := plant.Dual; d != nil {
		entry["cadence"], entry["profile"] = "15s", brainplane.ProfileFactory72427B7
		exported := func() map[string]any {
			write(filepath.Join(src.Pack, "brain", ep+".brainview-5s.json"), view5Bytes)
			return map[string]any{"cadence": "5s", "profile": brainplane.ProfileBrain5S, "status": "EXPORTED",
				"file": ep + ".brainview-5s.json", "brainview_5s_sha256": src.View5sSHA256, "bytes": len(view5Bytes),
				"leakage_precheck": "PASS", "record_status": d.status()}
		}
		refused := map[string]any{"cadence": "5s", "profile": brainplane.ProfileBrain5S, "status": "REFUSED",
			"reason": "BRAIN_5S leakage precheck: synthetic fixture refusal", "record_status": d.status()}
		switch {
		case d.Block == "NONE":
		case d.Block == "REFUSED":
			entry["brainview_5s"] = refused
		case d.Block == "REFUSED_NAMED":
			refused["brainview_5s_sha256_named"] = src.View5sSHA256
			entry["brainview_5s"] = refused
		case d.Block == "NOT_NAMED_BY_RECORD":
			entry["brainview_5s"] = map[string]any{"status": "NOT_NAMED_BY_RECORD", "record_status": d.status()}
		case d.Block == "UNKNOWN_STATUS":
			entry["brainview_5s"] = map[string]any{"status": "WITHDRAWN", "record_status": d.status()}
		case d.Block == "FAIL_PRECHECK" && view5Bytes != nil:
			b := exported()
			b["leakage_precheck"] = "FAIL"
			entry["brainview_5s"] = b
		case d.Block == "EXTRA_KEY" && view5Bytes != nil:
			b := exported()
			b["note"] = "unexpected"
			entry["brainview_5s"] = b
		case d.pack() == DualPackNested && view5Bytes != nil:
			entry["brainview_5s"] = exported()
		case d.status() == "ARCHIVED":
			entry["brainview_5s"] = refused
		default:
			entry["brainview_5s"] = map[string]any{"status": "NOT_NAMED_BY_RECORD", "record_status": d.status()}
		}
	}
	write(filepath.Join(src.Pack, "brain", "BRAIN-INDEX.json"), jsonOut(map[string]any{"schema": odysrec.IndexEvidencePack, "data_state": "REPLAY",
		"pack_kind": "SYNTHETIC_FIXTURE", "source": "odys-synth labelled synthetic Factory V2 fixture",
		"episodes": []any{entry}}))
	write(filepath.Join(src.Pack, "evaluator", "SCENARIOS.json"), jsonOut(map[string]any{"schema": factoryeval.ScenariosSchema,
		"private": "EVALUATOR ONLY", "scenarios": []any{map[string]any{"archive_sha256": archSHA, "attempt": 1, "brainview_sha256": src.ViewSHA256,
			"campaign_id": "odys-synthetic-campaign-factory", "campaign_result": "PASS", "compound": map[string]any{"compound_id": FactoryCanaryCompound},
			"episode_id": ep, "families": []string{FactoryCanaryFamily}, "key": strings.ToLower(FactoryCanaryFamily), "run_dir": "(synthetic)",
			"scenario": FactoryCanaryScenario, "seed": json.Number(fmt.Sprint(ds.EpisodeSeed))}}}))
	write(filepath.Join(src.Pack, synth.SyntheticMarker), marker)

	// 6. the ODYS records (SYNTHETIC contract revision 2), resealed
	recs := map[string][]byte{}
	tdir := filepath.Join(ModuleRoot(), "internal", "odysrec", "testdata")
	files, _ := filepath.Glob(filepath.Join(tdir, "records", "synthetic-incident", "*.json"))
	nd, nt := 0, 0
	sort.Strings(files)
	for _, f := range files {
		base := filepath.Base(f)
		b, err := os.ReadFile(f)
		must(err)
		switch {
		case strings.Contains(base, "other-view") || strings.Contains(base, "unbound"):
			continue // refusal fixtures of the odysrec tests
		case strings.HasPrefix(base, "dec-"):
			recs[fmt.Sprintf("brain/d%03d/decision.json", nd)] = b
			nd++
		case strings.HasPrefix(base, "tr-"):
			recs[fmt.Sprintf("brain/d%03d/trace.json", nt)] = b
			nt++
		case strings.HasPrefix(base, "sequence-"):
			recs["brain/sequence.json"] = b
		case strings.HasPrefix(base, "fr-"):
			recs["models/features/"+base] = b
		case strings.HasPrefix(base, "sc-"):
			recs["models/scores/"+base] = b
		}
	}
	govs, _ := filepath.Glob(filepath.Join(tdir, "governance", "synthetic-incident", "*.json"))
	sort.Strings(govs)
	for i, f := range govs {
		b, err := os.ReadFile(f)
		must(err)
		recs[fmt.Sprintf("governance-seq/d%03d/VERDICT.json", i)] = b
	}
	if plant.Records != nil {
		plant.Records(recs)
		resealRecords(recs)
	}
	for rel, b := range recs {
		write(filepath.Join(src.ODYS, filepath.FromSlash(rel)), b)
	}
	write(filepath.Join(src.ODYS, "brain", "run.json"), jsonOut(map[string]any{"schema": "odys-brain.investigate-sidecar",
		"note": "runner sidecar (excluded by classification)"}))
	write(filepath.Join(src.ODYS, synth.SyntheticMarker), marker)

	// 7. the independent evaluator's evaluation of that sequence (evaluator-only), stamped
	var sq struct {
		SequenceID string `json:"sequence_id"`
		EpisodeRef string `json:"episode_ref"`
		DataState  string `json:"data_state"`
		Seal       struct {
			ContentSHA256 string `json:"content_sha256"`
		} `json:"seal"`
	}
	must(json.Unmarshal(recs["brain/sequence.json"], &sq))
	decisions := []any{}
	for i := 0; i < nd; i++ {
		var d struct {
			DecisionID string `json:"decision_id"`
			Seal       struct {
				ContentSHA256 string `json:"content_sha256"`
			} `json:"seal"`
		}
		must(json.Unmarshal(recs[fmt.Sprintf("brain/d%03d/decision.json", i)], &d))
		decisions = append(decisions, map[string]any{"decision_id": d.DecisionID, "content_sha256": d.Seal.ContentSHA256})
	}
	se := map[string]any{"schema": factoryeval.SequenceEvalSchema, "episode_id": ep, "scenario": FactoryCanaryScenario, "data_state": "SYNTHETIC",
		"overall": "PARTIAL", "blinding": "NON_BLIND", "blinding_note": "SYNTHETIC TEST FIXTURE " + FactoryCanaryEvalNote, "sealed_before_truth": true,
		"evaluator_tool_sha256": hexSHA([]byte("odys-synthetic evaluator")), "mission_control": map[string]any{"measures": []any{map[string]any{"name": "detected", "value": 1.0}}},
		"first_decision": map[string]any{"detection": map[string]any{"detected": true, "delay_s": 12.5}}, "future_information": map[string]any{"PASS": nd},
		"leakage_post_seal": map[string]any{"ok": true}, "recovery": map[string]any{"brain_credited_for_recovery": false}, "trajectory": map[string]any{"diagnosis_changes": 0},
		"sequence": map[string]any{"content_sha256": sq.Seal.ContentSHA256, "sequence_id": sq.SequenceID, "n_decisions": nd, "final_reason": "SYNTHETIC"},
		"decisions": decisions,
		"truth": map[string]any{"episode_json_sha256": lc["content_sha256"], "truth_seal": v.TruthSeal,
			"files": []any{map[string]any{"path": "(synthetic)", "sha256": hexSHA(lcBytes)}, map[string]any{"path": "(synthetic)", "sha256": hexSHA(dsBytes)}}}}
	// a dual-cadence fixture whose record archives the 5 s view carries the
	// 5 s evaluation bound to it, as the genuine 5 s chain does (only
	// that verdict covers the 5 s view); DualPlant.SeqEvalV1 keeps v1
	if d := plant.Dual; d != nil && !d.SeqEvalV1 && d.status() == "ARCHIVED" && !d.OmitView && !d.OmitRecord && src.View5sSHA256 != "" {
		se["schema"], se["evaluator_version"] = factoryeval.SequenceEval5sSchema, "DECISION-EVAL-SEQ-5S-1"
		se["view_binding"] = map[string]any{"bound_cadence": "5s", "bound_profile": "BRAIN_5S", "bound_sha256": src.View5sSHA256,
			"scanned_view_sha256": src.View5sSHA256, "grid_step_s": 5, "dataset_record_sha256": hexSHA(dsBytes)}
	}
	if plant.SeqEval != nil {
		plant.SeqEval(se, src, hexSHA(dsBytes))
	}
	se["content_sha256"] = stamp(se, "content_sha256")
	seBytes := jsonOut(se)
	write(filepath.Join(src.ODYS, "eval-seq", "SEQUENCE-EVALUATION.json"), seBytes)
	if plant.PostSealV2 != nil {
		vb := map[string]any{"bound_cadence": "15s", "bound_profile": "FACTORY_72427B7", "bound_sha256": src.ViewSHA256,
			"scanned_view_sha256": src.ViewSHA256, "grid_step_s": 15, "dataset_record_sha256": hexSHA(dsBytes)}
		if b, ok := se["view_binding"].(map[string]any); ok {
			vb = map[string]any{}
			for k, x := range b {
				vb[k] = x
			}
		}
		gs := map[string]any{"schema": factoryeval.GovSequenceSchema, "sequence_id": sq.SequenceID, "ledger_head": hexSHA([]byte("odys-synthetic governance ledger head")),
			"sequence_sha256": sq.Seal.ContentSHA256, "episode_ref": sq.EpisodeRef, "data_state": sq.DataState,
			"note": "SYNTHETIC TEST FIXTURE governance sequence"}
		gs["content_sha256"] = stamp(gs, "content_sha256")
		write(filepath.Join(src.ODYS, "governance-seq", "SEQUENCE-GOVERNANCE.json"), jsonOut(gs))
		pv := map[string]any{"schema": factoryeval.PostSealV2Schema, "rule_version": factoryeval.PostSealV2Rule, "episode_id": ep, "ok": true,
			"status": "PASS", "output_plane": map[string]any{"o2": map[string]any{"coverage": "VERIFIED",
				"binding": map[string]any{"sequence_governance_sha256": gs["content_sha256"], "ledger_head": gs["ledger_head"]}}},
			"evaluation":              map[string]any{"schema": se["schema"], "content_sha256": se["content_sha256"], "file_sha256": hexSHA(seBytes)},
			"sequence_content_sha256": sq.Seal.ContentSHA256, "view_binding": vb,
			"truth": map[string]any{"truth_seal": v.TruthSeal, "episode_json_sha256": lc["content_sha256"]}}
		plant.PostSealV2(pv)
		pv["content_sha256"] = stamp(pv, "content_sha256")
		write(filepath.Join(src.ODYS, "eval-seq", "POST-SEAL-LEAKAGE.v2.json"), jsonOut(pv))
	}
	in := map[string]any{"schema": factoryeval.IntakeSchema, "episode_id": ep, "sequence_id": sq.SequenceID, "sequence_content_sha256": sq.Seal.ContentSHA256,
		"truth_read_before_seal": false, "sealed_at": ws.Add(20 * time.Minute).UTC().Format(time.RFC3339), "data_state": "SYNTHETIC"}
	in["content_sha256"] = stamp(in, "content_sha256")
	write(filepath.Join(src.ODYS, "eval-seq", "INTAKE.json"), jsonOut(in))

	return src
}

func hexSHA(b []byte) string {
	s := sha256.Sum256(b)

	return hex.EncodeToString(s[:])
}

// stamp is common.stamp: sha256 of the Python-canonical record without key.
func stamp(rec map[string]any, key string) string {
	b, err := json.Marshal(rec)
	must(err)
	c, err := odysrec.Canonical(b, key)
	must(err)

	return hexSHA(c)
}

// resealRecords recomputes every contract seal and governance stamp after an
// edit, replacing each changed seal wherever another record cites it,
// until nothing changes (the citation graph is acyclic).
func resealRecords(recs map[string][]byte) {
	for round := 0; round < 16; round++ {
		changed := false
		names := make([]string, 0, len(recs))
		for n := range recs {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			raw := recs[n]
			dec := json.NewDecoder(bytes.NewReader(raw))
			dec.UseNumber()
			var m map[string]any
			if err := dec.Decode(&m); err != nil {
				fatalf("%s: %v", n, err)
			}
			var old, now string
			if strings.HasPrefix(n, "governance-seq/") {
				old = fmt.Sprint(m["content_sha256"])
				b, _ := json.Marshal(m)
				c, err := odysrec.Canonical(b, "content_sha256", "ledger", "idempotent_replay")
				must(err)
				now = hexSHA(c)
				m["content_sha256"] = now
			} else {
				seal, _ := m["seal"].(map[string]any)
				if seal == nil {
					continue
				}
				old = fmt.Sprint(seal["content_sha256"])
				b, _ := json.Marshal(m)
				var err error
				now, err = odysrec.ContentSHA256(b)
				must(err)
				seal["content_sha256"] = now
			}
			if old == now {
				continue
			}
			changed = true
			out, _ := json.MarshalIndent(m, "", " ")
			recs[n] = append(out, '\n')
			for _, o := range names {
				if o != n {
					recs[o] = bytes.ReplaceAll(recs[o], []byte(old), []byte(now))
				}
			}
		}
		if !changed {
			return
		}
	}
	fatalf("reseal did not converge")
}

// FactoryRecordEdit returns a Records plant that applies edit to the JSON
// object of the odys: record at rel.
func FactoryRecordEdit(t testing.TB, rel string, edit func(m map[string]any)) func(map[string][]byte) {
	return func(recs map[string][]byte) {
		t.Helper()
		raw, ok := recs[rel]
		if !ok {
			t.Fatalf("fixture has no record %s", rel)
		}
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		var m map[string]any
		if err := dec.Decode(&m); err != nil {
			t.Fatal(err)
		}
		edit(m)
		b, _ := json.MarshalIndent(m, "", " ")
		recs[rel] = b
	}
}

// FirstFactoryRecord returns the first record path with the prefix.
func FirstFactoryRecord(recs map[string][]byte, prefix string) string {
	var names []string
	for n := range recs {
		if strings.HasPrefix(n, prefix) && path.Ext(n) == ".json" {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	if len(names) == 0 {
		return ""
	}

	return names[0]
}
