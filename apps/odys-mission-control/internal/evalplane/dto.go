// Package evalplane is the evaluator-privileged plane of ODYS. It may read
// both bundle partitions and committed scientific records, and serves
// /api/v1/evaluator/* only to an authenticated evaluator principal. Nothing
// here may ever be imported by the Brain server (internal/boundary_test.go).
package evalplane

// Schema ids of evaluator partition records.
const (
	EvalManifestSchema = "odys.eval.manifest.v1"
	EvalEpisodeSchema  = "odys.eval.episode.v1"
)

// Arms of an episode.
const (
	ArmHealthy         = "HEALTHY"
	ArmControlledFault = "CONTROLLED_FAULT"
)

// Manifest is evaluator/EVAL-MANIFEST.json.
type Manifest struct {
	Schema    string `json:"schema"`
	Synthetic bool   `json:"synthetic"`
	Cases     []Case `json:"cases"`
	// ExportKind and Factory are set by a FACTORY_V2_EPISODE export:
	// one Factory V2 episode, no case.
	ExportKind string           `json:"export_kind,omitempty"`
	Factory    *FactoryManifest `json:"factory,omitempty"`
}

// FactoryManifest places the one episode of a FACTORY_V2_EPISODE bundle
// and names its evaluator-private sources by partition-relative path.
type FactoryManifest struct {
	EpisodeID       string            `json:"episode_id"`
	ArenaEpisodeID  string            `json:"arena_episode_id"`
	ArchiveSHA256   string            `json:"archive_sha256"`
	BrainViewSHA256 string            `json:"brainview_sha256"`
	TruthSeal       string            `json:"truth_seal"`
	Sources         map[string]string `json:"sources"`
	// BrainView5sSHA256 is the archive's dual-cadence member
	// brain/brainview-5s.json, EpisodeID5s the opaque Brain episode of its
	// projection when the bundle exports it (both absent for a 72427b7
	// archive).
	BrainView5sSHA256 string `json:"brainview_5s_sha256,omitempty"`
	EpisodeID5s       string `json:"episode_id_5s,omitempty"`
	// EvidenceLabel is the operator's provenance label of the evidence
	// source (odys-export --evidence-label), absent when none was given
	EvidenceLabel string `json:"evidence_label,omitempty"`
	// EvidenceClass is odys-export --evidence-class (RESHAPED_QUALIFICATION_STORE or absent)
	EvidenceClass string `json:"evidence_class,omitempty"`
	// BrainView5sWithheld names why a 5 s view the dataset record names
	// ARCHIVED was withheld from the Brain partition (the evidence pack did
	// not export it: PACK_REFUSED, PACK_NOT_NAMED_BY_RECORD or
	// PACK_NO_5S_VIEW; or the source has no sequence evaluation of the independent evaluator:
	// POST_SEAL_NOT_VERIFIED); BrainView5sWithheldReason is the reason
	BrainView5sWithheld       string `json:"brainview_5s_withheld,omitempty"`
	BrainView5sWithheldReason string `json:"brainview_5s_withheld_reason,omitempty"`
}

// Case groups the episodes of one experiment pair.
type Case struct {
	CaseID     string        `json:"case_id"`
	FamilyCode string        `json:"family_code"`
	ActuatorID string        `json:"actuator_id"`
	Release    string        `json:"release"`
	Episodes   []CaseEpisode `json:"episodes"`
	// HasRecord is true when evaluator/cases/<case_id>.json was exported.
	HasRecord bool `json:"has_record,omitempty"`
}

// CaseEpisode places one episode in its case.
type CaseEpisode struct {
	EpisodeID string `json:"episode_id"`
	Slot      string `json:"slot"`
	Arm       string `json:"arm"`
	// Records lists the scientific record kinds exported for this episode
	// (evaluator/records/<episode>/<kind>.json); absent in G1 bundles.
	Records []string `json:"records,omitempty"`
}

// Episode is evaluator/episodes/<ep>.json: the truth of one episode.
type Episode struct {
	Schema      string `json:"schema"`
	EpisodeID   string `json:"episode_id"`
	CaseID      string `json:"case_id"`
	Slot        string `json:"slot"`
	Arm         string `json:"arm"`
	OriginKind  string `json:"origin_kind"`
	WindowStart string `json:"window_start"`
	Truth       Truth  `json:"truth"`
	World       World  `json:"world"`
}

// Truth is the experiment truth (mirrors arena.factory.experiment-truth.v1
// semantics). Harness recovery is EXPERIMENT_RESTORATION, never Brain
// remediation.
type Truth struct {
	Experiment                *Experiment `json:"experiment"`
	Lifecycle                 []Stage     `json:"lifecycle"`
	RestorationRole           string      `json:"restoration_role"`
	BrainRemediationUnderTest string      `json:"brain_remediation_under_test"`
}

// Experiment is the controlled fault of a CONTROLLED_FAULT episode.
type Experiment struct {
	ActuatorID    string  `json:"actuator_id"`
	FamilyCode    string  `json:"family_code"`
	TargetService string  `json:"target_service"`
	Params        []Param `json:"params"`
	OffsetS       float64 `json:"offset_s"`
	TTLS          float64 `json:"ttl_s"`
}

// Param is one fault parameter.
type Param struct {
	Name  string  `json:"name"`
	Value float64 `json:"value"`
}

// Stage is one lifecycle instant, relative to the observation window start.
type Stage struct {
	Stage string  `json:"stage"`
	TS    float64 `json:"t_s"`
}

// World is the declared world (worldgen bindings). Evaluator-class: the
// bindings name datastore and queue identities the Brain plane hides behind
// opaque slots.
type World struct {
	WorldID    string      `json:"world_id"`
	Regime     string      `json:"regime"`
	Services   []WService  `json:"services"`
	Datastores []WResource `json:"datastores"`
	Queues     []WQueue    `json:"queues"`
	Bindings   []Binding   `json:"bindings"`
	SlotMap    []SlotRef   `json:"slot_map"`
}

// WService is a declared service.
type WService struct {
	Name  string `json:"name"`
	Role  string `json:"role"`
	Layer int    `json:"layer"`
}

// WResource is a declared datastore.
type WResource struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
}

// WQueue is a declared queue.
type WQueue struct {
	Name     string `json:"name"`
	Producer string `json:"producer"`
	Consumer string `json:"consumer"`
}

// Binding mirrors worldgen.BindingSpec.
type Binding struct {
	Kind   string `json:"kind"`
	Source Ref    `json:"source"`
	Target Ref    `json:"target"`
}

// Ref names a binding endpoint.
type Ref struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

// SlotRef resolves an opaque slot of a service to its target.
type SlotRef struct {
	Service string `json:"service"`
	Slot    string `json:"slot"`
	Target  Ref    `json:"target"`
}
