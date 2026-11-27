package factory

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// CampaignContextSchema identifies a Factory-v4 campaign context file.
const CampaignContextSchema = "arena.factory.campaign_context.v1"

// CampaignContextSchemaV2 identifies a continuous-production context
// (D7F4_CONTINUOUS_PRODUCTION_V1): a v1 context plus the episode mode, the
// sealed production epoch schedule the episode was drawn from, the
// evaluator-private controlled-fault plan and the evaluator-private
// experiment-truth root. A v1 context is decoded and validated exactly as
// before and may carry none of the v2 fields.
const CampaignContextSchemaV2 = "arena.factory.campaign_context.v2"

// CampaignContextSchemaTargetedCanary is deliberately separate from the
// continuous-production schema: its authority selects qualification targets,
// and it carries no production selection or campaign-distribution claim.
const CampaignContextSchemaTargetedCanary = "arena.factory.targeted-canary-context.v1"

type CanarySelectionRef struct {
	AuthorityPath      string `json:"authority_path"`
	AuthoritySHA256    string `json:"authority_sha256"`
	Sequence           int64  `json:"sequence"`
	GateAReceiptSHA256 string `json:"gate_a_receipt_sha256"`
}

// EpisodeMode is a production episode's evaluator-private mode. It never
// reaches generation input, the traffic plan or any Brain-visible artifact.
type EpisodeMode string

const (
	EpisodeModeHealthy         EpisodeMode = "HEALTHY"
	EpisodeModeControlledFault EpisodeMode = "CONTROLLED_FAULT"
)

// ProductionSelectionRef pins the sealed production epoch schedule a
// production episode was drawn from, and its slot (the P sequence number).
type ProductionSelectionRef struct {
	SchedulePath   string `json:"schedule_path"`
	ScheduleSHA256 string `json:"schedule_sha256"`
	Sequence       int64  `json:"sequence"`
}

// ControlledFaultPlan is the evaluator-private fault overlay of one
// CONTROLLED_FAULT episode, copied from the sealed schedule slot.
type ControlledFaultPlan struct {
	Family            string           `json:"fault_family"`
	ActuatorID        string           `json:"actuator_id"`
	TargetService     string           `json:"target_service"`
	TargetSlot        string           `json:"target_slot,omitempty"`
	ProviderKind      string           `json:"provider_kind"`
	ProviderRef       string           `json:"provider_ref"`
	Params            map[string]int64 `json:"params"`
	ExpectedCondition string           `json:"expected_experimental_condition"`
	// SealedParametersSHA256 is the Gate-A sealed parameter file the
	// params were taken from (never tuned at production time).
	SealedParametersSHA256 string `json:"sealed_parameters_sha256"`
}

// ErrInvalidCampaignContext reports an unusable campaign context. A
// Factory-v4 run refuses to start without a valid one.
var ErrInvalidCampaignContext = errors.New("factory: invalid campaign context")

// CampaignContext is the operator-supplied context of one Factory-v4
// episode: its campaign/runtime provenance and the evaluator-private
// locations the DQ evidence is read from and written to. It never reaches
// generation input or any Brain-visible artifact.
type CampaignContext struct {
	Schema                  string                `json:"schema"`
	Program                 string                `json:"program"`
	CampaignOrigin          string                `json:"campaign_origin"`
	CampaignGeneration      *int64                `json:"campaign_generation"`
	SelectionMode           SelectionMode         `json:"selection_mode"`
	QualificationMode       QualificationMode     `json:"qualification_mode"`
	CampaignAuthoritySHA256 string                `json:"campaign_authority_sha256"`
	RuntimeCohortID         string                `json:"runtime_cohort_id"`
	DQSidecarRoot           string                `json:"dq_sidecar_root"`
	TopologyReferenceSet    ReferenceSetSelection `json:"topology_reference_set"`
	// CampaignSelection names the sealed campaign selection freeze a
	// CAMPAIGN_SAMPLING episode was drawn by. It is required for, and only
	// allowed on, CAMPAIGN_SAMPLING: campaign provenance is never an
	// operator-typed value (arena-gate verifies the freeze itself).
	CampaignSelection *CampaignSelectionRef `json:"campaign_selection,omitempty"`

	// v2 (CampaignContextSchemaV2) only.
	EpisodeMode         EpisodeMode             `json:"episode_mode,omitempty"`
	ProductionSelection *ProductionSelectionRef `json:"production_selection,omitempty"`
	ControlledFault     *ControlledFaultPlan    `json:"controlled_fault,omitempty"`
	// ControlledFaultB (C14-COMPOUND) is member B's plan on a pilot
	// revision-4 compound slot; absent everywhere else.
	ControlledFaultB    *ControlledFaultPlan `json:"controlled_fault_b,omitempty"`
	ExperimentTruthRoot string               `json:"experiment_truth_root,omitempty"`
	CanarySelection     *CanarySelectionRef  `json:"canary_selection,omitempty"`
}

// CampaignSelectionRef pins one campaign selection freeze file.
type CampaignSelectionRef struct {
	FreezePath   string `json:"freeze_path"`
	FreezeSHA256 string `json:"freeze_sha256"`
}

// ReferenceSetSelection names the reference set explicitly: EMPTY, or a
// FILE with its pinned SHA-256.
type ReferenceSetSelection struct {
	Mode   string `json:"mode"`
	Path   string `json:"path,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
	// SourceCorpusSHA256, when set, requires the FILE set to be derived
	// from exactly that frozen corpus.
	SourceCorpusSHA256 string `json:"source_corpus_sha256,omitempty"`
}

// Campaign is the context's campaign provenance.
func (c CampaignContext) Campaign() CampaignProvenance {
	return CampaignProvenance{
		Program: c.Program, CampaignOrigin: c.CampaignOrigin, CampaignGeneration: c.CampaignGeneration,
		SelectionMode: c.SelectionMode, QualificationMode: c.QualificationMode,
		CampaignAuthoritySHA256: c.CampaignAuthoritySHA256, RuntimeCohortID: c.RuntimeCohortID,
	}
}

// LoadCampaignContext strictly decodes and validates a context file.
// privateRoots are directories the sidecar root must not live in or contain
// (the Brain-visible episode archive, the label-side dataset directory).
func LoadCampaignContext(path string, privateRoots ...string) (CampaignContext, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return CampaignContext{}, fmt.Errorf("%w: %v", ErrInvalidCampaignContext, err)
	}

	return LoadCampaignContextBytes(raw, privateRoots...)
}

// LoadCampaignContextBytes strictly decodes and validates context bytes.
func LoadCampaignContextBytes(raw []byte, privateRoots ...string) (CampaignContext, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var c CampaignContext
	if err := dec.Decode(&c); err != nil {
		return CampaignContext{}, fmt.Errorf("%w: %v", ErrInvalidCampaignContext, err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return CampaignContext{}, fmt.Errorf("%w: trailing data", ErrInvalidCampaignContext)
	}

	return c, c.Validate(privateRoots...)
}

// Validate checks the context before anything runs.
func (c CampaignContext) Validate(otherRoots ...string) error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", ErrInvalidCampaignContext, fmt.Sprintf(format, args...))
	}
	if c.Schema != CampaignContextSchema && c.Schema != CampaignContextSchemaV2 && c.Schema != CampaignContextSchemaTargetedCanary {
		return bad("schema %q", c.Schema)
	}
	if err := c.Campaign().Validate(); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidCampaignContext, err)
	}
	if c.Schema == CampaignContextSchema {
		if c.EpisodeMode != "" || c.ProductionSelection != nil || c.ControlledFault != nil || c.ControlledFaultB != nil || c.ExperimentTruthRoot != "" || c.CanarySelection != nil {
			return bad("a v1 campaign context carries no production fields")
		}
		switch sel := c.CampaignSelection; {
		case c.SelectionMode == SelectionCampaignSampling && sel == nil:
			return bad("a CAMPAIGN_SAMPLING episode needs its campaign_selection freeze: campaign provenance is never operator-typed")
		case c.SelectionMode != SelectionCampaignSampling && sel != nil:
			return bad("a %s episode carries no campaign_selection", c.SelectionMode)
		case sel != nil && (!filepath.IsAbs(sel.FreezePath) || filepath.Clean(sel.FreezePath) != sel.FreezePath || !sha256Pattern.MatchString(sel.FreezeSHA256)):
			return bad("campaign_selection needs an absolute clean freeze_path and its lowercase freeze_sha256")
		}
	} else {
		if c.Schema == CampaignContextSchemaTargetedCanary {
			sel := c.CanarySelection
			if c.SelectionMode != SelectionQualificationTarget || c.QualificationMode != QualificationCanary || c.CampaignSelection != nil || c.ProductionSelection != nil ||
				sel == nil || !filepath.IsAbs(sel.AuthorityPath) || filepath.Clean(sel.AuthorityPath) != sel.AuthorityPath ||
				!sha256Pattern.MatchString(sel.AuthoritySHA256) || sel.AuthoritySHA256 != c.CampaignAuthoritySHA256 || !sha256Pattern.MatchString(sel.GateAReceiptSHA256) ||
				c.CampaignGeneration == nil || sel.Sequence < 1 || sel.Sequence > 4 || *c.CampaignGeneration != sel.Sequence || c.EpisodeMode != EpisodeModeControlledFault ||
				c.ControlledFaultB != nil {
				return bad("targeted canary requires QUALIFICATION_TARGET/CANARY and its complete authority selection; no production selection")
			}
		} else if err := c.validateProductionSelection(); err != nil {
			return err
		}
		if err := c.validateExperiment(otherRoots); err != nil {
			return err
		}
	}
	root := c.DQSidecarRoot
	if !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return bad("dq_sidecar_root %q must be an absolute clean path", root)
	}
	for _, other := range otherRoots {
		if other == "" {
			continue
		}
		other = filepath.Clean(other)
		if within(root, other) || within(other, root) {
			return bad("dq_sidecar_root %q overlaps %q: the DQ sidecar is evaluator-private and never shares the episode archive or dataset directory", root, other)
		}
	}
	switch c.TopologyReferenceSet.Mode {
	case ReferenceSetEmpty:
		if c.TopologyReferenceSet.Path != "" || c.TopologyReferenceSet.SHA256 != "" || c.TopologyReferenceSet.SourceCorpusSHA256 != "" {
			return bad("an EMPTY reference set names no file")
		}
	case ReferenceSetFile:
		p := c.TopologyReferenceSet.Path
		if !filepath.IsAbs(p) || filepath.Clean(p) != p || !sha256Pattern.MatchString(c.TopologyReferenceSet.SHA256) {
			return bad("a FILE reference set needs an absolute clean path and its pinned SHA-256")
		}
		if s := c.TopologyReferenceSet.SourceCorpusSHA256; s != "" && !sha256Pattern.MatchString(s) {
			return bad("source_corpus_sha256 %q is not a lowercase SHA-256", s)
		}
	default:
		return bad("topology_reference_set mode %q (EMPTY or FILE)", c.TopologyReferenceSet.Mode)
	}

	return nil
}

// validateProduction checks the v2 production fields.
func (c CampaignContext) validateProductionSelection() error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", ErrInvalidCampaignContext, fmt.Sprintf(format, args...))
	}
	sel := c.ProductionSelection
	switch {
	case c.QualificationMode != QualificationNone || c.CanarySelection != nil:
		return bad("continuous production requires CAMPAIGN_SAMPLING/NONE and carries no canary selection")
	case c.CampaignSelection != nil:
		return bad("a production context is drawn from a sealed epoch schedule, never a campaign freeze")
	case c.SelectionMode != SelectionCampaignSampling:
		return bad("a production episode is CAMPAIGN_SAMPLING, not %s", c.SelectionMode)
	case sel == nil:
		return bad("a production episode needs its production_selection: provenance is never operator-typed")
	case !filepath.IsAbs(sel.SchedulePath) || filepath.Clean(sel.SchedulePath) != sel.SchedulePath || !sha256Pattern.MatchString(sel.ScheduleSHA256):
		return bad("production_selection needs an absolute clean schedule_path and its lowercase schedule_sha256")
	case c.CampaignGeneration == nil || sel.Sequence < 1 || *c.CampaignGeneration != sel.Sequence:
		return bad("production sequence %d must be >= 1 and equal campaign_generation", sel.Sequence)
	}
	return nil
}

func (c CampaignContext) validateExperiment(otherRoots []string) error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", ErrInvalidCampaignContext, fmt.Sprintf(format, args...))
	}
	switch c.EpisodeMode {
	case EpisodeModeHealthy:
		if c.ControlledFault != nil || c.ControlledFaultB != nil {
			return bad("a HEALTHY episode carries no controlled_fault plan")
		}
	case EpisodeModeControlledFault:
		complete := func(f *ControlledFaultPlan) bool {
			return f != nil && f.Family != "" && f.ActuatorID != "" && f.TargetService != "" && f.ProviderKind != "" &&
				f.ProviderRef != "" && len(f.Params) != 0 && f.ExpectedCondition != "" && sha256Pattern.MatchString(f.SealedParametersSHA256)
		}
		f := c.ControlledFault
		if !complete(f) {
			return bad("a CONTROLLED_FAULT episode needs its complete controlled_fault plan")
		}
		// C14-COMPOUND member B: complete, a different actuator, provider
		// target, service and Gate-A receipt than member A.
		if b := c.ControlledFaultB; b != nil && (!complete(b) || b.ActuatorID == f.ActuatorID || b.ProviderRef == f.ProviderRef ||
			b.TargetService == f.TargetService || b.SealedParametersSHA256 == f.SealedParametersSHA256) {
			return bad("a compound CONTROLLED_FAULT episode needs member B's complete, distinct controlled_fault_b plan")
		}
	default:
		return bad("episode_mode %q (HEALTHY or CONTROLLED_FAULT)", c.EpisodeMode)
	}
	root := c.ExperimentTruthRoot
	if !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return bad("experiment_truth_root %q must be an absolute clean path", root)
	}
	for _, other := range otherRoots {
		if other == "" {
			continue
		}
		other = filepath.Clean(other)
		if within(root, other) || within(other, root) {
			return bad("experiment_truth_root %q overlaps %q: evaluator truth never shares the archive, dataset or journal", root, other)
		}
	}

	return nil
}

// LoadReference loads the selected reference set read-only.
func (c CampaignContext) LoadReference() (ReferenceSet, error) {
	if c.TopologyReferenceSet.Mode == ReferenceSetEmpty {
		return EmptyReferenceSet(), nil
	}

	set, err := LoadReferenceSet(c.TopologyReferenceSet.Path, c.TopologyReferenceSet.SHA256)
	if err != nil {
		return ReferenceSet{}, err
	}
	if want := c.TopologyReferenceSet.SourceCorpusSHA256; want != "" && (set.Source == nil || set.Source.CorpusSHA256 != want) {
		return ReferenceSet{}, fmt.Errorf("%w: reference set is not derived from corpus %s", ErrInvalidReferenceSet, want)
	}

	return set, nil
}

// within reports whether path is dir or inside it.
func within(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)

	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}
