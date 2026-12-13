package export

import (
	"fmt"
	"sort"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/bundle"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/evalplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/science"
)

type evalWritten struct{ bytes int64 }

// evaluatorPartition writes the evaluator episodes, the scientific records
// and the case record. Times are relative to each episode's Brain window
// start (the same origin as the Brain plane); the absolute start is kept in
// each record for the evaluator only.
func evaluatorPartition(w *bundle.Writer, src *source, slots []*slotData, cr science.CaseResult, disclosure *science.Disclosure) (evalWritten, error) {
	var out evalWritten
	add := func(rel string, v any) error {
		b, err := encode(v)
		if err != nil {
			return err
		}
		b = []byte(evalplane.Redact(string(b)))
		out.bytes += int64(len(b))

		return w.Add(bundle.PartitionEvaluator, rel, b)
	}
	kind := bundle.KindSealedExport
	if slots[0].origin == "SYNTHETIC_FIXTURE" {
		kind = bundle.KindSyntheticTest
	}
	family, actuator := cr.Family, ""
	caseEntry := evalplane.Case{CaseID: cr.CaseID, FamilyCode: family, Release: cr.Release, HasRecord: true}
	if caseEntry.Release == "" {
		caseEntry.Release = "UNRECORDED"
	}
	caseRec := evalplane.CaseRecord{Schema: evalplane.CaseSchema, CaseID: cr.CaseID, Campaign: cr.Campaign, Family: cr.Family, Code: cr.Code,
		Release: caseEntry.Release, Verdict: cr.Verdict, Halt: cr.Halt,
		CanonicalAdmission: "NOT ESTABLISHED BY THIS CASE: canonical admission is a catalogue fact, never inferred from LOCAL_RESEARCH_TRAINABLE",
		Disclosure:         disclosure, Sources: []evalplane.SourceRef{}}
	for _, r := range src.refs {
		if r.Schema == "CASE-RESULT.json" || r.Schema == "SELECTION-DISCLOSURE.json" {
			caseRec.Sources = append(caseRec.Sources, r)
		}
	}

	for _, sd := range slots {
		v := sd.verified
		ws := sd.proj.WindowStart()
		rel := func(t time.Time) float64 { return t.Sub(ws).Seconds() }
		relp := func(t time.Time) *float64 {
			if t.IsZero() {
				return nil
			}
			x := rel(t)

			return &x
		}
		arm := evalplane.ArmHealthy
		if v.Truth.Arm == "FAULTED" {
			arm = evalplane.ArmControlledFault
		}
		e := sd.exp
		tr := evalplane.Truth{RestorationRole: e.HarnessRecoveryRole, BrainRemediationUnderTest: e.BrainRemediationUnderTest, Lifecycle: []evalplane.Stage{}}
		for _, st := range e.Lifecycle {
			tr.Lifecycle = append(tr.Lifecycle, evalplane.Stage{Stage: st.Stage, TS: rel(st.At)})
		}
		sort.SliceStable(tr.Lifecycle, func(i, j int) bool { return tr.Lifecycle[i].TS < tr.Lifecycle[j].TS })
		if e.FaultConfig != nil && e.FaultTarget != nil {
			c := e.FaultConfig
			x := &evalplane.Experiment{ActuatorID: c.ActuatorID, FamilyCode: e.FaultFamily, TargetService: e.FaultTarget.Service,
				OffsetS: float64(c.ScheduledOffsetNS) / 1e9, TTLS: float64(c.TTLNS) / 1e9, Params: []evalplane.Param{}}
			names := make([]string, 0, len(c.Params))
			for n := range c.Params {
				names = append(names, n)
			}
			sort.Strings(names)
			for _, n := range names {
				x.Params = append(x.Params, evalplane.Param{Name: n, Value: float64(c.Params[n])})
			}
			tr.Experiment = x
			actuator = c.ActuatorID
		}
		origin := sd.origin
		ep := evalplane.Episode{Schema: evalplane.EvalEpisodeSchema, EpisodeID: sd.odysID, CaseID: cr.CaseID, Slot: sd.slot, Arm: arm,
			OriginKind: origin, WindowStart: ws.UTC().Format(time.RFC3339Nano), Truth: tr, World: worldOf(sd.world)}
		if err := add("episodes/"+sd.odysID+".json", ep); err != nil {
			return out, err
		}

		records := []string{}
		recDir := "records/" + sd.odysID + "/"
		if q := sd.q01; q != nil {
			if err := add(recDir+"q01.json", evalplane.Q01Record{Schema: evalplane.Q01Schema, EpisodeID: sd.odysID, Verdict: *q,
				Source: src.ref("evaluator-private/" + sd.slot + "/q01/Q01-VERDICT.json")}); err != nil {
				return out, err
			}
			records = append(records, evalplane.RecordQ01)
		}
		if err := add(recDir+"dq.json", evalplane.DQRecord{Schema: evalplane.DQSchema, EpisodeID: sd.odysID, DQ: sd.dq,
			Sources: []evalplane.SourceRef{src.ref("evaluator-private/" + sd.slot + "/external-dq/out/dq.json"),
				src.ref("evaluator-private/" + sd.slot + "/external-dq/out/eligibility.json")}}); err != nil {
			return out, err
		}
		records = append(records, evalplane.RecordDQ)

		ph := evalplane.PhasesRecord{Schema: evalplane.PhasesSchema, EpisodeID: sd.odysID, WindowStart: ep.WindowStart, Faults: []evalplane.FaultPhase{},
			Disposition: sd.dataset.Decision.Disposition, Reasons: sd.dataset.Decision.Reasons, RecoveryClass: sd.dataset.Decision.RecoveryClass,
			Source: src.ref("episodes/" + sd.slot + "/run/dataset/" + sd.arenaID + ".json")}
		interval := func(r *science.PhaseRecord) *evalplane.Interval {
			if r == nil {
				return nil
			}

			return &evalplane.Interval{FromS: rel(r.Start), ToS: rel(r.End), StopReason: r.StopReason, Criterion: r.Criterion}
		}
		if p := sd.dataset.Phases; p != nil {
			ph.Baseline, ph.Observation = interval(p.Baseline), interval(p.Observation)
			for _, f := range p.Faults {
				ph.Faults = append(ph.Faults, evalplane.FaultPhase{FaultID: f.FaultID, AppliedS: relp(f.AppliedAt), ClearedS: relp(f.ClearedAt),
					Effect: interval(f.Effect), Recovery: interval(f.Recovery), RecoveryAnchor: f.RecoveryAnchor, RecoveryLabel: evalplane.RestorationLabel})
			}
		}
		if err := add(recDir+"phases.json", ph); err != nil {
			return out, err
		}
		records = append(records, evalplane.RecordPhases)

		mr := evalplane.MetricsRecord{Schema: evalplane.MetricsSchema, EpisodeID: sd.odysID, WindowStart: ep.WindowStart, StepS: sd.prom.StepS,
			Series: []evalplane.MetricSeries{}, Sources: []evalplane.SourceRef{src.ref("episodes/" + sd.slot + "/prometheus-export/SUMMARY.json"),
				src.ref("episodes/" + sd.slot + "/prometheus-export/DERIVED.json")}}
		wsec := float64(ws.UnixNano()) / 1e9
		for _, s := range sd.prom.Series {
			ms := evalplane.MetricSeries{Name: s.Name, Labels: s.Labels, TS: make([]float64, len(s.T)), V: s.V}
			for i, t := range s.T {
				ms.TS[i] = roundMS(t - wsec)
			}
			mr.Series = append(mr.Series, ms)
		}
		if err := add(recDir+"metrics.json", mr); err != nil {
			return out, err
		}
		records = append(records, evalplane.RecordMetrics)

		g := sd.guard
		gr := evalplane.GuardRecord{Schema: evalplane.GuardSchema, EpisodeID: sd.odysID, Outcome: g.Outcome, Cleanup: g.Cleanup, LedgerHead: g.LedgerHead,
			Records: g.Records, Stages: g.Stages, Ticks: []evalplane.GuardTick{}, Sources: []evalplane.SourceRef{
				src.ref("episodes/" + sd.slot + "/state/GUARD-LEDGER.jsonl"), src.ref("episodes/" + sd.slot + "/state/GUARD-RESULT.json")}}
		for _, t := range g.Ticks {
			gr.Ticks = append(gr.Ticks, evalplane.GuardTick{TS: rel(t.At), Phase: t.Phase, Observed: t.Observed, Breaching: t.Breaching})
		}
		if err := add(recDir+"guard.json", gr); err != nil {
			return out, err
		}
		records = append(records, evalplane.RecordGuard)
		sort.Strings(records)
		caseEntry.Episodes = append(caseEntry.Episodes, evalplane.CaseEpisode{EpisodeID: sd.odysID, Slot: sd.slot, Arm: arm, Records: records})

		for _, row := range cr.Slots {
			if row.Sequence == int64(sd.seq) {
				caseRec.Slots = append(caseRec.Slots, evalplane.CaseRecordSlot{Slot: sd.slot, EpisodeID: sd.odysID, ArenaEpisodeID: sd.arenaID,
					EpisodeMode: science.Str(row.EpisodeMode), Category: row.Category, Q01Outcome: science.Str(row.Q01Outcome),
					LocalResearchVerdict: row.LocalResearchVerdict, ExternalDQ: row.ExternalDQ, Unmet: row.Unmet})
			}
		}
	}
	caseEntry.ActuatorID = actuator
	if err := add("cases/"+cr.CaseID+".json", caseRec); err != nil {
		return out, fmt.Errorf("odys-export: case record: %w", err)
	}
	man := evalplane.Manifest{Schema: evalplane.EvalManifestSchema, Synthetic: kind == bundle.KindSyntheticTest, Cases: []evalplane.Case{caseEntry}}

	return out, add("EVAL-MANIFEST.json", man)
}

func roundMS(x float64) float64 { return float64(int64(x*1000+0.5*sign(x))) / 1000 }

func sign(x float64) float64 {
	if x < 0 {
		return -1
	}

	return 1
}

// worldOf projects a verified materialized world to the declared-world DTO.
func worldOf(m science.MaterializedWorld) evalplane.World { return evalplane.WorldOf(m) }
