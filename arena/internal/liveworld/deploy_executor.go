package liveworld

import (
	"context"
	"fmt"
	"os"

	"github.com/psekashyap/odys/arena/internal/materialize"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

type manifestApplier interface {
	Apply(
		ctx context.Context,
		manifest []byte,
	) error
}

type clusterCapacityVerifier interface {
	Verify(
		ctx context.Context,
		capacity materialize.ClusterCapacitySpec,
	) error
}

type deployRequest struct {
	GenerationInput worldgen.GenerationInput
	EpisodeID       string
	Profile         materialize.DeploymentProfile
	// EpisodeSteadyRPS is the steady arrival rate an episode plan asks the
	// deployed world's generator to drive, before the world's own async
	// capacity policy clamps it. Zero means "drive the generated world's
	// own traffic", which is the DAY4_FINAL arena-ctl behaviour; an
	// episode always sets it, because a Gate-B episode's traffic is an
	// experimental control and not a property of the generated world
	// (DB5-003, DB5-009). It is execution/control-plane input only: the
	// WorldSpec and the world bundle are byte-identical either way.
	EpisodeSteadyRPS int
	// EpisodeLoadProfileTraffic makes the episode's traffic the world's own
	// requested Factory-v4 healthy load profile (episodeTraffic).
	EpisodeLoadProfileTraffic bool
}

func effectiveDeploymentProfileForWorld(
	world worldgen.WorldSpec,
	profile materialize.DeploymentProfile,
) (materialize.DeploymentProfile, error) {
	minIORequired := false

	for _, datastore := range world.Datastores {
		if datastore.Kind == "minio" {
			minIORequired = true
			break
		}
	}

	if minIORequired {
		imageConfigured := profile.MinIOImage != ""
		resourcesConfigured := profile.Resources.MinIO != nil

		if imageConfigured != resourcesConfigured {
			return materialize.DeploymentProfile{}, fmt.Errorf(
				"minio deployment profile is partially configured",
			)
		}

		if !imageConfigured {
			image, err := minIOImageForDeploy(os.LookupEnv)
			if err != nil {
				return materialize.DeploymentProfile{}, err
			}
			minIOResources := defaultMinIOResourceRequest()
			profile.MinIOImage = image
			profile.Resources.MinIO = &minIOResources
		}
	}

	if world.AsyncTransport == nil {
		return profile, nil
	}

	switch world.AsyncTransport.Provider {
	case "redis_streams":
		return profile, nil

	case "rabbitmq":
		imageConfigured := profile.RabbitMQImage != ""
		resourcesConfigured := profile.Resources.RabbitMQ != nil

		if imageConfigured != resourcesConfigured {
			return materialize.DeploymentProfile{}, fmt.Errorf(
				"rabbitmq deployment profile is partially configured",
			)
		}

		if imageConfigured {
			return profile, nil
		}

		rabbitResources := defaultRabbitMQResourceRequest()

		profile.RabbitMQImage = currentRabbitMQImage
		profile.Resources.RabbitMQ = &rabbitResources

		return profile, nil

	case "kafka":
		imageConfigured := profile.KafkaImage != ""
		resourcesConfigured := profile.Resources.Kafka != nil

		if imageConfigured != resourcesConfigured {
			return materialize.DeploymentProfile{}, fmt.Errorf(
				"kafka deployment profile is partially configured",
			)
		}

		if imageConfigured {
			return profile, nil
		}

		kafkaResources := defaultKafkaResourceRequest()

		profile.KafkaImage = currentKafkaImage
		profile.Resources.Kafka = &kafkaResources

		return profile, nil

	default:
		return materialize.DeploymentProfile{}, fmt.Errorf(
			"unsupported async transport provider %q",
			world.AsyncTransport.Provider,
		)
	}
}

type deployExecutor struct {
	runtimeImagePreparer    runtimeImagePreparer
	applier                 manifestApplier
	capacityVerifier        clusterCapacityVerifier
	artifactRecorder        worldArtifactRecorder
	credentialProvisioner   minIOCredentialProvisioner
	clusterIdentityObserver clusterIdentityObserver
	requireClusterIdentity  bool

	buildProvenanceVerifier buildProvenanceVerifier
	requireBuildProvenance  bool
}

func (e deployExecutor) Prepare(
	ctx context.Context,
	request deployRequest,
) (PreparedDeployment, error) {
	if ctx == nil {
		return PreparedDeployment{}, fmt.Errorf(
			"deploy context is required",
		)
	}

	if e.applier == nil {
		return PreparedDeployment{}, fmt.Errorf(
			"manifest applier is required",
		)
	}
	if e.capacityVerifier == nil {
		return PreparedDeployment{}, fmt.Errorf(
			"cluster capacity verifier is required",
		)
	}

	if err := ctx.Err(); err != nil {
		return PreparedDeployment{}, fmt.Errorf(
			"deploy canceled before generation: %w",
			err,
		)
	}

	bundle, err := worldgen.Generate(
		request.GenerationInput,
	)
	if err != nil {
		return PreparedDeployment{}, fmt.Errorf(
			"generate world: %w",
			err,
		)
	}

	effectiveProfile, err :=
		effectiveDeploymentProfileForWorld(
			bundle.World,
			request.Profile,
		)
	if err != nil {
		return PreparedDeployment{}, fmt.Errorf(
			"resolve deployment profile for generated world: %w",
			err,
		)
	}

	var buildProvenance *verifiedBuildProvenance

	if e.requireBuildProvenance {
		if e.buildProvenanceVerifier == nil {
			return PreparedDeployment{}, fmt.Errorf(
				"build provenance verifier is required",
			)
		}

		provenanceRequest := buildProvenanceRequest{
			ClaimedGeneratorRevision: request.GenerationInput.GeneratorSHA,
			RuntimeImageReference:    effectiveProfile.ArenaNodeImage,
		}

		verified, err := e.buildProvenanceVerifier.Verify(
			ctx,
			provenanceRequest,
		)
		if err != nil {
			// Backend details are deliberately collapsed here.
			// Image-inspection or attestation diagnostics remain private.
			return PreparedDeployment{}, fmt.Errorf(
				"verify build provenance failed",
			)
		}

		if err := validateVerifiedBuildProvenance(
			provenanceRequest,
			verified,
		); err != nil {
			return PreparedDeployment{}, fmt.Errorf(
				"validate build provenance: %w",
				err,
			)
		}

		if effectiveProfile.TrafficImage !=
			effectiveProfile.ArenaNodeImage {

			return PreparedDeployment{}, fmt.Errorf(
				"traffic runtime image does not match verified Arena runtime image",
			)
		}

		verifiedCopy := verified
		buildProvenance = &verifiedCopy
	}

	if err := ctx.Err(); err != nil {
		return PreparedDeployment{}, fmt.Errorf(
			"deploy canceled before materialization: %w",
			err,
		)
	}

	materialized, err := materialize.Materialize(
		bundle,
		request.EpisodeID,
		effectiveProfile,
	)
	if err != nil {
		return PreparedDeployment{}, fmt.Errorf(
			"materialize world: %w",
			err,
		)
	}

	if err := ctx.Err(); err != nil {
		return PreparedDeployment{}, fmt.Errorf(
			"deploy canceled before cluster capacity verification: %w",
			err,
		)
	}

	clusterIdentity, err :=
		observeRequiredKubernetesClusterIdentity(
			ctx,
			e.clusterIdentityObserver,
			e.requireClusterIdentity,
		)
	if err != nil {
		return PreparedDeployment{}, fmt.Errorf(
			"observe Kubernetes execution target: %w",
			err,
		)
	}

	if err := e.capacityVerifier.Verify(
		ctx,
		effectiveProfile.ClusterCapacity,
	); err != nil {
		return PreparedDeployment{}, fmt.Errorf(
			"verify cluster capacity: %w",
			err,
		)
	}

	if e.runtimeImagePreparer != nil {
		if buildProvenance == nil {
			return PreparedDeployment{}, fmt.Errorf("verified build provenance is required for runtime image preparation")
		}
		if err := e.runtimeImagePreparer.Prepare(ctx, clusterIdentity, *buildProvenance); err != nil {
			return PreparedDeployment{}, fmt.Errorf("prepare runtime image failed")
		}
	}

	plan, err := buildEpisodeDeployPlanForTraffic(
		bundle,
		materialized,
		episodeTraffic{
			SteadyRPS:   request.EpisodeSteadyRPS,
			LoadProfile: request.EpisodeLoadProfileTraffic,
		},
	)
	if err != nil {
		return PreparedDeployment{}, fmt.Errorf(
			"build deploy plan: %w",
			err,
		)
	}

	credentialRequirements :=
		minIOCredentialRequirements(
			bundle.World,
			materialized.Namespace,
		)

	credentialContractSHA := ""
	var credentialNamespaceManifest []byte

	if len(credentialRequirements) > 0 {
		if e.credentialProvisioner == nil {
			return PreparedDeployment{}, fmt.Errorf(
				"MinIO credential provisioner is required",
			)
		}

		namespaceRaw, exists :=
			materialized.Files["manifests/namespace.yaml"]
		if !exists || len(namespaceRaw) == 0 {
			return PreparedDeployment{}, fmt.Errorf(
				"MinIO credential namespace manifest is required",
			)
		}

		credentialNamespaceManifest = append(
			[]byte(nil),
			namespaceRaw...,
		)

		credentialContractSHA, err =
			minIOCredentialContractSHA256(
				credentialRequirements,
			)
		if err != nil {
			return PreparedDeployment{}, fmt.Errorf(
				"derive MinIO credential contract: %w",
				err,
			)
		}
	}

	executionSHA := executionBundleSHA256(
		plan.BaselineManifestBytes,
		plan.TrafficManifestBytes,
	)

	episodeWorld, err := deriveEpisodeWorldIdentity(
		bundle,
		materialized,
	)
	if err != nil {
		return PreparedDeployment{}, fmt.Errorf(
			"derive episode world identity: %w",
			err,
		)
	}

	trafficDecision := plan.trafficDecision
	episodeWorld.ContentionReachable = worldgen.ContentionReachable(
		bundle.World,
		trafficDecision.EffectiveMilliRPS,
	)

	prepared := PreparedDeployment{
		generatedWorld: bundle.World,
		BaselineWorld: cloneDeployedWorld(
			plan.BaselineWorld,
		),
		CompleteWorld: cloneDeployedWorld(
			plan.CompleteWorld,
		),
		trafficIngress: append(
			[]string(nil),
			plan.trafficIngress...,
		),
		asyncExpectations: append(
			[]asyncExpectation(nil),
			plan.asyncExpectations...,
		),
		baselineManifestBytes: append(
			[]byte(nil),
			plan.BaselineManifestBytes...,
		),
		trafficManifestBytes: append(
			[]byte(nil),
			plan.TrafficManifestBytes...,
		),
		executionBundleSHA256: executionSHA,
		episodeWorld:          episodeWorld,
		clusterIdentity:       clusterIdentity,
		trafficDecision:       trafficDecision,
	}

	if err := validatePreparedDeployment(
		prepared,
	); err != nil {
		return PreparedDeployment{}, fmt.Errorf(
			"validate prepared deployment: %w",
			err,
		)
	}

	if err := validatePreparedExecutionBinding(
		prepared,
	); err != nil {
		return PreparedDeployment{}, fmt.Errorf(
			"validate prepared execution binding: %w",
			err,
		)
	}

	if err := ctx.Err(); err != nil {
		return PreparedDeployment{}, fmt.Errorf(
			"deploy canceled before private artifact recording: %w",
			err,
		)
	}

	if e.artifactRecorder == nil {
		return PreparedDeployment{}, fmt.Errorf(
			"world artifact recorder is required",
		)
	}

	artifact := controlPlaneWorldArtifact{
		GenerationInput: request.GenerationInput,

		WorldGeneratorRevision: request.GenerationInput.GeneratorSHA,
		ExecutionSourceSHA:     executionSourceSHAFromBuildProvenance(buildProvenance),

		WorldBundleSHA256: bundle.WorldBundleSHA256,
		WorldSeal:         bundle.WorldSeal,
		WorldFiles: cloneWorldFiles(
			bundle.Files,
		),

		EpisodeID:         request.EpisodeID,
		Namespace:         materialized.Namespace,
		DeploymentProfile: effectiveProfile,

		DeploymentProfileSHA256:  materialized.DeploymentProfileSHA256,
		MaterializedBundleSHA256: materialized.MaterializedBundleSHA256,
		ServiceDeploySHA: cloneServiceDeploySHA(
			materialized.ServiceDeploySHA,
		),

		ExecutionBundleSHA256: executionSHA,
		BuildProvenance:       buildProvenance,

		QualificationTrafficDecision: &trafficDecision,

		MinIOCredentialRequirements: cloneMinIOCredentialRequirements(
			credentialRequirements,
		),
		MinIOCredentialContractSHA256: credentialContractSHA,
		KubectlContext:                clusterIdentity.KubectlContext,
		KubernetesCluster:             clusterIdentity.KubernetesCluster,
		KubeSystemUID:                 clusterIdentity.KubeSystemUID,
	}

	if err := e.artifactRecorder.Record(
		ctx,
		artifact,
	); err != nil {
		return PreparedDeployment{}, fmt.Errorf(
			"record private world artifact failed",
		)
	}

	if len(credentialRequirements) > 0 {
		if err := ctx.Err(); err != nil {
			return PreparedDeployment{}, fmt.Errorf(
				"deploy canceled before MinIO credential provisioning: %w",
				err,
			)
		}

		if err := e.credentialProvisioner.Provision(
			ctx,
			append(
				[]byte(nil),
				credentialNamespaceManifest...,
			),
			cloneMinIOCredentialRequirements(
				credentialRequirements,
			),
		); err != nil {
			// Provisioner errors are intentionally collapsed here.
			// No kubectl diagnostics or credential-adjacent data cross
			// the deployment boundary.
			return PreparedDeployment{}, fmt.Errorf(
				"provision MinIO credentials failed",
			)
		}
	}

	if err := ctx.Err(); err != nil {
		return PreparedDeployment{}, fmt.Errorf(
			"deploy canceled before baseline apply: %w",
			err,
		)
	}

	if err := e.applier.Apply(
		ctx,
		prepared.baselineManifestBytes,
	); err != nil {
		// Do not surface kubectl stderr or manifest contents.
		return PreparedDeployment{}, fmt.Errorf(
			"apply baseline world failed",
		)
	}

	if err := ctx.Err(); err != nil {
		return PreparedDeployment{}, fmt.Errorf(
			"baseline deployment did not complete within caller context: %w",
			err,
		)
	}

	return clonePreparedDeployment(
		prepared,
	), nil
}

func (e deployExecutor) ActivateTraffic(
	ctx context.Context,
	prepared PreparedDeployment,
) error {
	if ctx == nil {
		return fmt.Errorf(
			"traffic activation context is required",
		)
	}

	if e.applier == nil {
		return fmt.Errorf(
			"manifest applier is required",
		)
	}

	if err := validatePreparedDeployment(
		prepared,
	); err != nil {
		return fmt.Errorf(
			"validate prepared deployment: %w",
			err,
		)
	}

	if err := validatePreparedExecutionBinding(
		prepared,
	); err != nil {
		return fmt.Errorf(
			"validate prepared execution binding: %w",
			err,
		)
	}

	if err := ctx.Err(); err != nil {
		return fmt.Errorf(
			"traffic activation canceled before apply: %w",
			err,
		)
	}

	if len(prepared.trafficManifestBytes) == 0 {
		if sameDeployedWorld(
			prepared.BaselineWorld,
			prepared.CompleteWorld,
		) {
			return nil
		}

		return fmt.Errorf(
			"traffic manifest stream is required",
		)
	}

	if e.requireClusterIdentity ||
		!prepared.clusterIdentity.isZero() {
		if err :=
			verifyKubernetesClusterBinding(
				ctx,
				e.clusterIdentityObserver,
				prepared.clusterIdentity,
			); err != nil {
			return fmt.Errorf(
				"verify traffic Kubernetes cluster binding: %w",
				err,
			)
		}
	}

	if err := e.applier.Apply(
		ctx,
		prepared.trafficManifestBytes,
	); err != nil {
		// Do not surface kubectl stderr or manifest contents.
		return fmt.Errorf(
			"apply traffic phase failed",
		)
	}

	if err := ctx.Err(); err != nil {
		return fmt.Errorf(
			"traffic activation did not complete within caller context: %w",
			err,
		)
	}

	return nil
}

// Execute remains only as a safe compatibility wrapper for older focused
// Gate07 tests. It prepares/applies the baseline phase and NEVER activates
// traffic.
// Execute remains only as a safe compatibility wrapper for older focused
// Gate07 tests. It prepares/applies the baseline phase and NEVER activates
// traffic.
func (e deployExecutor) Execute(
	ctx context.Context,
	request deployRequest,
) (DeployedWorld, error) {
	prepared, err := e.Prepare(
		ctx,
		request,
	)
	if err != nil {
		return DeployedWorld{}, err
	}

	return cloneDeployedWorld(
		prepared.BaselineWorld,
	), nil
}
