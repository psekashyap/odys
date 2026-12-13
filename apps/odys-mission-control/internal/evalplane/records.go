package evalplane

import (
	"encoding/json"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/science"
)

// Scientific record schemas exported by odys-export (G2). Each record is
// evaluator-private, carries its source digests, and holds the producer's
// recorded results: ODYS never recomputes a scientific outcome.
const (
	RecordQ01        = "q01"
	RecordDQ         = "dq"
	RecordPhases     = "phases"
	RecordMetrics    = "metrics"
	RecordGuard      = "guard"
	Q01Schema        = "odys.eval.q01.v1"
	DQSchema         = "odys.eval.dq.v1"
	PhasesSchema     = "odys.eval.phases.v1"
	MetricsSchema    = "odys.eval.metrics.v1"
	GuardSchema      = "odys.eval.guard.v1"
	CaseSchema       = "odys.eval.case.v1"
	ProvenanceSchema = "odys.eval.provenance.v1"

	// RestorationLabel is how harness recovery is always named.
	RestorationLabel = "Experiment restoration (harness)"
)

// RecordSchemas maps a record kind to its schema id.
var RecordSchemas = map[string]string{RecordQ01: Q01Schema, RecordDQ: DQSchema, RecordPhases: PhasesSchema, RecordMetrics: MetricsSchema, RecordGuard: GuardSchema}

// SourceRef names the evidence file a record was taken from: a path
// relative to the authorized evidence root, its digest and the parser
// schema that accepted it.
type SourceRef struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Schema string `json:"schema"`
}

// Q01Record is evaluator/records/<ep>/q01.json.
type Q01Record struct {
	Schema    string      `json:"schema"`
	EpisodeID string      `json:"episode_id"`
	Verdict   science.Q01 `json:"verdict"`
	Source    SourceRef   `json:"source"`
}

// DQRecord is evaluator/records/<ep>/dq.json.
type DQRecord struct {
	Schema    string      `json:"schema"`
	EpisodeID string      `json:"episode_id"`
	DQ        science.DQ  `json:"dq"`
	Sources   []SourceRef `json:"sources"`
}

// Interval is a recorded phase, relative to the Brain window start.
type Interval struct {
	FromS      float64 `json:"from_s"`
	ToS        float64 `json:"to_s"`
	StopReason string  `json:"stop_reason"`
	Criterion  string  `json:"criterion,omitempty"`
}

// FaultPhase is the measured effect and the harness restoration of one fault.
type FaultPhase struct {
	FaultID        string    `json:"fault_id"`
	AppliedS       *float64  `json:"applied_s"`
	ClearedS       *float64  `json:"cleared_s"`
	Effect         *Interval `json:"effect"`
	Recovery       *Interval `json:"recovery"`
	RecoveryAnchor string    `json:"recovery_anchor,omitempty"`
	RecoveryLabel  string    `json:"recovery_label"`
}

// PhasesRecord is evaluator/records/<ep>/phases.json (dataset manifest phases).
type PhasesRecord struct {
	Schema        string       `json:"schema"`
	EpisodeID     string       `json:"episode_id"`
	WindowStart   string       `json:"window_start"`
	Baseline      *Interval    `json:"baseline"`
	Observation   *Interval    `json:"observation"`
	Faults        []FaultPhase `json:"faults"`
	Disposition   string       `json:"disposition"`
	Reasons       []string     `json:"reasons"`
	RecoveryClass string       `json:"recovery_class,omitempty"`
	Source        SourceRef    `json:"source"`
}

// MetricSeries is one Prometheus-derived series in window-relative time.
type MetricSeries struct {
	Name   string            `json:"name"`
	Labels map[string]string `json:"labels"`
	TS     []float64         `json:"t_s"`
	V      []*float64        `json:"v"`
}

// MetricsRecord is evaluator/records/<ep>/metrics.json (stage export, 5 s).
type MetricsRecord struct {
	Schema      string         `json:"schema"`
	EpisodeID   string         `json:"episode_id"`
	WindowStart string         `json:"window_start"`
	StepS       float64        `json:"step_s"`
	Series      []MetricSeries `json:"series"`
	Sources     []SourceRef    `json:"sources"`
}

// GuardTick is a guard TICK row in window-relative time.
type GuardTick struct {
	TS        float64            `json:"t_s"`
	Phase     string             `json:"phase"`
	Observed  map[string]float64 `json:"observed"`
	Breaching []string           `json:"breaching"`
}

// GuardRecord is evaluator/records/<ep>/guard.json.
type GuardRecord struct {
	Schema     string      `json:"schema"`
	EpisodeID  string      `json:"episode_id"`
	Outcome    string      `json:"outcome"`
	Cleanup    bool        `json:"cleanup_verified"`
	LedgerHead string      `json:"ledger_head_sha256"`
	Records    int         `json:"records"`
	Stages     []string    `json:"stages"`
	Ticks      []GuardTick `json:"ticks"`
	Sources    []SourceRef `json:"sources"`
}

// CaseRecordSlot is one slot of a case as CASE-RESULT recorded it.
type CaseRecordSlot struct {
	Slot                 string          `json:"slot"`
	EpisodeID            string          `json:"episode_id"`
	ArenaEpisodeID       string          `json:"arena_episode_id"`
	EpisodeMode          string          `json:"episode_mode"`
	Category             string          `json:"category"`
	Q01Outcome           string          `json:"q01_outcome,omitempty"`
	LocalResearchVerdict json.RawMessage `json:"local_research_verdict"`
	ExternalDQ           json.RawMessage `json:"external_dq"`
	Unmet                json.RawMessage `json:"unmet"`
}

// CaseRecord is evaluator/cases/<case>.json. LOCAL_RESEARCH_TRAINABLE is a
// recorded local-research category; canonical admission is a separate
// catalogue fact and is never inferred from it.
type CaseRecord struct {
	Schema             string              `json:"schema"`
	CaseID             string              `json:"case_id"`
	Campaign           string              `json:"campaign"`
	Family             string              `json:"family"`
	Code               string              `json:"code"`
	Release            string              `json:"release"`
	Verdict            string              `json:"verdict"`
	Halt               json.RawMessage     `json:"halt"`
	Slots              []CaseRecordSlot    `json:"slots"`
	CanonicalAdmission string              `json:"canonical_admission"`
	Disclosure         *science.Disclosure `json:"disclosure,omitempty"`
	Sources            []SourceRef         `json:"sources"`
}

// Check is one verification the exporter performed.
type Check struct {
	Check  string `json:"check"`
	Result string `json:"result"`
	Detail string `json:"detail,omitempty"`
}

// ArchiveProvenance is one verified CP6 archive.
type ArchiveProvenance struct {
	EpisodeID      string `json:"episode_id"`
	ArenaEpisodeID string `json:"arena_episode_id"`
	ArchiveSHA256  string `json:"archive_sha256"`
	TruthSeal      string `json:"truth_seal"`
	BrainViewSHA   string `json:"brainview_sha256"`
	MemberCount    int    `json:"members"`
	// dual-cadence: the archive's brain/brainview-5s.json and the opaque
	// Brain episode of its projection, when exported (absent otherwise)
	BrainView5sSHA string `json:"brainview_5s_sha256,omitempty"`
	EpisodeID5s    string `json:"episode_id_5s,omitempty"`
}

// OracleProvenance records the pinned-oracle cross-check of an export: the
// oracle's identity (arena revision and tree, the sha256 of its ORACLE.json
// build record, its binaries' digests) and the parity results with their
// digest (OracleResultsSHA256). A release binding commits to every one of
// these (evalbind.Oracle).
type OracleProvenance struct {
	Status        string            `json:"status"`
	ArenaRevision string            `json:"arena_revision,omitempty"`
	ArenaTree     string            `json:"arena_tree,omitempty"`
	RecordSHA256  string            `json:"record_sha256,omitempty"`
	Binaries      map[string]string `json:"binaries,omitempty"`
	Results       []Check           `json:"results"`
	ResultsSHA256 string            `json:"results_sha256,omitempty"`
}

// ApprovalProvenance records the operator approval of an export. VERIFIED
// means the signature verified against the operator trust anchor and every
// binding matched the verified source; it is an attestation, not proof that
// the source is genuine.
type ApprovalProvenance struct {
	Status            string `json:"status"`
	ApprovalID        string `json:"approval_id,omitempty"`
	KeyID             string `json:"key_id,omitempty"`
	KeyPurpose        string `json:"key_purpose,omitempty"`
	Operator          string `json:"operator,omitempty"`
	ApprovalSHA256    string `json:"approval_sha256,omitempty"`
	TrustAnchorSHA256 string `json:"trust_anchor_sha256,omitempty"`
	ExpiresAt         string `json:"expires_at,omitempty"`
	Statement         string `json:"statement"`
}

// ExportProvenance is evaluator/PROVENANCE.json: how the bundle was made and why
// it has its kind.
type ExportProvenance struct {
	Schema               string              `json:"schema"`
	BundleKind           string              `json:"bundle_kind"`
	KindReason           string              `json:"kind_reason"`
	SyntheticSignatures  []string            `json:"synthetic_signatures"`
	Exporter             string              `json:"exporter"`
	ClassificationSHA    string              `json:"classification_sha256"`
	Sources              []SourceRef         `json:"sources"`
	Archives             []ArchiveProvenance `json:"archives"`
	StageSeals           []Check             `json:"stage_seals"`
	Checks               []Check             `json:"checks"`
	Oracle               OracleProvenance    `json:"oracle"`
	RealProductionParity string              `json:"real_production_parity"`
	Approval             ApprovalProvenance  `json:"approval"`
	// ExportKind is FACTORY_V2_EPISODE for a Factory V2 episode export, absent for a
	// Day 9 case.
	ExportKind string `json:"export_kind,omitempty"`
}
