package evalplane

import (
	"context"
	"errors"
	"fmt"
)

// Evaluator-side future integrations. Independent evaluation of frozen
// Brain outputs (commit, then reveal) and model lineage, which carries
// training-label lineage, are evaluator-only: these types live here, never
// in internal/providers, and nothing here flows back to the Brain plane
// (pinned by internal/boundary_test.go).

// Measure is one named evaluation measure.
type Measure struct {
	Name  string  `json:"name"`
	Value float64 `json:"value"`
}

// EvaluationRecord is the shared shape of odys.{detection,rca,xai,decision}
// .evaluation.v1: a frozen Brain output (by digest) scored against the
// sealed truth.
type EvaluationRecord struct {
	SubjectSHA256       string    `json:"subject_sha256"`
	TruthSeal           string    `json:"truth_seal"`
	Verdict             string    `json:"verdict"`
	Measures            []Measure `json:"measures"`
	EvaluatorToolSHA256 string    `json:"evaluator_tool_sha256"`
}

// Absence explains why an evaluator capability has no data.
type Absence struct {
	State    string // NOT_IMPLEMENTED or UNAVAILABLE
	Reason   string
	Contract string
}

// FrozenOutputEvaluator scores frozen Brain outputs. kind is detection,
// rca, xai or decision.
type FrozenOutputEvaluator interface {
	Evaluations(ctx context.Context, kind string) ([]EvaluationRecord, *Absence)
}

// Lineage statuses (odys.model.lineage.v1).
const (
	LineageHistorical = "HISTORICAL_NOT_DEPLOYED"
	LineageRegistered = "REGISTERED"
	LineageDeployed   = "DEPLOYED"
)

// DeploymentEvidence is what would justify DEPLOYED. No verifier for it
// exists in v1.
type DeploymentEvidence struct {
	Environment    string
	ArtifactSHA256 string
	ObservedAt     string
}

// ModelLineage is odys.model.lineage.v1 plus the (never serialized)
// deployment evidence a DEPLOYED claim would need.
type ModelLineage struct {
	ModelID                  string              `json:"model_id"`
	Status                   string              `json:"status"`
	ArtifactSHA256           string              `json:"artifact_sha256"`
	TrainingCatalogueVersion string              `json:"training_catalogue_version"`
	SourceRef                string              `json:"source_ref"`
	Deployment               *DeploymentEvidence `json:"-"`
}

// LineageSource lists model lineage.
type LineageSource interface {
	Lineage(ctx context.Context) ([]ModelLineage, *Absence)
}

// ErrDeploymentUnverified refuses a lineage entry claiming DEPLOYED: no
// deployment verifier exists, so a historical artifact can never be shown
// as a deployed model.
var ErrDeploymentUnverified = errors.New("model lineage: DEPLOYED requires verified deployment evidence, and no deployment verifier exists in v1")

// ValidateLineage checks one lineage entry.
func ValidateLineage(l ModelLineage) error {
	switch l.Status {
	case LineageHistorical, LineageRegistered:
		if l.Deployment != nil {
			return fmt.Errorf("model lineage %s: deployment evidence on a %s entry", l.ModelID, l.Status)
		}

		return nil
	case LineageDeployed:
		return fmt.Errorf("%s: %w", l.ModelID, ErrDeploymentUnverified)
	}

	return fmt.Errorf("model lineage %s: unknown status %q", l.ModelID, l.Status)
}

type notConfiguredLineage struct{}

func (notConfiguredLineage) Lineage(context.Context) ([]ModelLineage, *Absence) {
	return nil, &Absence{State: "UNAVAILABLE", Reason: "NOT_CONFIGURED", Contract: "odys.model.lineage.v1"}
}

type notImplementedEvaluator struct{}

func (notImplementedEvaluator) Evaluations(_ context.Context, kind string) ([]EvaluationRecord, *Absence) {
	return nil, &Absence{State: "NOT_IMPLEMENTED", Contract: "odys." + kind + ".evaluation.v1"}
}

// Reasons for refusing provider data in v1.
const (
	ReasonProducerNotVerified = "PRODUCER_NOT_VERIFIED"
	ReasonLineageUnverified   = "LINEAGE_UNVERIFIED"
)
