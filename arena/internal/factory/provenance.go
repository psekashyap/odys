package factory

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"

	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// ErrInvalidProvenance reports a provenance record that is missing a
// required field, carries an unknown value, or contradicts its world. It is
// never repaired: a Factory-v4 episode without valid provenance is not
// dataset-eligible (DQ fitness EXCLUDE).
var ErrInvalidProvenance = errors.New("factory: invalid provenance")

// SelectionMode is how the episode's world/seed was chosen.
type SelectionMode string

const (
	// SelectionCampaignSampling: drawn by the campaign's ordinary sampling
	// rotation. Only these episodes represent the campaign distribution.
	SelectionCampaignSampling SelectionMode = "CAMPAIGN_SAMPLING"
	// SelectionQualificationTarget: chosen to qualify a path, provider or
	// profile, never as a distribution sample.
	SelectionQualificationTarget SelectionMode = "QUALIFICATION_TARGET"
	// SelectionOperatorPinned: an operator pinned the seed by hand.
	SelectionOperatorPinned SelectionMode = "OPERATOR_PINNED"
)

// QualificationMode is whether the episode is a qualification run.
type QualificationMode string

const (
	// QualificationNone: an ordinary campaign episode.
	QualificationNone QualificationMode = "NONE"
	// QualificationLive: a live qualification episode.
	QualificationLive QualificationMode = "LIVE_QUALIFICATION"
	// QualificationCanary: a Factory canary episode.
	QualificationCanary QualificationMode = "CANARY"
)

var (
	selectionModes = map[SelectionMode]bool{
		SelectionCampaignSampling: true, SelectionQualificationTarget: true, SelectionOperatorPinned: true,
	}
	qualificationModes = map[QualificationMode]bool{
		QualificationNone: true, QualificationLive: true, QualificationCanary: true,
	}

	provenanceIdentifierPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	gitSHAPattern               = regexp.MustCompile(`^[0-9a-f]{40}$`)
	sha256Pattern               = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// ProvenanceV2 is the explicit allowlisted provenance of one Factory-v4
// episode. Every field is required; there are no defaults. It is
// campaign/runtime provenance: it is recorded beside the episode, never in
// worldgen.GenerationInput, so it can never perturb a world's topology or
// provider realization, and it is never Brain-visible.
type ProvenanceV2 struct {
	Schema string `json:"provenance_schema"`

	Program        string `json:"program"`
	CampaignOrigin string `json:"campaign_origin"`
	// CampaignGeneration is a pointer so that a missing generation is
	// distinguishable from generation 0.
	CampaignGeneration *int64            `json:"campaign_generation"`
	SelectionMode      SelectionMode     `json:"selection_mode"`
	QualificationMode  QualificationMode `json:"qualification_mode"`

	// Generator identity, copied from (and cross-checked against) the
	// generated world, never typed in separately.
	GeneratorSHA           string `json:"generator_sha"`
	GeneratorConfigVersion string `json:"generator_config_version"`
	WorldSchemaVersion     string `json:"world_schema_version"`

	CampaignAuthoritySHA256 string `json:"campaign_authority_sha256"`
	RuntimeCohortID         string `json:"runtime_cohort_id"`
}

// CampaignProvenance is the campaign/runtime part of the provenance, which
// only the campaign operator can supply.
type CampaignProvenance struct {
	Program                 string
	CampaignOrigin          string
	CampaignGeneration      *int64
	SelectionMode           SelectionMode
	QualificationMode       QualificationMode
	CampaignAuthoritySHA256 string
	RuntimeCohortID         string
}

// NewProvenanceV2 joins the campaign provenance with the generator identity
// of the world the episode actually generated, and validates the result.
func NewProvenanceV2(c CampaignProvenance, world worldgen.WorldSpec) (ProvenanceV2, error) {
	p := provenanceFor(c, world)
	if err := p.ValidateAgainst(world); err != nil {
		return ProvenanceV2{}, err
	}

	return p, nil
}

// provenanceFor assembles the record without validating it; the DQ layer
// validates, so an invalid record is kept as evidence and fails closed.
func provenanceFor(c CampaignProvenance, world worldgen.WorldSpec) ProvenanceV2 {
	var generation *int64
	if c.CampaignGeneration != nil {
		g := *c.CampaignGeneration
		generation = &g
	}

	return ProvenanceV2{
		Schema:                  ProvenanceSchema,
		Program:                 c.Program,
		CampaignOrigin:          c.CampaignOrigin,
		CampaignGeneration:      generation,
		SelectionMode:           c.SelectionMode,
		QualificationMode:       c.QualificationMode,
		GeneratorSHA:            world.GeneratorSHA,
		GeneratorConfigVersion:  world.GenerationConfigVersion,
		WorldSchemaVersion:      world.WorldSchemaVersion,
		CampaignAuthoritySHA256: c.CampaignAuthoritySHA256,
		RuntimeCohortID:         c.RuntimeCohortID,
	}
}

// Validate checks the campaign/runtime provenance on its own, before any
// world exists: every field is required, every enum known, and a
// qualification or canary episode can never claim to be a campaign sample.
func (c CampaignProvenance) Validate() error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", ErrInvalidProvenance, fmt.Sprintf(format, args...))
	}
	for _, f := range []struct{ name, value string }{
		{"program", c.Program},
		{"campaign_origin", c.CampaignOrigin},
		{"runtime_cohort_id", c.RuntimeCohortID},
	} {
		if !provenanceIdentifierPattern.MatchString(f.value) {
			return bad("%s %q is missing or not an identifier", f.name, f.value)
		}
	}
	if c.CampaignGeneration == nil {
		return bad("campaign_generation is missing")
	}
	if *c.CampaignGeneration < 0 {
		return bad("campaign_generation %d is negative", *c.CampaignGeneration)
	}
	if !selectionModes[c.SelectionMode] {
		return bad("selection_mode %q is unknown", c.SelectionMode)
	}
	if !qualificationModes[c.QualificationMode] {
		return bad("qualification_mode %q is unknown", c.QualificationMode)
	}
	// A qualification or canary episode is never an ordinary campaign
	// sample, and an ordinary campaign sample is never a qualification.
	if !ValidProvenancePair(c.SelectionMode, c.QualificationMode) {
		return bad("selection_mode %s contradicts qualification_mode %s", c.SelectionMode, c.QualificationMode)
	}
	if !sha256Pattern.MatchString(c.CampaignAuthoritySHA256) {
		return bad("campaign_authority_sha256 %q is not a lowercase SHA-256", c.CampaignAuthoritySHA256)
	}

	return nil
}

// ValidProvenancePair enumerates the existing contracts. Qualification
// episodes never represent the campaign distribution. The operator-pinned
// live/canary pairs are retained for the existing v1 qualification runner.
func ValidProvenancePair(selection SelectionMode, execution QualificationMode) bool {
	switch selection {
	case SelectionCampaignSampling:
		return execution == QualificationNone
	case SelectionQualificationTarget, SelectionOperatorPinned:
		return execution == QualificationLive || execution == QualificationCanary
	default:
		return false
	}
}

// Campaign is the record's campaign/runtime part.
func (p ProvenanceV2) Campaign() CampaignProvenance {
	return CampaignProvenance{
		Program:                 p.Program,
		CampaignOrigin:          p.CampaignOrigin,
		CampaignGeneration:      p.CampaignGeneration,
		SelectionMode:           p.SelectionMode,
		QualificationMode:       p.QualificationMode,
		CampaignAuthoritySHA256: p.CampaignAuthoritySHA256,
		RuntimeCohortID:         p.RuntimeCohortID,
	}
}

// Validate checks the record on its own. It fails closed on any missing or
// unknown value and on a qualification episode claiming to be a campaign
// sample.
func (p ProvenanceV2) Validate() error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", ErrInvalidProvenance, fmt.Sprintf(format, args...))
	}
	if p.Schema != ProvenanceSchema {
		return bad("provenance_schema %q, want %s", p.Schema, ProvenanceSchema)
	}
	if err := p.Campaign().Validate(); err != nil {
		return err
	}
	if !gitSHAPattern.MatchString(p.GeneratorSHA) {
		return bad("generator_sha %q is not a 40-hex git revision", p.GeneratorSHA)
	}
	if p.GeneratorConfigVersion != GenerationConfigVersion {
		return bad("generator_config_version %q is not Factory-v4 (%s)", p.GeneratorConfigVersion, GenerationConfigVersion)
	}
	if p.WorldSchemaVersion == "" {
		return bad("world_schema_version is missing")
	}

	return nil
}

// ValidateAgainst also requires the generator identity to be the world's
// own.
func (p ProvenanceV2) ValidateAgainst(world worldgen.WorldSpec) error {
	if err := p.Validate(); err != nil {
		return err
	}
	if p.GeneratorSHA != world.GeneratorSHA ||
		p.GeneratorConfigVersion != world.GenerationConfigVersion ||
		p.WorldSchemaVersion != world.WorldSchemaVersion {
		return fmt.Errorf("%w: generator identity %s/%s/%s differs from the world's %s/%s/%s",
			ErrInvalidProvenance,
			p.GeneratorSHA, p.GeneratorConfigVersion, p.WorldSchemaVersion,
			world.GeneratorSHA, world.GenerationConfigVersion, world.WorldSchemaVersion)
	}

	return nil
}

// IsCampaignSample reports whether the episode represents the campaign's
// ordinary sampling distribution.
func (p ProvenanceV2) IsCampaignSample() bool {
	return p.SelectionMode == SelectionCampaignSampling && p.QualificationMode == QualificationNone
}

// DecodeProvenanceV2 strictly decodes and validates a provenance record:
// unknown fields, trailing data and missing fields are refused.
func DecodeProvenanceV2(raw []byte) (ProvenanceV2, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var p ProvenanceV2
	if err := dec.Decode(&p); err != nil {
		return ProvenanceV2{}, fmt.Errorf("%w: %v", ErrInvalidProvenance, err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return ProvenanceV2{}, fmt.Errorf("%w: trailing data", ErrInvalidProvenance)
	}
	if err := p.Validate(); err != nil {
		return ProvenanceV2{}, err
	}

	return p, nil
}
