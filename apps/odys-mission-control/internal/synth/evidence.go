package synth

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/archive"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/arenafmt"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/evalplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/science"
)

// This file writes a LABELLED SYNTHETIC evidence tree in the Day 9 case
// layout, so the read-only exporter (internal/export) can be exercised end
// to end without any real evidence. Every record carries a synthetic
// signature: the root marker ODYS-SYNTHETIC-SOURCE.json, plan ids
// "odys-synthetic-*", generator "odys-synth", and "SYNTHETIC FIXTURE" in
// every free-text verdict detail. The exporter must classify the result as
// SYNTHETIC_TEST whatever its bytes look like. Nothing here is, or may be
// presented as, Day 9 evidence or a scientific result.

// SyntheticMarker is the root marker file of a synthetic evidence tree.
const SyntheticMarker = "ODYS-SYNTHETIC-SOURCE.json"

// SyntheticGenerator is the generator signature in every synthetic record.
const SyntheticGenerator = "odys-synth"

// synthDetail is the free-text label of every synthetic verdict detail.
const synthDetail = "SYNTHETIC FIXTURE: not a Q01 evaluation"

// Evidence locates a written synthetic evidence tree.
type Evidence struct {
	// Root is the evidence root (the operator-authorized copy root analogue).
	Root string
	// CaseRoot is the case live-root copy (Root/case).
	CaseRoot string
	// CaseResult is the supervisor CASE-RESULT.json (Root/records).
	CaseResult string
	// ArenaIDs are the arena episode ids of P000001 and P000002.
	ArenaIDs [2]string
	CaseID   string
}

// slotWindow is each slot's observation window start.
func slotWindow(o Options, i int) time.Time {
	start := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	if o.Canary {
		start, _ = time.Parse(time.RFC3339, CanaryWindowStart)
	}

	return start.Add(time.Duration(i) * 30 * time.Minute)
}

func at(start time.Time, s float64) time.Time {
	return start.Add(time.Duration(math.Round(s * 1e9)))
}

// arenaView turns a window-relative synthetic Brain episode back into an
// absolute-time arena.brainview.v1 view starting at start.
func arenaView(e brainplane.Episode, start time.Time) brainplane.ArenaView {
	end := at(start, e.Window.DurationS)
	cover := func(pc brainplane.PlaneCompleteness) brainplane.ArenaPlaneCompleteness {
		out := brainplane.ArenaPlaneCompleteness{Status: pc.Status}
		if pc.Covered != nil {
			out.Covered = &brainplane.ArenaWindow{Start: at(start, pc.Covered.FromS), End: at(start, pc.Covered.ToS)}
		}

		return out
	}
	v := brainplane.ArenaView{SchemaVersion: brainplane.BrainViewSchema, Window: brainplane.ArenaWindow{Start: start, End: end},
		Completeness: brainplane.ArenaCompleteness{Logs: cover(e.Completeness.Logs), Metrics: cover(e.Completeness.Metrics),
			Traces: cover(e.Completeness.Traces), Kubernetes: cover(e.Completeness.Kubernetes)},
		Logs: []brainplane.ArenaLogRecord{}, Metrics: []brainplane.ArenaMetricSeries{}, Traces: []brainplane.ArenaSpan{},
		Kubernetes: brainplane.ArenaKubernetesView{Pods: []brainplane.ArenaPodStatus{}, Deployments: []brainplane.ArenaDeploymentStatus{}, Events: []brainplane.ArenaKubernetesEvent{}}}
	for _, m := range e.Metrics {
		s := brainplane.ArenaMetricSeries{Name: m.Name, Service: m.Service, Endpoint: m.Endpoint, Status: m.Status, CallSlot: m.CallSlot,
			QueueSlot: m.QueueSlot, DatastoreSlot: m.DatastoreSlot, DatastoreKind: m.Kind, Op: m.Op, Outcome: m.Outcome, Reason: m.Reason,
			BucketLE: m.LE, Samples: []brainplane.ArenaSample{}}
		for _, smp := range m.Samples {
			s.Samples = append(s.Samples, brainplane.ArenaSample{At: at(start, smp.TS), Value: smp.V})
		}
		v.Metrics = append(v.Metrics, s)
	}
	for _, r := range e.Logs {
		v.Logs = append(v.Logs, arenaLog(r, start))
	}
	for _, s := range e.Spans {
		v.Traces = append(v.Traces, arenaSpan(s, start))
	}
	for _, p := range e.Kubernetes.Pods {
		v.Kubernetes.Pods = append(v.Kubernetes.Pods, brainplane.ArenaPodStatus{ObservedAt: at(start, p.ObservedS), Workload: p.Workload,
			Pod: p.Pod, Phase: p.Phase, Ready: p.Ready, Containers: p.Containers})
	}
	for _, d := range e.Kubernetes.Deployments {
		v.Kubernetes.Deployments = append(v.Kubernetes.Deployments, brainplane.ArenaDeploymentStatus{ObservedAt: at(start, d.ObservedS),
			Workload: d.Workload, Revision: d.Revision, DesiredReplicas: d.DesiredReplicas, ReadyReplicas: d.ReadyReplicas,
			AvailableReplicas: d.AvailableReplicas, UpdatedReplicas: d.UpdatedReplicas, UnavailableReplicas: d.UnavailableReplicas,
			Available: d.Available, Progressing: d.Progressing, ProgressingReason: d.ProgressingReason})
	}
	for _, ev := range e.Kubernetes.Events {
		v.Kubernetes.Events = append(v.Kubernetes.Events, brainplane.ArenaKubernetesEvent{At: at(start, ev.TS), Type: ev.Type, Reason: ev.Reason,
			ObjectKind: ev.ObjectKind, ObjectName: ev.ObjectName, Count: ev.Count})
	}

	return v
}

func arenaLog(r brainplane.LogRecord, start time.Time) brainplane.ArenaLogRecord {
	return brainplane.ArenaLogRecord{At: at(start, r.TS), Event: r.Event, Service: r.Service, Role: r.Role,
		RequestID: r.RequestID, TraceID: r.TraceID, SpanID: r.SpanID, OrderID: r.OrderID, EventID: r.EventID, DecisionID: r.DecisionID,
		Endpoint: r.Endpoint, Status: r.Status, Degraded: r.Degraded, Outcome: r.Outcome, Required: r.Required, Attempt: r.Attempt,
		LatencyMS: r.LatencyMS, CallSlot: r.CallSlot, QueueSlot: r.QueueSlot, DatastoreSlot: r.DatastoreSlot, DatastoreKind: r.Kind, Op: r.Op}
}

func arenaSpan(s brainplane.Span, start time.Time) brainplane.ArenaSpan {
	return brainplane.ArenaSpan{TraceID: s.TraceID, SpanID: s.SpanID, ParentSpanID: s.ParentSpanID, Service: s.Service,
		Name: s.Name, Kind: s.Kind, Start: at(start, s.StartS), End: at(start, s.EndS), Status: s.Status, HTTPMethod: s.HTTPMethod,
		HTTPRoute: s.HTTPRoute, HTTPStatusCode: s.HTTPStatusCode, DBOperation: s.DBOperation, CallSlot: s.CallSlot, QueueSlot: s.QueueSlot,
		DatastoreSlot: s.DatastoreSlot, EndpointIndex: s.EndpointIndex, ConsumerAttempt: s.ConsumerAttempt, MessageID: s.MessageID, CacheHit: s.CacheHit}
}

// worldFiles builds the synthetic world bundle files (world.json in the
// worldgen WorldSpec shape and private/slot_map.json) from the evaluator
// world of the synthetic case.
func worldFiles(w evalplane.World, seed uint64) map[string][]byte {
	type slot struct {
		Slot    string   `json:"slot"`
		Target  string   `json:"target,omitempty"`
		Targets []string `json:"targets,omitempty"`
	}
	type slots struct {
		Calls      []slot `json:"calls"`
		Routes     []slot `json:"routes"`
		Queues     []slot `json:"queues"`
		Datastores []slot `json:"datastores"`
	}
	bySvc := map[string]*slots{}
	for _, s := range w.Services {
		bySvc[s.Name] = &slots{Calls: []slot{}, Routes: []slot{}, Queues: []slot{}, Datastores: []slot{}}
	}
	for _, r := range w.SlotMap {
		sl := bySvc[r.Service]
		switch r.Slot[0] {
		case 'c':
			sl.Calls = append(sl.Calls, slot{Slot: r.Slot, Target: r.Target.Name})
		case 'd':
			sl.Datastores = append(sl.Datastores, slot{Slot: r.Slot, Target: r.Target.Name})
		case 'q':
			sl.Queues = append(sl.Queues, slot{Slot: r.Slot, Target: r.Target.Name})
		}
	}
	services := []map[string]any{}
	entry := []string{}
	pm := map[string]any{"services": []map[string]any{}}
	for _, s := range w.Services {
		ds := []string{}
		for _, d := range bySvc[s.Name].Datastores {
			ds = append(ds, d.Target)
		}
		if s.Role == "front_door" {
			entry = append(entry, s.Name)
		}
		services = append(services, map[string]any{"name": s.Name, "role": s.Role, "component": "component-01", "domain": "domain-synthetic",
			"layer": s.Layer, "work": map[string]int{"cpu_ms": 1, "alloc_kib": 1}, "max_concurrent": 64, "shed_load_above": 0.85,
			"graceful_degrade": true, "datastores": ds, "slots": bySvc[s.Name]})
		pm["services"] = append(pm["services"].([]map[string]any), map[string]any{"service": s.Name, "slots": bySvc[s.Name]})
	}
	queues := []map[string]string{}
	for _, q := range w.Queues {
		queues = append(queues, map[string]string{"name": q.Name, "producer": q.Producer, "consumer": q.Consumer, "backing_resource": ""})
	}
	dss := []map[string]any{}
	for _, d := range w.Datastores {
		dss = append(dss, map[string]any{"name": d.Name, "kind": d.Kind, "services": []string{}, "capacity": map[string]float64{"headroom": 0.2}})
	}
	spec := map[string]any{"seed": seed, "regime": w.Regime, "generator_sha": SyntheticGenerator, "world_schema_version": "odys-synthetic",
		"generation_config_version": "odys-synthetic", "provider_policy_catalogue_version": "odys-synthetic", "provider_policy_sha256": "",
		"fault_schema_version": "odys-synthetic", "service_count": len(services), "service_domains": []any{}, "components": []any{},
		"entry_services": entry, "services": services, "edges": []any{}, "queues": queues, "datastores": dss, "bindings": w.Bindings,
		"motif_instances": []any{}, "traffic": map[string]any{"profile": "NORMAL"}}
	indent := func(v any) []byte {
		b, _ := json.MarshalIndent(v, "", "  ")

		return append(b, '\n')
	}

	return map[string][]byte{"world.json": indent(spec), "private/slot_map.json": indent(pm)}
}

func encoderIndent(v any) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)

	return buf.Bytes()
}

func pyIndent(v any) []byte {
	b, _ := json.MarshalIndent(v, "", " ")

	return append(b, '\n')
}

func writeFile(p string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}

	return os.WriteFile(p, b, 0o644)
}

// WriteEvidence writes one synthetic case (healthy P000001, controlled
// fault P000002) as an evidence tree under dir.
func WriteEvidence(dir string, o Options) (Evidence, error) {
	eps, man := Generate(o)

	return writeEvidence(dir, o, eps, man, nil)
}

// viewFile writes slot i's BrainView member to a file (streaming
// generators) and returns its path.
type viewFile func(i int, e Episode, start time.Time) (string, error)

func writeEvidence(dir string, o Options, eps []Episode, man evalplane.Manifest, streamed viewFile) (Evidence, error) {
	c := man.Cases[0]
	ev := Evidence{Root: dir, CaseRoot: filepath.Join(dir, "case"), CaseResult: filepath.Join(dir, "records", "CASE-RESULT.json"), CaseID: c.CaseID}
	marker, _ := json.MarshalIndent(map[string]string{"schema": "odys.synthetic-source.v1", "generator": SyntheticGenerator, "fixture": o.Name,
		"statement": "SYNTHETIC TEST FIXTURE generated by odys-synth. Not Day 9 evidence, not a scientific result; exports of it are always SYNTHETIC_TEST."}, "", " ")
	if err := writeFile(filepath.Join(ev.CaseRoot, SyntheticMarker), append(marker, '\n')); err != nil {
		return Evidence{}, err
	}
	auth, _ := json.MarshalIndent(map[string]string{"schema": "odys.evidence-root.v1", "authorized_by": SyntheticGenerator + " (labelled synthetic test fixture)",
		"statement": "Isolated synthetic evidence tree for exporter tests; contains no Day 9 evidence.", "copy_of": "(synthetic)"}, "", " ")
	if err := writeFile(filepath.Join(dir, "ODYS-EVIDENCE-ROOT.json"), append(auth, '\n')); err != nil {
		return Evidence{}, err
	}
	faultID := "F-ODYS-SYNTHETIC"
	if o.Canary {
		faultID = "F-" + CanaryActuator
	}
	var slots []map[string]any
	for i, e := range eps {
		slot, arenaID := e.Eval.Slot, e.Eval.EpisodeID
		ev.ArenaIDs[i] = arenaID
		start := slotWindow(o, i)
		stage := filepath.Join(ev.CaseRoot, "episodes", slot)
		private := filepath.Join(ev.CaseRoot, "evaluator-private", slot)
		faulted := e.Eval.Arm == evalplane.ArmControlledFault

		// world artifact
		files := worldFiles(e.Eval.World, o.Seed)
		matRaw, matDigest, err := science.MarshalMaterializedWorld(arenaID, files)
		if err != nil {
			return Evidence{}, err
		}
		worldSHA := science.WorldBundleSHA256(files)
		if err := writeFile(filepath.Join(stage, "run", "world-artifacts", "worlds", "materialized-"+matDigest+".json"), matRaw); err != nil {
			return Evidence{}, err
		}

		// sealed truth + archive
		tr := arenafmt.Truth{EpisodeID: arenaID, PlanID: "odys-synthetic-plan-" + strings.ToLower(slot), ObservationWindowNS: int64(e.Brain.Window.DurationS * 1e9),
			Traffic: arenafmt.TruthTraffic{Kind: "NORMAL", BaseRPS: 2}, Seeds: arenafmt.TruthSeeds{World: int64(o.Seed), Episode: int64(i + 1)},
			World: arenafmt.TruthWorld{WorldBundleSHA256: worldSHA, WorldTruthSHA256: science.SHA256Hex([]byte("odys-synthetic-world-truth/" + o.Name)), GeneratorSHA: SyntheticGenerator}}
		for _, sr := range e.Eval.World.SlotMap {
			tr.SlotMappings = appendSlot(tr.SlotMappings, sr.Service, sr.Slot, sr.Target.Name)
		}
		var exp *evalplane.Experiment
		if faulted {
			exp = e.Eval.Truth.Experiment
			tr.Arm = "FAULTED"
			tr.Faults = []arenafmt.TruthFault{{FaultID: faultID, OffsetNS: int64(exp.OffsetS * 1e9), TTLNS: int64(exp.TTLS * 1e9), Expected: "REQUIRED",
				Target:       arenafmt.TruthTarget{Service: exp.TargetService, ProviderKind: "kubernetes", ProviderRef: "arena-node/" + exp.TargetService},
				RecoveryMode: "TARGET_NATIVE_TTL", Params: []arenafmt.TruthParam{{Name: "added_latency_ms", Value: int64(exp.Params[0].Value)},
					{Name: "error_permille", Value: int64(math.Round(exp.Params[1].Value * 1000))}}}}
		} else {
			tr.Arm, tr.Variant = "HEALTHY", "STEADY"
		}
		lifecycle := func(stage string) time.Time {
			for _, st := range e.Eval.Truth.Lifecycle {
				if st.Stage == stage {
					return at(start, st.TS)
				}
			}

			return time.Time{}
		}
		outcome := arenafmt.Outcome{Validity: "VALID"}
		if faulted {
			outcome.Faults = []arenafmt.OutcomeResult{{FaultID: faultID, Actuation: "APPLIED", Effect: "OBSERVED", Recovery: "RECOVERED",
				AppliedAt: at(start, exp.OffsetS).Format(time.RFC3339Nano), RemovedAt: at(start, exp.OffsetS+exp.TTLS).Format(time.RFC3339Nano)}}
		}
		ae := archive.Episode{ID: arenaID, History: []string{"PLANNED", "TRUTH_SEALED", "OBSERVING", "ARCHIVED"}, Truth: tr, Outcome: outcome}
		var archSHA, bvSHA string
		if streamed == nil {
			ae.BrainView = arenaView(e.Brain, start)
			bvBytes, err := brainplane.MarshalArenaView(ae.BrainView)
			if err != nil {
				return Evidence{}, err
			}
			bvSHA = science.SHA256Hex(bvBytes)
			archSHA, err = archive.WriteEpisode(filepath.Join(stage, "run", "archive"), ae)
			if err != nil {
				return Evidence{}, fmt.Errorf("synth evidence %s: %w", slot, err)
			}
		} else {
			p, err := streamed(i, e, start)
			if err != nil {
				return Evidence{}, err
			}
			if bvSHA, err = fileSHA256(p); err != nil {
				return Evidence{}, err
			}
			archSHA, err = archive.WriteEpisodeStreamed(filepath.Join(stage, "run", "archive"), ae, p)
			os.Remove(p)
			if err != nil {
				return Evidence{}, fmt.Errorf("synth evidence %s: %w", slot, err)
			}
		}
		canonTruth, _ := arenafmt.CanonicalTruth(tr)
		seal := arenafmt.SealOf(canonTruth)
		end := at(start, e.Brain.Window.DurationS)

		// dataset manifest
		policy := science.PhasePolicy{BaselineConsecutive: 1, BaselinePollNS: 15e9, BaselineTimeoutNS: 300e9, HealthyMinObservationNS: 120e9,
			EffectMinEvidenceNS: 60e9, EffectConsecutive: 2, EffectPollNS: 15e9, RecoveryMinEvidenceNS: 20e9, RecoveryConsecutive: 3, RecoveryPollNS: 10e9}
		pd, _ := json.Marshal(struct {
			Version string `json:"version"`
			science.PhasePolicy
		}{"odys-synthetic-phase-policy", policy})
		rec := func(phase string, s, e time.Time, stop, crit string, n int) *science.PhaseRecord {
			return &science.PhaseRecord{Phase: phase, Start: s, End: e, DurationNS: int64(e.Sub(s)), StopReason: stop, Criterion: crit, Samples: n, Consecutive: n}
		}
		phases := &science.Phases{PolicyVersion: "odys-synthetic-phase-policy", PolicyDigest: science.SHA256Hex(pd), Policy: policy,
			EpisodeStart: start, EpisodeEnd: end, EpisodeDurationNS: int64(end.Sub(start)),
			Baseline:    rec("BASELINE", start, at(start, 120), "MINIMUM_EVIDENCE_AND_STABLE", "ADMITTED", 1),
			Observation: rec("OBSERVATION", at(start, 120), end, "FAULT_PHASES_COMPLETE", "FAULT_PHASES_COMPLETE", 0)}
		recoveryClass := "NONE"
		if faulted {
			recoveryClass = "RECOVERED"
			applied, cleared := at(start, exp.OffsetS), at(start, exp.OffsetS+exp.TTLS)
			phases.Faults = []science.FaultPhases{{FaultID: faultID, AppliedAt: applied, ClearedAt: cleared,
				Effect:   rec("EFFECT", applied, at(start, exp.OffsetS+75), "EFFECT_ESTABLISHED", "OBSERVED", 2),
				Recovery: rec("RECOVERY", cleared, lifecycle("HARNESS_RECOVERY_COMPLETE"), "RECOVERY_ESTABLISHED", "RECOVERED", 3)}}
		}
		dm := science.DatasetManifest{Schema: science.DatasetManifestSchema, EpisodeID: arenaID, CatalogueID: "odys-synthetic-catalogue", CatalogueVersion: 1,
			ScenarioShape: "SYN", ScenarioVersion: 1, ScenarioDigest: science.SHA256Hex([]byte("odys-synthetic-scenario")), EpisodeSeed: int64(i + 1),
			WindowStart: start, WindowEnd: end, Provenance: science.DatasetProvenance{SourceRevision: "odys-synthetic", GateSHA256: science.SHA256Hex([]byte("odys-synthetic-gate")),
				GoVersion: "odys-synthetic", RuntimeImage: "odys-synthetic", RuntimeImageDigest: "odys-synthetic", WorldSeed: int64(o.Seed),
				WorldProfile: "odys-synthetic", GeneratorSHA: SyntheticGenerator, ClusterUID: "odys-synthetic", ConfigSHA256: science.SHA256Hex([]byte("odys-synthetic-config"))},
			BrainViewSHA256: bvSHA, TruthSeal: seal, ArchiveSHA256: archSHA, ArchiveComplete: true, EpisodeState: "ARCHIVED", CleanupState: "VERIFIED",
			Phases: phases, Decision: science.DatasetDecision{Disposition: "TRAINABLE", Reasons: []string{}, RecoveryClass: recoveryClass}, Diagnostics: []string{}}
		if err := writeFile(filepath.Join(stage, "run", "dataset", arenaID+".json"), encoderIndent(dm)); err != nil {
			return Evidence{}, err
		}

		// control-state journal (fault slot)
		if faulted {
			applied, removed := at(start, exp.OffsetS), at(start, exp.OffsetS+exp.TTLS)
			j := science.JournalRecord{EpisodeID: arenaID, FaultID: faultID, IdempotencyKey: arenaID + "/" + faultID, State: "RECOVERY_VERIFIED",
				ProviderKind: "kubernetes", ProviderRef: "arena-node/" + exp.TargetService, Params: map[string]int64{"added_latency_ms": int64(exp.Params[0].Value)},
				RecoveryMode: "TARGET_NATIVE_TTL", RecoveryIntent: "AWAIT_TARGET_EXPIRY", Deadline: removed, RecoveryDeadline: removed.Add(5 * time.Minute),
				Actuation: "APPLIED", AppliedAt: applied, RemovedAt: removed, Recovery: "RECOVERED", Version: 6, LastProgressAt: lifecycle("HARNESS_RECOVERY_COMPLETE")}
			jb, _ := json.Marshal(j)
			if err := writeFile(filepath.Join(stage, "run", "journal", arenaID, faultID+".json"), jb); err != nil {
				return Evidence{}, err
			}
		}

		// Prometheus stage export: DERIVED at 5 s, each 15 s synthetic
		// value held for its three 5 s points (labelled synthetic)
		h := brainplane.DeriveHealth(e.Brain)
		promStart, promEnd := start.Add(-60*time.Second), end.Add(60*time.Second)
		series := func(name string, pick func(i int) *float64, labels map[string]string) map[string]any {
			vals := [][2]any{}
			for k := range h.TS {
				v := pick(k)
				if v == nil {
					continue
				}
				for d := 0; d < 3; d++ {
					t := at(start, h.TS[k]+float64(d*5))
					if t.After(end) {
						break
					}
					vals = append(vals, [2]any{float64(t.UnixNano()) / 1e9, fmt.Sprintf("%g", *v)})
				}
			}

			return map[string]any{"metric": labels, "values": vals}
		}
		derived := map[string]any{}
		var fd []map[string]any
		var er []map[string]any
		for _, s := range h.Services {
			s := s
			if s.Service == "svc-000" {
				fd = append(fd, series("front_door_rps", func(k int) *float64 { return s.RPS[k] }, map[string]string{"namespace": "arena-" + arenaID}))
			}
			er = append(er, series("error_ratio_by_service", func(k int) *float64 { return s.ErrorRatio[k] }, map[string]string{"service": s.Service}))
		}
		derived["front_door_rps"], derived["error_ratio_by_service"] = fd, er
		summary := map[string]any{"namespace": "arena-" + arenaID, "start": float64(promStart.Unix()), "end": float64(promEnd.Unix()), "step_s": 5, "metrics": map[string]any{}}
		db, _ := json.Marshal(derived)
		sb, _ := json.MarshalIndent(summary, "", " ")
		if err := writeFile(filepath.Join(stage, "prometheus-export", "DERIVED.json"), db); err != nil {
			return Evidence{}, err
		}
		if err := writeFile(filepath.Join(stage, "prometheus-export", "SUMMARY.json"), sb); err != nil {
			return Evidence{}, err
		}

		// guard ledger (hash-chained, synthetic headroom values)
		ledger, result := guardLedger(slot, "arena-"+arenaID, start, end)
		if err := writeFile(filepath.Join(stage, "state", "GUARD-LEDGER.jsonl"), ledger); err != nil {
			return Evidence{}, err
		}
		if err := writeFile(filepath.Join(stage, "state", "GUARD-RESULT.json"), result); err != nil {
			return Evidence{}, err
		}

		// stage seal over every stage file
		sums, err := stageSums(stage)
		if err != nil {
			return Evidence{}, err
		}
		if err := writeFile(filepath.Join(stage, "SHA256SUMS"), sums); err != nil {
			return Evidence{}, err
		}
		stageSeal := science.SHA256Hex(sums)

		// evaluator-private: experiment truth, Q01 (fault slot), DQ v4
		et := science.ExperimentTruth{Schema: science.ExperimentTruthSchema, CampaignID: "odys-synthetic-campaign", Sequence: int64(i + 1), EpisodeID: arenaID,
			EpisodeMode: map[bool]string{true: science.ModeControlledFault, false: science.ModeHealthy}[faulted], Lifecycle: []science.ExpEvent{},
			WindowStart: start, WindowEnd: end, TruthSeal: seal, ScenarioDigest: dm.ScenarioDigest, ScientificManifestSHA256: science.SHA256Hex([]byte("odys-synthetic-manifest")),
			BrainRemediationUnderTest: science.BrainRemediationUnderTest, HarnessRecoveryRole: science.HarnessRecoveryRole}
		for _, st := range e.Eval.Truth.Lifecycle {
			et.Lifecycle = append(et.Lifecycle, science.ExpEvent{Stage: st.Stage, At: at(start, st.TS)})
		}
		if faulted {
			inj, rs, rc, rm := lifecycle("FAULT_INJECTION_START"), lifecycle("HARNESS_RECOVERY_START"), lifecycle("HARNESS_RECOVERY_COMPLETE"), at(start, exp.OffsetS+exp.TTLS)
			et.FaultFamily, et.ExpectedExperimentalCondition, et.InjectionConfirmed = "SYN", "SYNTHETIC_LATENCY_AND_ERRORS", true
			et.FaultTarget = &science.ExpTarget{Service: exp.TargetService, ProviderKind: "kubernetes", ProviderRef: "arena-node/" + exp.TargetService}
			et.FaultConfig = &science.ExpConfig{ActuatorID: faultID, Params: map[string]int64{"added_latency_ms": int64(exp.Params[0].Value)},
				SealedParametersSHA256: science.SHA256Hex([]byte("odys-synthetic-params")), RecoveryMode: "TARGET_NATIVE_TTL",
				PlannedOffsetNS: int64(exp.OffsetS * 1e9), ScheduledOffsetNS: int64(exp.OffsetS * 1e9), TTLNS: int64(exp.TTLS * 1e9)}
			et.InjectionTime, et.FaultRemovedAt, et.RecoveryStart, et.RecoveryComplete = &inj, &rm, &rs, &rc
			et.RecoveryOutcome, et.FaultOutcome = "RECOVERED", "APPLIED/OBSERVED/RECOVERED"
		}
		if err := writeFile(filepath.Join(private, "experiment-truth", arenaID+".json"), encoderIndent(et)); err != nil {
			return Evidence{}, err
		}
		var q01sha, q01outcome string
		if faulted {
			ids := []string{"Q01-TOL", "Q01-ID", "Q01-CAPTURE", "Q01-APPLY", "Q01-REMOVE", "Q01-RECOVERY", "Q01-DISPOSITION", "Q01-WINDOWS",
				"Q01-GATE-A-GAP", "Q01-TELEMETRY", "Q01-BASELINE", "Q01-PRE-INJECTION", "Q01-RECOVERY-WINDOW", "Q01-POST-RECOVERY", "Q01-EFFECT"}
			checks := []science.Q01Check{}
			for _, id := range ids {
				checks = append(checks, science.Q01Check{ID: id, Status: science.StatusPass, Detail: synthDetail})
			}
			checks[len(checks)-1].Values = map[string]float64{"synthetic_effect": 1}
			v := struct {
				Schema           string             `json:"schema"`
				Contract         string             `json:"contract"`
				Outcome          string             `json:"outcome"`
				EpisodeID        string             `json:"episode_id"`
				ActuatorID       string             `json:"actuator_id"`
				TolerancesSHA256 string             `json:"tolerances_sha256"`
				Checks           []science.Q01Check `json:"checks"`
				Reasons          []string           `json:"reasons"`
			}{science.Q01VerdictV2, science.Q01ContractV2, science.Q01Pass, arenaID, faultID, science.SHA256Hex([]byte("odys-synthetic-tolerances")), checks, []string{}}
			qb, _ := json.MarshalIndent(v, "", "  ")
			qb = append(qb, '\n')
			if err := writeFile(filepath.Join(private, "q01", "Q01-VERDICT.json"), qb); err != nil {
				return Evidence{}, err
			}
			q01sha, q01outcome = science.SHA256Hex(qb), science.Q01Pass
		}
		identities := map[string]any{"episode_id": arenaID, "world_bundle_sha256": worldSHA, "archive_sha256": archSHA, "namespace": "arena-" + arenaID,
			"generator_sha": SyntheticGenerator, "step": "ODYS-SYNTHETIC-" + slot}
		reqs := map[string]any{}
		for _, r := range []struct{ id, cat string }{{"SEAL", "evidence"}, {"SEAL_PIN", "evidence"}, {"ID_SCENARIO", "identity"}, {"PROM_EXPORT", "evidence"},
			{"TELEMETRY_COMPLETE", "integrity"}, {"GUARD_OK", "safety"}, {"SCIENTIFIC_CONSISTENCY", "scientific"}} {
			reqs[r.id] = map[string]any{"status": "PASS", "category": r.cat, "reasons": []string{synthDetail}}
		}
		arm := map[bool]string{true: "fault", false: "healthy"}[faulted]
		dq := map[string]any{"schema": science.DQV4Schema, "classification": "DIAGNOSTIC/UNQUALIFIED", "h27_formal_acceptance": "NOT_GRANTED",
			"tool_sha256": science.SHA256Hex([]byte("odys-synthetic-dq-tool")), "kind": arm, "arm": arm, "seal_ok": true, "identities": identities,
			"technical_outcome": "ARCHIVED_VALID", "arena_gate_disposition": "TRAINABLE", "evidence_complete": true, "telemetry_integrity": "OK",
			"trainability": "TRAINABLE", "trainability_rule": synthDetail, "halt": []string{}, "exit_code": 0, "requirements": reqs, "facts": map[string]any{}}
		dqb := pyIndent(dq)
		el := map[string]any{"schema": science.EligibilityV4Schema, "classification": "DIAGNOSTIC/UNQUALIFIED", "authoritative": true, "stage": "ODYS-SYNTHETIC-" + slot,
			"kind": "episode", "arm_kind": arm, "stage_seal_sha256": stageSeal,
			"outcomes": map[string]any{"technical_outcome": "ARCHIVED_VALID", "telemetry_integrity": "OK", "evidence_complete": true,
				"embedded_arena_gate_disposition": "TRAINABLE", "validator_trainability": "TRAINABLE"},
			"training_eligibility": "ELIGIBLE", "reasons": []string{}, "halt": []string{},
			"validator":         map[string]any{"sha256": dq["tool_sha256"], "exit": 0, "output_sha256": science.SHA256Hex(dqb), "argv": []string{}},
			"expected_identity": map[string]any{}, "identities": identities}
		elb, _ := json.MarshalIndent(el, "", " ")
		if err := writeFile(filepath.Join(private, "external-dq", "out", "dq.json"), dqb); err != nil {
			return Evidence{}, err
		}
		if err := writeFile(filepath.Join(private, "external-dq", "out", "eligibility.json"), elb); err != nil {
			return Evidence{}, err
		}

		row := map[string]any{"sequence": i + 1, "episode_id": arenaID, "seed": i + 1, "episode_mode": et.EpisodeMode, "world_bundle_sha256": worldSHA,
			"outcome": "CLOSED", "gate_a_state": nil, "q01_outcome": nil, "external_dq": "ELIGIBLE", "local_research_verdict": "LOCAL_RESEARCH_TRAINABLE",
			"unmet": []string{}, "q01": nil, "category": "LOCAL_RESEARCH_TRAINABLE"}
		if faulted {
			row["gate_a_state"], row["q01_outcome"] = "QUALIFIED", q01outcome
			row["q01"] = map[string]any{"outcome": q01outcome, "sha256": q01sha, "not_pass": [][2]string{}}
		}
		slots = append(slots, row)
	}
	cr := map[string]any{"schema": science.CaseResultSchema, "campaign": "odys-synthetic-campaign", "campaign_sha256": science.SHA256Hex([]byte("odys-synthetic-campaign")),
		"case_id": c.CaseID, "order": 1, "code": "SYN", "family": "SYN", "template": "odys-synthetic", "root": "(synthetic)", "unit": map[string]any{},
		"stops": []any{}, "slots": slots, "traces": map[string]any{}, "scrapes": map[string]any{}, "external_dq": map[string]any{}, "guard": map[string]any{},
		"seals": map[string]any{}, "cleanup": map[string]any{}, "preservation_manifest": map[string]any{}, "halt": []any{}, "verdict": "CONTINUE",
		"notice": synthDetail, "finalized_at": "2000-01-01T02:00:00Z", "tool_sha256": science.SHA256Hex([]byte("odys-synthetic-supervisor")),
		"tool_snapshot": map[string]any{}, "release_name": "SYNTHETIC"}
	if err := writeFile(ev.CaseResult, pyIndent(cr)); err != nil {
		return Evidence{}, err
	}

	return ev, nil
}

func appendSlot(m []arenafmt.TruthSlotMapping, svc, slot, target string) []arenafmt.TruthSlotMapping {
	for i := range m {
		if m[i].Service == svc {
			for j := range m[i].Slots {
				if m[i].Slots[j].Slot == slot {
					m[i].Slots[j].Targets = append(m[i].Slots[j].Targets, target)

					return m
				}
			}
			m[i].Slots = append(m[i].Slots, arenafmt.TruthSlotBinding{Slot: slot, Targets: []string{target}})

			return m
		}
	}

	return append(m, arenafmt.TruthSlotMapping{Service: svc, Slots: []arenafmt.TruthSlotBinding{{Slot: slot, Targets: []string{target}}}})
}

// guardLedger writes a hash-chained synthetic guard ledger and its result.
func guardLedger(step, ns string, start, end time.Time) ([]byte, []byte) {
	var out bytes.Buffer
	prev := ""
	seq := 0
	add := func(at time.Time, stage string, data any) {
		seq++
		line, _ := json.Marshal(map[string]any{"schema": science.GuardLedgerSchema, "step": "ODYS-SYNTHETIC-" + step, "seq": seq, "previous_sha256": prev,
			"at": at.UTC().Format("2006-01-02T15:04:05.000000+00:00"), "stage": stage, "data": data})
		line = append(line, '\n')
		out.Write(line)
		prev = science.SHA256Hex(line)
	}
	add(start.Add(-time.Minute), "GUARD_STARTED", map[string]any{"interval_s": 15, "consecutive": 2, "thresholds": map[string]any{}})
	for t := start; !t.After(end); t = t.Add(time.Minute) {
		add(t, "TICK", map[string]any{"phase": "OBSERVING", "observed": map[string]any{"disk_free_gib": 40.0, "mem_available_gib": 9.5,
			"elapsed_s": t.Sub(start).Seconds()}, "breaching": map[string]any{}, "streak": map[string]any{}})
	}
	res := map[string]any{"step": "ODYS-SYNTHETIC-" + step, "namespace": ns, "outcome": "EXPERIMENT_EXITED", "cleanup_verified": true, "ledger_head_sha256": prev}
	add(end.Add(time.Minute), "GUARD_FINISHED", res)
	full := map[string]any{"schema": science.GuardResultSchema}
	for k, v := range res {
		full[k] = v
	}
	rb, _ := json.MarshalIndent(full, "", "  ")

	return out.Bytes(), append(rb, '\n')
}

// stageSums lists every file under stage as "<sha256>  <relative path>".
func stageSums(stage string) ([]byte, error) {
	var names []string
	err := filepath.WalkDir(stage, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(stage, p)
		names = append(names, filepath.ToSlash(rel))

		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(names)
	var b strings.Builder
	for _, n := range names {
		raw, err := os.ReadFile(filepath.Join(stage, n))
		if err != nil {
			return nil, err
		}
		fmt.Fprintf(&b, "%s  %s\n", science.SHA256Hex(raw), n)
	}

	return []byte(b.String()), nil
}
