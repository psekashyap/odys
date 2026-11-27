package science

import (
	"bytes"
	"encoding/json"
	"time"
)

// DatasetManifestSchema is arena/internal/dataset.ManifestSchema.
const DatasetManifestSchema = "arena.dataset.manifest.v1"

// DatasetManifest mirrors dataset.Manifest. The v6 compound sections are
// kept verbatim (json.RawMessage): ODYS displays them as recorded and does
// not interpret them (docs/EXPORT.md, unsupported sources).
type DatasetManifest struct {
	Schema           string            `json:"schema"`
	EpisodeID        string            `json:"episode_id"`
	CatalogueID      string            `json:"catalogue_id"`
	CatalogueVersion int               `json:"catalogue_version"`
	CatalogueVariant string            `json:"catalogue_variant,omitempty"`
	ScenarioShape    string            `json:"scenario_shape"`
	ScenarioVersion  int               `json:"scenario_version"`
	ScenarioDigest   string            `json:"scenario_digest"`
	EpisodeSeed      int64             `json:"episode_seed"`
	WindowStart      time.Time         `json:"window_start"`
	WindowEnd        time.Time         `json:"window_end"`
	Provenance       DatasetProvenance `json:"provenance"`
	BrainViewSHA256  string            `json:"brainview_sha256,omitempty"`
	TruthSeal        string            `json:"truth_seal,omitempty"`
	ArchiveSHA256    string            `json:"archive_sha256,omitempty"`
	ArchiveComplete  bool              `json:"archive_complete"`
	EpisodeState     string            `json:"episode_state"`
	CleanupState     string            `json:"cleanup_state"`
	Phases           *Phases           `json:"phases,omitempty"`
	Decision         DatasetDecision   `json:"decision"`
	Diagnostics      []string          `json:"diagnostics"`
}

// DatasetProvenance mirrors dataset.Provenance.
type DatasetProvenance struct {
	SourceRevision     string `json:"source_revision"`
	SourceModified     bool   `json:"source_modified"`
	GateSHA256         string `json:"gate_sha256"`
	GoVersion          string `json:"go_version"`
	RuntimeImage       string `json:"runtime_image"`
	RuntimeImageDigest string `json:"runtime_image_digest"`
	WorldSeed          int64  `json:"world_seed"`
	WorldProfile       string `json:"world_profile"`
	GeneratorSHA       string `json:"generator_sha"`
	ClusterUID         string `json:"cluster_uid"`
	ConfigSHA256       string `json:"config_sha256"`
}

// Phases mirrors dataset.Phases.
type Phases struct {
	PolicyVersion     string          `json:"policy_version"`
	PolicyDigest      string          `json:"policy_digest"`
	Policy            PhasePolicy     `json:"policy"`
	EpisodeStart      time.Time       `json:"episode_start"`
	EpisodeEnd        time.Time       `json:"episode_end"`
	EpisodeDurationNS int64           `json:"episode_duration_ns"`
	Baseline          *PhaseRecord    `json:"baseline,omitempty"`
	Observation       *PhaseRecord    `json:"observation,omitempty"`
	Faults            []FaultPhases   `json:"faults,omitempty"`
	Compound          json.RawMessage `json:"compound,omitempty"`
	CompoundEdges     json.RawMessage `json:"compound_edges,omitempty"`
}

// PhasePolicy mirrors dataset.PhasePolicy.
type PhasePolicy struct {
	BaselineConsecutive     int   `json:"baseline_consecutive"`
	BaselinePollNS          int64 `json:"baseline_poll_ns"`
	BaselineTimeoutNS       int64 `json:"baseline_timeout_ns"`
	HealthyMinObservationNS int64 `json:"healthy_min_observation_ns"`
	EffectMinEvidenceNS     int64 `json:"effect_min_evidence_ns"`
	EffectConsecutive       int   `json:"effect_consecutive"`
	EffectPollNS            int64 `json:"effect_poll_ns"`
	RecoveryMinEvidenceNS   int64 `json:"recovery_min_evidence_ns"`
	RecoveryConsecutive     int   `json:"recovery_consecutive"`
	RecoveryPollNS          int64 `json:"recovery_poll_ns"`
}

// PhaseRecord mirrors dataset.PhaseRecord.
type PhaseRecord struct {
	Phase       string    `json:"phase"`
	Start       time.Time `json:"start"`
	End         time.Time `json:"end"`
	DurationNS  int64     `json:"duration_ns"`
	StopReason  string    `json:"stop_reason"`
	Criterion   string    `json:"criterion,omitempty"`
	Samples     int       `json:"samples"`
	Consecutive int       `json:"consecutive"`
}

// FaultPhases mirrors dataset.FaultPhases.
type FaultPhases struct {
	FaultID              string                `json:"fault_id"`
	AppliedAt            time.Time             `json:"applied_at,omitempty"`
	ClearedAt            time.Time             `json:"cleared_at,omitempty"`
	Effect               *PhaseRecord          `json:"effect,omitempty"`
	Recovery             *PhaseRecord          `json:"recovery,omitempty"`
	RecoveryAnchor       string                `json:"recovery_anchor,omitempty"`
	RecoveryMode         string                `json:"recovery_mode,omitempty"`
	RecoveryConfirmation *RecoveryConfirmation `json:"recovery_confirmation,omitempty"`
	DrainChecks          json.RawMessage       `json:"drain_checks,omitempty"`
	CompoundReads        json.RawMessage       `json:"compound_reads,omitempty"`
}

// ConfirmationRead mirrors dataset.ConfirmationRead.
type ConfirmationRead struct {
	WindowStart     time.Time        `json:"window_start"`
	WindowEnd       time.Time        `json:"window_end"`
	Outcome         string           `json:"outcome,omitempty"`
	NaturalEvidence bool             `json:"natural_evidence"`
	TargetReplaced  bool             `json:"target_replaced"`
	Observations    map[string]int64 `json:"observations,omitempty"`
	Reason          string           `json:"reason,omitempty"`
}

// RecoveryConfirmation mirrors dataset.RecoveryConfirmation.
type RecoveryConfirmation struct {
	ConfirmationRead
	AfterVerdictAt  time.Time         `json:"after_verdict_at"`
	TargetClearedAt time.Time         `json:"target_cleared_at,omitempty"`
	Confirmed       bool              `json:"confirmed"`
	Attribution     *ConfirmationRead `json:"attribution,omitempty"`
}

// DatasetDecision mirrors dataset.Decision.
type DatasetDecision struct {
	Disposition   string   `json:"disposition"`
	Reasons       []string `json:"reasons"`
	RecoveryClass string   `json:"recovery_class,omitempty"`
}

var (
	datasetReasons = map[string]bool{"INVALID_BASELINE": true, "WORKLOAD_NOT_OBSERVED": true, "MISSING_REQUIRED_TELEMETRY": true,
		"STALE_REQUIRED_SIGNAL": true, "REQUIRED_SIGNAL_UNKNOWN": true, "INVALID_LIFECYCLE_TIMESTAMPS": true, "INVALID_EFFECT_WINDOW": true,
		"EFFECT_NOT_OBSERVED": true, "ACTUATION_UNVERIFIABLE": true, "RECOVERY_INVALID": true, "TARGET_REPLACED": true,
		"WORLD_OWNERSHIP_MISMATCH": true, "EPISODE_INVALID": true, "EPISODE_FAILED": true, "ARCHIVE_INCOMPLETE": true,
		"BRAINVIEW_INVALID": true, "HIDDEN_TRUTH_LEAK": true, "EVALUATOR_TRUTH_MISSING": true, "EXPECTATION_MISMATCH": true,
		"CLEANUP_FAILED": true, "LOAD_NOT_REALIZED": true}
	stopReasons = map[string]map[string]bool{
		"BASELINE":    {"MINIMUM_EVIDENCE_AND_STABLE": true, "PHASE_TIMEOUT": true, "EVIDENCE_INCOMPLETE": true, "CANCELLED": true},
		"OBSERVATION": {"MINIMUM_EVIDENCE_AND_STABLE": true, "PHASE_TIMEOUT": true, "EVIDENCE_INCOMPLETE": true, "CANCELLED": true, "FAULT_PHASES_COMPLETE": true},
		"EFFECT":      {"EFFECT_ESTABLISHED": true, "TARGET_CLEARED": true, "TARGET_REPLACED": true, "PHASE_TIMEOUT": true, "EVIDENCE_INCOMPLETE": true, "CANCELLED": true},
		"RECOVERY":    {"RECOVERY_ESTABLISHED": true, "PHASE_TIMEOUT": true, "EVIDENCE_INCOMPLETE": true, "CANCELLED": true},
	}
)

// DecodeDatasetManifest mirrors dataset.Read's strict decode and the core
// of Manifest.Validate (identity, disposition, phase-record arithmetic,
// stop reasons, recovery anchoring and the policy digest), and requires the
// producer's canonical encoding.
func DecodeDatasetManifest(raw []byte) (DatasetManifest, error) {
	var m DatasetManifest
	if err := strict("dataset-manifest", raw, &m); err != nil {
		return DatasetManifest{}, err
	}
	bad := func(format string, args ...any) (DatasetManifest, error) {
		return DatasetManifest{}, refuse("dataset-manifest", EInvalidRecord, format, args...)
	}
	if m.Schema != DatasetManifestSchema {
		return DatasetManifest{}, refuse("dataset-manifest", EUnsupportedSchema, "schema %q", m.Schema)
	}
	if !arenaIDPattern.MatchString(m.EpisodeID) {
		return bad("episode_id")
	}
	if m.Diagnostics == nil || m.Decision.Reasons == nil {
		return bad("diagnostics and reasons must be lists")
	}
	for _, r := range m.Decision.Reasons {
		if !datasetReasons[r] {
			return bad("reason %q", r)
		}
	}
	switch m.Decision.Disposition {
	case "TRAINABLE":
		if len(m.Decision.Reasons) != 0 || !m.ArchiveComplete || m.BrainViewSHA256 == "" || m.TruthSeal == "" || m.ArchiveSHA256 == "" ||
			m.Decision.RecoveryClass == "" || m.Phases == nil || m.Phases.Baseline == nil || m.Phases.Observation == nil {
			return bad("TRAINABLE without its required evidence")
		}
	case "NOT_TRAINABLE":
		if len(m.Decision.Reasons) == 0 {
			return bad("NOT_TRAINABLE without a reason")
		}
	default:
		return bad("disposition %q", m.Decision.Disposition)
	}
	if rc := m.Decision.RecoveryClass; rc != "" && rc != "NONE" && rc != "RECOVERED" && rc != "RECOVERY_INCOMPLETE" {
		return bad("recovery_class %q", rc)
	}
	if p := m.Phases; p != nil {
		if err := p.validate(); err != nil {
			return DatasetManifest{}, err
		}
	}
	if !bytes.Equal(goEncoderIndent(m), raw) {
		return DatasetManifest{}, refuse("dataset-manifest", ENonCanonical, "manifest bytes are not the producer's encoding")
	}

	return m, nil
}

// Validate applies the phase-record rules of DecodeDatasetManifest (used by
// the arena 72427b7 dataset decoder of internal/factoryeval).
func (p *Phases) Validate() error { return p.validate() }

// DatasetReasonKnown reports a dataset reason of the Day 9 contract.
func DatasetReasonKnown(r string) bool { return datasetReasons[r] }

func (p *Phases) validate() error {
	bad := func(format string, args ...any) error {
		return refuse("dataset-manifest", EInvalidRecord, format, args...)
	}
	digest, err := json.Marshal(struct {
		Version string `json:"version"`
		PhasePolicy
	}{p.PolicyVersion, p.Policy})
	if err != nil || SHA256Hex(digest) != p.PolicyDigest {
		return bad("policy_digest does not match the recorded policy")
	}
	if !p.EpisodeEnd.After(p.EpisodeStart) || p.EpisodeDurationNS != int64(p.EpisodeEnd.Sub(p.EpisodeStart)) {
		return bad("episode bounds")
	}
	rec := func(r *PhaseRecord, phase string, mayOverrun bool) error {
		if r == nil {
			return nil
		}
		if r.Phase != phase || !stopReasons[phase][r.StopReason] {
			return bad("%s record phase/stop_reason", phase)
		}
		if r.End.Before(r.Start) || r.DurationNS != int64(r.End.Sub(r.Start)) || r.Start.Before(p.EpisodeStart) ||
			(!mayOverrun && r.End.After(p.EpisodeEnd)) {
			return bad("%s record bounds", phase)
		}
		if r.Consecutive < 0 || r.Consecutive > r.Samples {
			return bad("%s consecutive > samples", phase)
		}
		switch {
		case phase == "BASELINE" && r.StopReason == "MINIMUM_EVIDENCE_AND_STABLE":
			if r.Criterion != "ADMITTED" || r.Consecutive < p.Policy.BaselineConsecutive {
				return bad("stable baseline criterion")
			}
		case phase == "EFFECT" && r.StopReason == "EFFECT_ESTABLISHED":
			if r.Criterion != "OBSERVED" || r.Consecutive < p.Policy.EffectConsecutive {
				return bad("established effect criterion")
			}
		case phase == "RECOVERY":
			if (r.Criterion == "RECOVERED") != (r.StopReason == "RECOVERY_ESTABLISHED") ||
				(r.StopReason == "RECOVERY_ESTABLISHED" && r.Consecutive < p.Policy.RecoveryConsecutive) {
				return bad("recovery criterion")
			}
		}

		return nil
	}
	if err := rec(p.Baseline, "BASELINE", false); err != nil {
		return err
	}
	if err := rec(p.Observation, "OBSERVATION", false); err != nil {
		return err
	}
	if p.Baseline != nil && !p.Baseline.Start.Equal(p.EpisodeStart) {
		return bad("baseline does not start at episode start")
	}
	if p.Baseline != nil && p.Observation != nil && p.Observation.Start.Before(p.Baseline.End) {
		return bad("observation starts before the baseline ends")
	}
	for _, f := range p.Faults {
		if !faultIDPattern.MatchString(f.FaultID) {
			return bad("fault id %q", f.FaultID)
		}
		if err := rec(f.Effect, "EFFECT", false); err != nil {
			return err
		}
		if err := rec(f.Recovery, "RECOVERY", true); err != nil {
			return err
		}
		if f.Effect != nil && !f.Effect.Start.Equal(f.AppliedAt) {
			return bad("effect of %s does not start at applied_at", f.FaultID)
		}
		if f.Recovery != nil {
			switch f.RecoveryAnchor {
			case "":
				if f.RecoveryMode != "" || !f.Recovery.Start.Equal(f.ClearedAt) || (f.Effect != nil && f.Effect.End.After(f.Recovery.Start)) {
					return bad("recovery of %s is not anchored at cleared_at", f.FaultID)
				}
			case "EFFECT_END":
				if f.RecoveryMode != "CONTROLLER_RECONCILE" || f.Effect == nil || f.Effect.StopReason != "EFFECT_ESTABLISHED" ||
					f.Effect.DurationNS < p.Policy.EffectMinEvidenceNS || !f.AppliedAt.Before(f.ClearedAt) || f.ClearedAt.After(f.Effect.End) ||
					!f.Recovery.Start.Equal(f.Effect.End) {
					return bad("EFFECT_END recovery anchor of %s", f.FaultID)
				}
			default:
				return bad("recovery_anchor %q", f.RecoveryAnchor)
			}
		}
		if f.RecoveryConfirmation != nil && (f.RecoveryAnchor != "EFFECT_END" || f.Recovery == nil || f.Recovery.StopReason != "RECOVERY_ESTABLISHED") {
			return bad("recovery confirmation of %s without an established EFFECT_END recovery", f.FaultID)
		}
	}

	return nil
}
