package liveworld

import (
	"context"

	"github.com/psekashyap/odys/arena/internal/materialize"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

type controlPlaneWorldArtifact struct {
	GenerationInput worldgen.GenerationInput

	WorldGeneratorRevision string `json:"world_generator_revision,omitempty"`
	ExecutionSourceSHA     string `json:"execution_source_sha,omitempty"`

	WorldBundleSHA256 string
	WorldSeal         worldgen.WorldSeal
	WorldFiles        map[string][]byte

	EpisodeID         string
	Namespace         string
	DeploymentProfile materialize.DeploymentProfile

	DeploymentProfileSHA256  string
	MaterializedBundleSHA256 string
	ServiceDeploySHA         map[string]string `json:"service_deploy_sha,omitempty"`

	ExecutionBundleSHA256 string `json:",omitempty"`

	BuildProvenance *verifiedBuildProvenance `json:"build_provenance,omitempty"`

	QualificationTrafficDecision *qualificationTrafficDecision `json:",omitempty"`

	MinIOCredentialRequirements   []minIOCredentialRequirement `json:",omitempty"`
	MinIOCredentialContractSHA256 string                       `json:",omitempty"`

	KubectlContext    string `json:"kubectl_context,omitempty"`
	KubernetesCluster string `json:"kubernetes_cluster,omitempty"`
	KubeSystemUID     string `json:"kube_system_uid,omitempty"`
}

func executionSourceSHAFromBuildProvenance(
	provenance *verifiedBuildProvenance,
) string {
	if provenance == nil {
		return ""
	}

	return provenance.GeneratorRevision
}

func cloneServiceDeploySHA(
	values map[string]string,
) map[string]string {
	if values == nil {
		return nil
	}

	cloned := make(
		map[string]string,
		len(values),
	)

	for service, deploySHA := range values {
		cloned[service] = deploySHA
	}

	return cloned
}

type worldArtifactRecorder interface {
	Record(
		ctx context.Context,
		artifact controlPlaneWorldArtifact,
	) error
}

func cloneWorldFiles(
	files map[string][]byte,
) map[string][]byte {
	if files == nil {
		return nil
	}

	cloned := make(
		map[string][]byte,
		len(files),
	)

	for name, raw := range files {
		cloned[name] = append(
			[]byte(nil),
			raw...,
		)
	}

	return cloned
}
