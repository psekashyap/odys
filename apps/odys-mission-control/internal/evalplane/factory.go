package evalplane

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/approval"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/bundle"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/envelope"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/factoryeval"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/odysrec"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release/evalbind"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/science"
)

// FACTORY_V2_EPISODE evaluator partition. The evaluator server
// reads the verbatim, sealed evaluator-private sources of one Factory V2
// episode through internal/factoryeval and maps them to the Evaluator
// panels: truth (faults, targets, parameters, timing), lifecycle, phases,
// effect, recovery, eligibility, the world, the guard and the independent
// evaluator's sequence evaluation. Day 9 constructs (Q01, DQ, cases) are UNAVAILABLE
// with a reason; nothing is mapped onto them. Times are seconds from the
// Brain window start, the origin of the Brain plane.

// Factory schema and reasons.
const (
	FactoryEpisodeSchema = "odys.eval.factory-episode.v1"
	// ReasonDay9Construct answers Q01, DQ and case routes of a
	// FACTORY_V2_EPISODE bundle.
	ReasonDay9Construct = "DAY9_CONSTRUCT_NOT_APPLICABLE_TO_FACTORY_V2_EPISODE"
	// ReasonFactoryTruthRoute answers the Day 9 truth route; the episode's
	// truth is served on /factory.
	ReasonFactoryTruthRoute = "FACTORY_V2_EPISODE_TRUTH_SERVED_ON_FACTORY_ROUTE"
	// ReasonNotExported answers records a FACTORY_V2_EPISODE export does
	// not carry (the Prometheus export).
	ReasonNotExported = "NOT_EXPORTED_FOR_FACTORY_V2_EPISODE"
)

// FactoryFault is one controlled fault as sealed and journalled.
type FactoryFault struct {
	FaultID        string    `json:"fault_id"`
	ActuatorID     string    `json:"actuator_id"`
	FamilyCode     string    `json:"family_code"`
	TargetService  string    `json:"target_service"`
	ProviderKind   string    `json:"provider_kind"`
	ProviderRef    string    `json:"provider_ref"`
	RecoveryMode   string    `json:"recovery_mode"`
	RecoveryIntent string    `json:"recovery_intent"`
	Expected       string    `json:"expected"`
	Params         []Param   `json:"params"`
	OffsetS        float64   `json:"offset_s"`
	TTLS           float64   `json:"ttl_s"`
	AppliedS       *float64  `json:"applied_s"`
	RemovedS       *float64  `json:"removed_s"`
	JournalState   string    `json:"journal_state"`
	Actuation      string    `json:"actuation"`
	Recovery       string    `json:"recovery"`
	Effect         *Interval `json:"effect"`
	RecoveryPhase  *Interval `json:"recovery_phase"`
	RecoveryLabel  string    `json:"recovery_label"`
}

// FactoryEvent is one lifecycle event, window-relative.
type FactoryEvent struct {
	Seq    int     `json:"seq"`
	Kind   string  `json:"kind"`
	Phase  string  `json:"phase,omitempty"`
	Status string  `json:"status,omitempty"`
	TS     float64 `json:"t_s"`
}

// FactoryPhase is the recorded status of one lifecycle phase.
type FactoryPhase struct {
	Phase  string `json:"phase"`
	Status string `json:"status"`
}

// FactoryPostSeal is the post-seal leakage evidence of one episode on the
// evaluator origin: the sequence evaluation's own recorded verdict, the
// separately versioned LEAK-VERDICT-V2 verdict when the bundle carries one,
// and which of the two the export's post-seal gate used (Governing: the v2
// verdict when present, else the recorded one; factoryeval.PostSealOK).
type FactoryPostSeal struct {
	Governing string                  `json:"governing"`
	Statement string                  `json:"statement"`
	Recorded  FactoryPostSealRecorded `json:"recorded"`
	V2        *FactoryPostSealV2      `json:"v2"`
}

// FactoryPostSealRecorded is the evaluation's leakage_post_seal.ok, as
// recorded (null when unreadable), with the evaluator version that wrote it.
type FactoryPostSealRecorded struct {
	Version string `json:"version"`
	Schema  string `json:"schema"`
	OK      *bool  `json:"ok"`
}

// FactoryPostSealV2 is the accepted LEAK-VERDICT-V2 verdict.
type FactoryPostSealV2 struct {
	Schema             string `json:"schema"`
	RuleVersion        string `json:"rule_version"`
	OK                 bool   `json:"ok"`
	Status             string `json:"status"`
	GovernanceCoverage string `json:"governance_coverage"`
	ContentSHA256      string `json:"content_sha256"`
}

// Governing post-seal verdicts.
const (
	PostSealGoverningV2       = "LEAK-VERDICT-V2"
	PostSealGoverningRecorded = "RECORDED"
)

// factoryPostSeal labels both verdicts and states which governed.
func factoryPostSeal(p *factoryeval.Parsed) FactoryPostSeal {
	se := p.SeqEval
	ver := se.EvaluatorVersion
	if ver == "" {
		ver = "DECISION-EVAL-SEQ-v1"
	}
	ps := FactoryPostSeal{Governing: PostSealGoverningRecorded, Recorded: FactoryPostSealRecorded{Version: ver, Schema: se.Schema, OK: p.PostSeal}}
	rec := "unreadable"
	if p.PostSeal != nil {
		rec = fmt.Sprintf("ok %t", *p.PostSeal)
	}
	if v := p.PostSealV2Record; v != nil {
		ps.Governing = PostSealGoverningV2
		ps.V2 = &FactoryPostSealV2{Schema: v.Schema, RuleVersion: v.RuleVersion, OK: *v.OK, Status: v.Status,
			GovernanceCoverage: v.OutputPlane.O2.Coverage, ContentSHA256: v.ContentSHA256}
		ps.Statement = fmt.Sprintf("The export's post-seal gate used %s (%s): %s, ok %t. The %s leakage_post_seal (%s) is shown as recorded and did not decide the export.",
			v.RuleVersion, v.Schema, v.Status, *v.OK, ver, rec)
	} else {
		ps.Statement = fmt.Sprintf("The export's post-seal gate used the recorded %s leakage_post_seal (%s); the bundle carries no %s verdict.",
			ver, rec, PostSealGoverningV2)
	}

	return ps
}

// FactorySequenceEval is the independent evaluator's sequence evaluation, as recorded, bound to
// the verified decision sequence of the Brain partition.
type FactorySequenceEval struct {
	ContentSHA256       string          `json:"content_sha256"`
	Overall             string          `json:"overall"`
	Blinding            string          `json:"blinding"`
	BlindingNote        string          `json:"blinding_note"`
	SealedBeforeTruth   bool            `json:"sealed_before_truth"`
	TruthReadBeforeSeal bool            `json:"truth_read_before_seal"`
	IntakeSealedAt      string          `json:"intake_sealed_at"`
	SequenceID          string          `json:"sequence_id"`
	SequenceSHA256      string          `json:"sequence_sha256"`
	SequenceBinding     string          `json:"sequence_binding"`
	Decisions           int             `json:"decisions"`
	DecisionsBound      int             `json:"decisions_bound"`
	FinalReason         string          `json:"final_reason"`
	EvaluatorToolSHA256 string          `json:"evaluator_tool_sha256"`
	MissionControl      json.RawMessage `json:"mission_control"`
	FirstDecision       json.RawMessage `json:"first_decision"`
	FutureInformation   json.RawMessage `json:"future_information"`
	LeakagePostSeal     json.RawMessage `json:"leakage_post_seal"`
	Recovery            json.RawMessage `json:"recovery"`
	Trajectory          json.RawMessage `json:"trajectory"`
	// the 5 s versioned evaluator: its schema, version and the view it is
	// bound to (absent for v1)
	Schema           string `json:"schema,omitempty"`
	EvaluatorVersion string `json:"evaluator_version,omitempty"`
	BoundCadence     string `json:"bound_cadence,omitempty"`
	BoundViewSHA256  string `json:"bound_view_sha256,omitempty"`
	// PostSeal shows both post-seal verdicts, each labelled with its
	// version, and which one governed the export (P5)
	PostSeal FactoryPostSeal `json:"post_seal"`
}

// FactoryEpisodeView is /api/v1/evaluator/episodes/{ep}/factory.
type FactoryEpisodeView struct {
	Schema         string `json:"schema"`
	EpisodeID      string `json:"episode_id"`
	ArenaEpisodeID string `json:"arena_episode_id"`
	ExperimentID   string `json:"experiment_id"`
	ExecutionMode  string `json:"execution_mode"`
	Outcome        string `json:"outcome"`
	WorkflowStatus string `json:"workflow_status"`
	Profile        string `json:"profile"`
	Seed           string `json:"seed"`
	DataLabel      string `json:"data_label"`
	WindowStart    string `json:"window_start"`
	WindowS        float64 `json:"window_s"`
	// BrainPlane5s is the dual-cadence Brain plane as the dataset record
	// states it (ARCHIVED and exported, or the recorded reason there is no
	// exported 5 s view); EpisodeID5s the opaque Brain episode of the
	// exported BRAIN_5S projection, which the evaluator routes also serve.
	BrainPlane5s *factoryeval.Plane5s `json:"brain_plane_5s,omitempty"`
	EpisodeID5s  string               `json:"episode_id_5s,omitempty"`
	// EvidenceLabel is the export's provenance label of the evidence source
	EvidenceLabel string `json:"evidence_label,omitempty"`
	// BrainViewSHA256 is the archive's 15 s view (the dataset record's
	// brainview_sha256), kept visible as provenance beside the view a 5 s
	// evaluation is bound to
	BrainViewSHA256 string `json:"brainview_sha256"`
	Scenario     struct {
		Scenario       string          `json:"scenario"`
		Key            string          `json:"key"`
		Families       []string        `json:"families"`
		Compound       json.RawMessage `json:"compound"`
		CampaignID     string          `json:"campaign_id"`
		CampaignResult string          `json:"campaign_result"`
		Attempt        int             `json:"attempt"`
		PackKind       string          `json:"pack_kind"`
	} `json:"scenario"`
	Faults                    []FactoryFault `json:"faults"`
	Lifecycle                 []FactoryEvent `json:"lifecycle"`
	Phases                    []FactoryPhase `json:"phases"`
	Verdict                   factoryeval.Verdict `json:"verdict"`
	EpisodeResult             string         `json:"episode_result"`
	FaultManifestation        string         `json:"fault_manifestation"`
	CleanupStatus             string         `json:"cleanup_status"`
	GuardCleanupVerified      bool           `json:"guard_cleanup_verified"`
	RestorationRole           string         `json:"restoration_role"`
	BrainRemediationUnderTest string         `json:"brain_remediation_under_test"`
	RemediationStatus         string         `json:"remediation_status"`
	RemediationReason         string         `json:"remediation_reason"`
	DatasetDisposition        string         `json:"dataset_disposition"`
	DatasetReasons            []string       `json:"dataset_reasons"`
	TrainingEligibility       string         `json:"training_eligibility"`
	ScientificQualification   string         `json:"scientific_qualification"`
	Q01                       string         `json:"q01"`
	DQ                        string         `json:"dq"`
	SequenceEvaluation        *FactorySequenceEval `json:"sequence_evaluation"`
	Governance                *struct {
		SequenceID    string `json:"sequence_id"`
		ContentSHA256 string `json:"content_sha256"`
		LedgerHead    string `json:"ledger_head"`
	} `json:"governance"`
	Sources []SourceRef `json:"sources"`
}

// factoryState is the loaded factory episode.
type factoryState struct {
	parsed *factoryeval.Parsed
	view   FactoryEpisodeView
	sha    string // EVAL-MANIFEST sha of the lifecycle source
}

// factoryBrainEpisodes: the Brain partition holds exactly the episode's
// projections: its 15 s one and, for a dual-cadence export, its BRAIN_5S one
// (named the same way by both manifests).
func factoryBrainEpisodes(bm bundle.BrainManifest, fm *FactoryManifest) bool {
	if fm.EpisodeID5s == "" {
		return bm.Episode5s == "" && len(bm.Episodes) == 1 && bm.Episodes[0] == fm.EpisodeID
	}
	if bm.Episode5s != fm.EpisodeID5s || !episodeIDPattern.MatchString(fm.EpisodeID5s) || fm.EpisodeID5s == fm.EpisodeID || len(bm.Episodes) != 2 {
		return false
	}
	want := []string{fm.EpisodeID, fm.EpisodeID5s}
	sort.Strings(want)

	return bm.Episodes[0] == want[0] && bm.Episodes[1] == want[1]
}

// withheldReasons are the exporter's reasons for withholding an ARCHIVED 5 s
// view (internal/export).
var withheldReasons = map[string]bool{"PACK_REFUSED": true, "PACK_NOT_NAMED_BY_RECORD": true, "PACK_NO_5S_VIEW": true,
	"POST_SEAL_NOT_VERIFIED": true}

// FactoryEpisodeIDs are the Brain episodes a FACTORY_V2_EPISODE bundle
// places, sorted: its 15 s projection and, for a dual-cadence export, its
// BRAIN_5S projection. A release binds them all.
func FactoryEpisodeIDs(fm *FactoryManifest) []string {
	ids := []string{fm.EpisodeID}
	if fm.EpisodeID5s != "" {
		ids = append(ids, fm.EpisodeID5s)
		sort.Strings(ids)
	}

	return ids
}

// openFactory loads the FACTORY_V2_EPISODE evaluator partition.
func (s *Store) openFactory(ep *bundle.Partition, bm bundle.BrainManifest, set *odysrec.Set) error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: FACTORY_V2_EPISODE: %s", bundle.ErrInvalid, fmt.Sprintf(format, args...))
	}
	fm := s.manifest.Factory
	switch {
	case fm == nil || len(s.manifest.Cases) != 0:
		return bad("the manifest must place one episode and no case")
	case bm.ExportKind != bundle.ExportKindFactoryEpisode || !factoryBrainEpisodes(bm, fm):
		return bad("the Brain partition does not hold exactly this episode")
	case !episodeIDPattern.MatchString(fm.EpisodeID) || !episodeIDPattern.MatchString(fm.ArenaEpisodeID):
		return bad("episode ids")
	case fm.EvidenceClass != "" && fm.EvidenceClass != odysrec.EvidenceClassReshaped:
		return bad("evidence class %q", fm.EvidenceClass)
	}
	read := func(role string, required bool) ([]byte, SourceRef, error) {
		rel, ok := fm.Sources[role]
		if !ok {
			if required {
				return nil, SourceRef{}, bad("source %s missing", role)
			}
			return nil, SourceRef{}, nil
		}
		if !strings.HasPrefix(rel, "factory/") && !strings.HasPrefix(rel, "odys/") {
			return nil, SourceRef{}, bad("source %s path", role)
		}
		b, sha, err := ep.Read(rel)
		if err != nil {
			return nil, SourceRef{}, fmt.Errorf("%w: %s: %w", bundle.ErrInvalid, rel, err)
		}

		return b, SourceRef{Path: rel, SHA256: sha, Schema: role}, nil
	}
	var refs []SourceRef
	src := factoryeval.Sources{Journals: map[string][]byte{}, TruthSeal: fm.TruthSeal}
	for role, dst := range map[string]*[]byte{"lifecycle": &src.Lifecycle, "events": &src.Events, "stage_sums": &src.StageSums, "truth": &src.Truth,
		"dataset": &src.Dataset, "scenario": &src.Scenario} {
		b, ref, err := read(role, true)
		if err != nil {
			return err
		}
		*dst = b
		refs = append(refs, ref)
	}
	for role, dst := range map[string]*[]byte{"guard_ledger": &src.GuardLedger, "guard_result": &src.GuardResult,
		"odys:eval-seq/SEQUENCE-EVALUATION.json": &src.SeqEval, "odys:eval-seq/INTAKE.json": &src.Intake,
		"odys:" + factoryeval.PostSealV2Member:         &src.PostSealV2,
		"odys:governance-seq/SEQUENCE-GOVERNANCE.json": &src.GovSequence} {
		b, ref, err := read(role, false)
		if err != nil {
			return err
		}
		if b != nil {
			*dst = b
			refs = append(refs, ref)
		}
	}
	if rel, ok := fm.Sources["world"]; ok {
		b, ref, err := read("world", true)
		if err != nil {
			return err
		}
		src.World = b
		src.WorldDigest = strings.TrimSuffix(strings.TrimPrefix(rel, "factory/run/world-"), ".json")
		refs = append(refs, ref)
	}
	for role := range fm.Sources {
		if id, ok := strings.CutPrefix(role, "journal:"); ok {
			b, ref, err := read(role, true)
			if err != nil {
				return err
			}
			src.Journals[id] = b
			refs = append(refs, ref)
		}
	}
	p, err := factoryeval.Parse(src, factoryeval.Expect{EpisodeID: fm.ArenaEpisodeID, ArchiveSHA256: fm.ArchiveSHA256, BrainViewSHA256: fm.BrainViewSHA256,
		BrainView5sSHA256: fm.BrainView5sSHA256})
	if err != nil {
		return fmt.Errorf("%w: %w", bundle.ErrInvalid, err)
	}
	// dual-cadence: the bundle holds the 5 s projection only when the
	// dataset record names the archive's 5 s view ARCHIVED and the pack
	// exported it; an ARCHIVED view the pack did not export is withheld,
	// with the reason recorded
	switch {
	case p.SeqEval != nil && p.PostSealV2 == nil && !p.PostSealOK():
		// LOW-6: the export gate refuses a governing recorded verdict that is not
		// ok (ok:false or unreadable); a bundle holding one (for example with its
		// v2 member stripped and resealed) is not served and never mislabelled
		return bad("the governing post-seal verdict (the recorded leakage_post_seal, no %s verdict) is not ok:true", factoryeval.PostSealV2Schema)
	case p.PostSealV2 != nil && !*p.PostSealV2:
		// P5: a bound LEAK-VERDICT-V2 verdict ok:false (LEAK or NOT_VERIFIED) is never served
		return bad("the separately versioned post-seal verdict (%s) is ok:false (%s)", factoryeval.PostSealV2Schema, p.PostSealV2Record.Status)
	case fm.EpisodeID5s != "" && !p.PostSealCovers5s(fm.BrainView5sSHA256):
		return bad("a 5 s projection without lane D's post-seal leakage verdict ok:true on that 5 s view (R-1, R-2)")
	case fm.EpisodeID5s != "" && (!p.Plane5s.Exported || fm.BrainView5sWithheld != ""):
		return bad("a 5 s projection that the dataset record (%q) or the pack (%q) does not allow", p.Plane5s.Status, fm.BrainView5sWithheld)
	case fm.EpisodeID5s == "" && p.Plane5s.Exported && !withheldReasons[fm.BrainView5sWithheld]:
		return bad("the dataset record names the 5 s view ARCHIVED, but the bundle neither projects it nor records why (%q)", fm.BrainView5sWithheld)
	case fm.EpisodeID5s == "" && !p.Plane5s.Exported && fm.BrainView5sWithheld != "":
		return bad("a withheld 5 s view the dataset record does not name")
	}
	sort.Slice(refs, func(i, j int) bool { return refs[i].Path < refs[j].Path })
	v, err := factoryView(p, fm, refs, s.Synthetic)
	if err != nil {
		return err
	}
	// the independent evaluator's evaluation scores exactly the verified sequence and decisions
	// of the Brain partition
	if se := p.SeqEval; se != nil {
		if set == nil {
			return bad("a sequence evaluation needs the bundle's verified ODYS records")
		}
		id, _, ok := set.SequenceSeal(se.Sequence.ContentSHA256)
		if !ok || id != se.Sequence.SequenceID {
			return bad("the sequence evaluation does not score a verified decision sequence of this bundle")
		}
		bound := 0
		for _, d := range se.Decisions {
			if did, _, ok := set.DecisionSeal(d.ContentSHA256); ok && did == d.DecisionID {
				bound++
			}
		}
		if bound != len(se.Decisions) {
			return bad("the sequence evaluation scores %d decisions, %d of them verified in this bundle", len(se.Decisions), bound)
		}
		// MEDIUM-1: and exactly the verified sequence's decisions, n_decisions included
		n, found := set.SequenceDecisions(se.Sequence.ContentSHA256)
		if err := p.CheckDecisionCount(n, found, set.DecisionRecords()); err != nil {
			return bad("%v", err)
		}
		if err := p.CheckGovSequence(set.SequenceIdentity(se.Sequence.ContentSHA256)); err != nil { // M4
			return bad("%v", err)
		}
		v.SequenceEvaluation.SequenceBinding, v.SequenceEvaluation.DecisionsBound = "BOUND", bound
	}
	s.factory = &factoryState{parsed: p, view: v, sha: refs[0].SHA256}
	ws := p.Dataset.WindowStart
	e := Episode{Schema: FactoryEpisodeSchema, EpisodeID: fm.EpisodeID, OriginKind: map[bool]string{true: "SYNTHETIC_FIXTURE", false: "SEALED_ARCHIVE"}[s.Synthetic],
		WindowStart: ws.UTC().Format(time.RFC3339Nano)}
	if p.World != nil {
		e.World = WorldOf(*p.World)
	}
	s.eps[fm.EpisodeID] = &evalEpisode{ep: e, sha: s.factory.sha}
	// the phases and guard panels take the existing records, mapped from
	// the dataset record and the verified guard ledger
	s.records = map[string]map[string]loadedRecord{fm.EpisodeID: {}}
	rel := func(t time.Time) float64 { return t.Sub(ws).Seconds() }
	relp := func(t time.Time) *float64 {
		if t.IsZero() {
			return nil
		}
		x := rel(t)

		return &x
	}
	interval := func(r *science.PhaseRecord) *Interval {
		if r == nil {
			return nil
		}

		return &Interval{FromS: rel(r.Start), ToS: rel(r.End), StopReason: r.StopReason, Criterion: r.Criterion}
	}
	ds := p.Dataset
	ph := PhasesRecord{Schema: PhasesSchema, EpisodeID: fm.EpisodeID, WindowStart: e.WindowStart, Faults: []FaultPhase{},
		Disposition: ds.Decision.Disposition, Reasons: ds.Decision.Reasons, RecoveryClass: ds.Decision.RecoveryClass,
		Source: SourceRef{Path: fm.Sources["dataset"], SHA256: ep.Sealed(fm.Sources["dataset"]), Schema: science.DatasetManifestSchema}}
	ph.Baseline, ph.Observation = interval(ds.Phases.Baseline), interval(ds.Phases.Observation)
	for _, f := range ds.Phases.Faults {
		ph.Faults = append(ph.Faults, FaultPhase{FaultID: f.FaultID, AppliedS: relp(f.AppliedAt), ClearedS: relp(f.ClearedAt), Effect: interval(f.Effect),
			Recovery: interval(f.Recovery), RecoveryAnchor: f.RecoveryAnchor, RecoveryLabel: RestorationLabel})
	}
	s.records[fm.EpisodeID][RecordPhases] = loadedRecord{data: ph, schema: PhasesSchema, sha: ph.Source.SHA256}
	if g := p.Guard; g != nil {
		gr := GuardRecord{Schema: GuardSchema, EpisodeID: fm.EpisodeID, Outcome: g.Outcome, Cleanup: g.Cleanup, LedgerHead: g.LedgerHead,
			Records: g.Records, Stages: g.Stages, Ticks: []GuardTick{}, Sources: []SourceRef{
				{Path: fm.Sources["guard_ledger"], SHA256: ep.Sealed(fm.Sources["guard_ledger"]), Schema: science.GuardLedgerSchema},
				{Path: fm.Sources["guard_result"], SHA256: ep.Sealed(fm.Sources["guard_result"]), Schema: science.GuardResultSchema}}}
		for _, t := range g.Ticks {
			gr.Ticks = append(gr.Ticks, GuardTick{TS: rel(t.At), Phase: t.Phase, Observed: t.Observed, Breaching: t.Breaching})
		}
		s.records[fm.EpisodeID][RecordGuard] = loadedRecord{data: gr, schema: GuardSchema, sha: gr.Sources[0].SHA256}
	}
	// dual-cadence: the BRAIN_5S projection is the same Factory episode, so
	// the evaluator routes resolve its opaque id to the same records
	if fm.EpisodeID5s != "" {
		s.eps[fm.EpisodeID5s] = s.eps[fm.EpisodeID]
		s.records[fm.EpisodeID5s] = s.records[fm.EpisodeID]
	}

	return nil
}

// factoryView maps a verified episode to the panel DTO. Only named fields
// are mapped: no host path of the producers' records is copied.
func factoryView(p *factoryeval.Parsed, fm *FactoryManifest, refs []SourceRef, synthetic bool) (FactoryEpisodeView, error) {
	l, ds, t := p.Lifecycle, p.Dataset, p.Truth
	ws := ds.WindowStart
	rel := func(x time.Time) float64 { return x.Sub(ws).Seconds() }
	relp := func(x time.Time) *float64 {
		if x.IsZero() {
			return nil
		}
		r := rel(x)

		return &r
	}
	v := FactoryEpisodeView{Schema: FactoryEpisodeSchema, EpisodeID: fm.EpisodeID, ArenaEpisodeID: fm.ArenaEpisodeID, ExperimentID: l.ExperimentID,
		ExecutionMode: l.ExecutionMode, Outcome: l.Outcome, WorkflowStatus: l.WorkflowStatus, Profile: l.Profile.ProfileID, Seed: l.Seed.String(),
		WindowStart: ws.UTC().Format(time.RFC3339Nano), WindowS: ds.WindowEnd.Sub(ws).Seconds(), Verdict: l.Verdict,
		EpisodeResult: l.EpisodeResult.Result, FaultManifestation: l.EpisodeResult.FaultManifestation, CleanupStatus: l.Cleanup.Status,
		GuardCleanupVerified: l.Cleanup.GuardCleanupVerified, RestorationRole: "EXPERIMENT_RESTORATION",
		RemediationStatus: l.Remediation.Result.Status, RemediationReason: l.Remediation.Result.Reason,
		DatasetDisposition: ds.Decision.Disposition, DatasetReasons: ds.Decision.Reasons, TrainingEligibility: l.Verdict.TrainingEligibility,
		ScientificQualification: l.Verdict.ScientificQualification, Q01: ReasonDay9Construct, DQ: ReasonDay9Construct,
		Faults: []FactoryFault{}, Lifecycle: []FactoryEvent{}, Phases: []FactoryPhase{}, Sources: refs}
	v.EvidenceLabel, v.BrainViewSHA256 = fm.EvidenceLabel, fm.BrainViewSHA256
	if p.Plane5s.Status != "" {
		pl := p.Plane5s
		pl.Exported = fm.EpisodeID5s != ""
		pl.Withheld, pl.WithheldReason = fm.BrainView5sWithheld, fm.BrainView5sWithheldReason
		v.BrainPlane5s, v.EpisodeID5s = &pl, fm.EpisodeID5s
	}
	v.BrainRemediationUnderTest = "NO"
	if l.Remediation.Mode || l.FactoryAutoRemediation {
		v.BrainRemediationUnderTest = "FACTORY_AUTO_REMEDIATION_ON"
	}
	v.DataLabel = "REPLAY OF FRESH LIVE EXPERIMENT"
	switch {
	case fm.EvidenceClass == odysrec.EvidenceClassReshaped:
		// a reshaped qualification-store episode is never a fresh live experiment
		v.DataLabel = odysrec.LabelReshaped
	case p.Scenario.PackKind != "CAMPAIGN":
		v.DataLabel = "REPLAY (development)"
	}
	if synthetic {
		v.DataLabel = "SYNTHETIC TEST FIXTURE"
	}
	if v.Verdict.Failures == nil {
		v.Verdict.Failures = []string{}
	}
	if v.Verdict.Missing == nil {
		v.Verdict.Missing = []string{}
	}
	if v.DatasetReasons == nil {
		v.DatasetReasons = []string{}
	}
	se := p.Scenario.Entry
	v.Scenario.Scenario, v.Scenario.Key, v.Scenario.Families, v.Scenario.Compound = se.Scenario, se.Key, se.Families, se.Compound
	v.Scenario.CampaignID, v.Scenario.CampaignResult, v.Scenario.Attempt, v.Scenario.PackKind = se.CampaignID, se.CampaignResult, se.Attempt, p.Scenario.PackKind
	if len(v.Scenario.Compound) == 0 {
		v.Scenario.Compound = json.RawMessage("null")
	}
	// the actuator a fault was admitted under, as the dataset's remediation
	// section records it (never inferred)
	actuators := map[string]string{}
	if len(p.DatasetRemediation) > 0 {
		var rem struct {
			Faults []struct {
				FaultID  string `json:"fault_id"`
				Decision struct {
					ActuatorID string `json:"actuator_id"`
				} `json:"decision"`
			} `json:"faults"`
		}
		if json.Unmarshal(p.DatasetRemediation, &rem) == nil {
			for _, f := range rem.Faults {
				actuators[f.FaultID] = f.Decision.ActuatorID
			}
		}
	}
	family := ""
	if len(l.Steps) == 1 && len(t.Faults) == 1 {
		family = l.Steps[0].Family
	}
	journals := map[string]science.JournalRecord{}
	for _, j := range p.Journals {
		journals[j.FaultID] = j
	}
	phases := map[string]science.FaultPhases{}
	for _, f := range ds.Phases.Faults {
		phases[f.FaultID] = f
	}
	interval := func(r *science.PhaseRecord) *Interval {
		if r == nil {
			return nil
		}

		return &Interval{FromS: rel(r.Start), ToS: rel(r.End), StopReason: r.StopReason, Criterion: r.Criterion}
	}
	for _, f := range t.Faults {
		j := journals[f.FaultID]
		ff := FactoryFault{FaultID: f.FaultID, ActuatorID: actuators[f.FaultID], FamilyCode: family, TargetService: f.Target.Service,
			ProviderKind: f.Target.ProviderKind, ProviderRef: f.Target.ProviderRef, RecoveryMode: f.RecoveryMode, RecoveryIntent: j.RecoveryIntent,
			Expected: f.Expected, Params: []Param{}, OffsetS: float64(f.OffsetNS) / 1e9, TTLS: float64(f.TTLNS) / 1e9, AppliedS: relp(j.AppliedAt),
			RemovedS: relp(j.RemovedAt), JournalState: j.State, Actuation: j.Actuation, Recovery: j.Recovery, RecoveryLabel: RestorationLabel}
		for _, pr := range f.Params {
			ff.Params = append(ff.Params, Param{Name: pr.Name, Value: float64(pr.Value)})
		}
		if fp, ok := phases[f.FaultID]; ok {
			ff.Effect, ff.RecoveryPhase = interval(fp.Effect), interval(fp.Recovery)
		}
		v.Faults = append(v.Faults, ff)
	}
	for _, e := range append(append([]factoryeval.Event(nil), p.Events...), p.EventsTail...) {
		v.Lifecycle = append(v.Lifecycle, FactoryEvent{Seq: e.Seq, Kind: e.Kind, Phase: e.Phase, Status: e.Status, TS: rel(e.At)})
	}
	names := make([]string, 0, len(l.Phases))
	for n := range l.Phases {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		var st struct {
			Status string `json:"status"`
		}
		_ = json.Unmarshal(l.Phases[n], &st)
		v.Phases = append(v.Phases, FactoryPhase{Phase: n, Status: st.Status})
	}
	if se := p.SeqEval; se != nil {
		v.SequenceEvaluation = &FactorySequenceEval{ContentSHA256: se.ContentSHA256, Overall: se.Overall, Blinding: se.Blinding, BlindingNote: se.BlindingNote,
			SealedBeforeTruth: se.SealedBeforeTruth, SequenceID: se.Sequence.SequenceID, SequenceSHA256: se.Sequence.ContentSHA256,
			SequenceBinding: "UNBOUND", Decisions: len(se.Decisions), FinalReason: se.Sequence.FinalReason, EvaluatorToolSHA256: se.EvaluatorTool,
			MissionControl: redactRaw(se.MissionControl), FirstDecision: redactRaw(se.FirstDecision), FutureInformation: redactRaw(se.FutureInformation),
			LeakagePostSeal: redactRaw(se.LeakagePostSeal), Recovery: redactRaw(se.Recovery), Trajectory: redactRaw(se.Trajectory)}
		if in := p.Intake; in != nil {
			v.SequenceEvaluation.TruthReadBeforeSeal, v.SequenceEvaluation.IntakeSealedAt = in.TruthReadBeforeSeal, in.SealedAt
		}
		v.SequenceEvaluation.PostSeal = factoryPostSeal(p)
		if se.Schema == factoryeval.SequenceEval5sSchema && se.ViewBinding != nil {
			v.SequenceEvaluation.Schema, v.SequenceEvaluation.EvaluatorVersion = se.Schema, se.EvaluatorVersion
			v.SequenceEvaluation.BoundCadence, v.SequenceEvaluation.BoundViewSHA256 = se.ViewBinding.BoundCadence, se.ViewBinding.BoundSHA256
		}
	}
	if g := p.GovSequence; g != nil {
		v.Governance = &struct {
			SequenceID    string `json:"sequence_id"`
			ContentSHA256 string `json:"content_sha256"`
			LedgerHead    string `json:"ledger_head"`
		}{g.SequenceID, g.ContentSHA256, g.LedgerHead}
	}

	return v, nil
}

// redactRaw drops host paths from a recorded JSON value (the evaluator
// shows records as recorded, without the producer's home directories).
func redactRaw(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return json.RawMessage("null")
	}

	return json.RawMessage(Redact(string(raw)))
}

func (s *Store) factoryH(w http.ResponseWriter, _ *http.Request, e *evalEpisode) {
	if s.factory == nil || e.ep.EpisodeID != s.factory.view.EpisodeID {
		envelope.Write(w, http.StatusOK, envelope.Unavailable("NOT_A_FACTORY_V2_EPISODE_BUNDLE"))
		return
	}
	envelope.Write(w, http.StatusOK, envelope.OK(s.state(), envelope.Source{Kind: s.src(), Schema: FactoryEpisodeSchema, SHA256: s.factory.sha}, s.factory.view))
}

// verifyFactoryApproval re-verifies a FACTORY_V2_EPISODE approval at serve
// time: signature against the anchor, identity as recorded, classification,
// oracle revision, the episode, archive, run directory and dataset record
// digests, and the consumed sources.
func (s *Store) verifyFactoryApproval(ep *bundle.Partition) error {
	bad := func(why string) error { return fmt.Errorf("%w: APPROVAL.json %s", bundle.ErrInvalid, why) }
	raw, sha, err := ep.Read("APPROVAL.json")
	if err != nil {
		return bad("missing")
	}
	if sha != s.export.Approval.ApprovalSHA256 {
		return bad("differs from the approval the exporter verified")
	}
	if s.anchor == nil {
		return nil
	}
	v, err := s.anchor.VerifyFactoryAttestation(raw, s.now())
	if err != nil {
		return bad("does not verify against the trust anchor: " + err.Error())
	}
	a, fm := s.export.Approval, s.manifest.Factory
	switch {
	case v.Key.KeyID != a.KeyID || v.Key.Purpose != a.KeyPurpose || v.Approval.ApprovalID != a.ApprovalID || v.Approval.Operator != a.Operator ||
		v.Approval.ExpiresAt != a.ExpiresAt:
		return bad("identity differs from the recorded approval (key, purpose, id, operator or expiry)")
	case v.Approval.Policy.ClassificationSHA256 != s.export.ClassificationSHA:
		return bad("approves a classification other than the one the export used")
	case s.export.Oracle.Status == "PASS" && v.Approval.Policy.OracleArenaRevision != s.export.Oracle.ArenaRevision:
		return bad("approves an oracle arena revision other than the one recorded")
	case v.Approval.EpisodeID != fm.ArenaEpisodeID || v.Approval.ArchiveSHA256 != fm.ArchiveSHA256:
		return bad("approves another episode or archive")
	case len(s.export.Archives) != 1 || s.export.Archives[0].ArchiveSHA256 != fm.ArchiveSHA256 || s.export.Archives[0].EpisodeID != fm.EpisodeID:
		return bad("the provenance does not record exactly this archive")
	case v.Approval.RunDirSHA256 != ep.Sealed(fm.Sources["stage_sums"]) || v.Approval.DatasetRecordSHA256 != ep.Sealed(fm.Sources["dataset"]):
		return bad("approves another run directory or dataset record")
	}
	recorded := make([]approval.SourceDigest, 0, len(s.export.Sources))
	for _, r := range s.export.Sources {
		recorded = append(recorded, approval.SourceDigest{Path: r.Path, SHA256: r.SHA256})
	}
	if d := approval.DiffConsumed(v.Approval.ConsumedSources, recorded); d != "" {
		return bad("binds consumed sources other than the provenance records: " + d)
	}
	s.factoryApproved = v

	return nil
}

// factoryProvenanceDisclosures replace the Day 9 disclosures for a
// FACTORY_V2_EPISODE bundle.
var factoryProvenanceDisclosures = []string{
	"FACTORY_V2_EPISODE: one sealed Factory V2 campaign episode, shown as a replay of a sealed run (REPLAY OF FRESH LIVE EXPERIMENT, or REPLAY OF RESHAPED EPISODES (NOT AN INSTALLED RELEASE) when the export declares a reshaped source), never as LIVE.",
	"Scientific admission, external data-quality validation and the case records of the earlier single-VM lab do not exist for a Factory V2 episode: they are UNAVAILABLE, never mapped.",
	"Training eligibility, scientific qualification and the dataset disposition are shown as the Factory recorded them; none is recomputed.",
	"Recovery is the Factory's EXPERIMENT_RESTORATION (bounded fault removal and verified cleanup); no Brain remediation was executed.",
	"The sequence evaluation is development evidence as recorded (its blinding is stated); it is bound to the verified decision sequence of this bundle.",
	"Reviews are independent AI-agent reviews; there is no human code review.",
}

// factoryFacts is Facts for a FACTORY_V2_EPISODE bundle. A release binding
// names a case; a Factory V2 episode has none, so the binding's case_id is
// the arena episode id the approval binds (release mode is not exercised
// offline).
func (s *Store) factoryFacts() (evalbind.Facts, error) {
	if s.export == nil || s.factoryApproved == nil {
		return evalbind.Facts{}, fmt.Errorf("%w: facts need provenance and a verified approval", bundle.ErrInvalid)
	}
	o := s.export.Oracle

	return evalbind.Facts{CaseID: s.manifest.Factory.ArenaEpisodeID, EpisodeIDs: FactoryEpisodeIDs(s.manifest.Factory), ProvenanceSHA256: s.exportSHA,
		ApprovalSHA256: s.factoryApproved.SHA256, ApprovalID: s.factoryApproved.Approval.ApprovalID, ApprovalKeyID: s.factoryApproved.Key.KeyID,
		ApprovalAnchorSHA256: s.anchorSHA, ClassificationSHA256: s.export.ClassificationSHA,
		Oracle: evalbind.Oracle{ArenaRevision: o.ArenaRevision, ArenaTree: o.ArenaTree, OracleRecordSHA256: o.RecordSHA256,
			EpisodeInspectSHA256: o.Binaries["episode-inspect"], EpisodeArchiveSHA256: o.Binaries["episode-archive"],
			ParityStatus: o.Status, ParityResultSHA256: o.ResultsSHA256}}, nil
}
