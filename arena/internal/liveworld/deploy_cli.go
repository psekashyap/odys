package liveworld

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/psekashyap/odys/arena/internal/materialize"
	"github.com/psekashyap/odys/arena/internal/traffic"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

const (
	currentRedisImage = "redis:7@sha256:" +
		"71da9275c5f3fcb97d0fa0c8c5b36cc995327265420f17a04bfd544f458059f7"

	currentPostgresImage = "postgres:16@sha256:" +
		"f1c3376c26f2609ab9f29f71f824103fe2fcd8ee0346485cb6122a4f93df6f94"
	currentRabbitMQImage = "rabbitmq:4.3.5-alpine@sha256:" +
		"3486d98205df3d6395ed70e7924baa13b561cbac54116c0ddae5b0b7382bbabd"

	currentKafkaImage = "apache/kafka@sha256:" +
		"77e3df9054047a88b520d0cc46e16696d3b22022e1d580aeccd2632df6532837"

	// currentMinIOImage is the default MinIO image of every MinIO world: the
	// public Chainguard MinIO build (RELEASE.2026-09-22T19-25-18Z), pinned by
	// its digest, the image the nine-family lane qualified (world pod spec,
	// TestMinIOBackendIntegration, F09 Gate-A and E2). The former default
	// pointed at a retired private registry and could not be pulled. MinIO
	// no longer publishes images to Docker Hub (minio/minio is gone), and
	// Chainguard's free tier keeps only a moving `latest` tag, so the pin is
	// the digest alone; the same build is mirrored as
	// docker.io/chainguard/minio.
	currentMinIOImage = "cgr.dev/chainguard/minio@sha256:" +
		"ad134b2dd572ae0d989d6807c3e45516cc75a34883a8021db2ff04be5d1d496a"
	// DiagnosticMinIOImage is kept as an accepted value of
	// EnvDiagnosticMinIOImage for older run configurations; it is the same
	// reference as currentMinIOImage.
	DiagnosticMinIOImage = "cgr.dev/chainguard/minio@sha256:" +
		"ad134b2dd572ae0d989d6807c3e45516cc75a34883a8021db2ff04be5d1d496a"
	currentOTelCollectorImage = "otel/opentelemetry-collector:0.96.0@sha256:" +
		"71ac13c2a9b875b953cf6b96af6f06897ba9be07f6f9c90b10d34865853e78d2"
)

// Arena-node sizing (docs/SCALE.md). Measured on the arena-node binary
// serving a generated large_dense leaf (4 ms CPU and 16 KiB allocation per
// request, OTLP export on): resident set 22.7 MiB idle, 27.1 MiB at 10 rps,
// 28.0 MiB at 50 rps, peak 31.8 MiB at 200 rps; CPU 0.041 cores at 10 rps,
// 0.215 at 50 rps, 0.674 at 200 rps. A world service sees a few rps, so the
// request is the 10 rps CPU with headroom (50m) and twice the 200 rps peak
// memory (64Mi). The limit stops one runaway service from starving the
// world: one core, and eight times the measured memory peak (256Mi).
const (
	arenaNodeRequestCPUMilli  = 50
	arenaNodeRequestMemoryMiB = 64
	arenaNodeLimitCPUMilli    = 1000
	arenaNodeLimitMemoryMiB   = 256
)

func defaultExecutionResourceProfile() materialize.ExecutionResourceProfile {
	return materialize.ExecutionResourceProfile{
		ArenaNode: materialize.PodResourceRequest{
			CPUMilli:  arenaNodeRequestCPUMilli,
			MemoryMiB: arenaNodeRequestMemoryMiB,
		},
		ArenaNodeLimit: &materialize.PodResourceRequest{
			CPUMilli:  arenaNodeLimitCPUMilli,
			MemoryMiB: arenaNodeLimitMemoryMiB,
		},
		Traffic: materialize.PodResourceRequest{
			CPUMilli:  50,
			MemoryMiB: 64,
		},
		Redis: materialize.PodResourceRequest{
			CPUMilli:  100,
			MemoryMiB: 128,
		},
		Postgres: materialize.PodResourceRequest{
			CPUMilli:  200,
			MemoryMiB: 256,
		},
		OTelCollector: materialize.PodResourceRequest{
			CPUMilli:  100,
			MemoryMiB: 128,
		},
	}
}

func defaultRabbitMQResourceRequest() materialize.PodResourceRequest {
	return materialize.PodResourceRequest{
		CPUMilli:  250,
		MemoryMiB: 512,
	}
}

func defaultKafkaResourceRequest() materialize.PodResourceRequest {
	return materialize.PodResourceRequest{
		CPUMilli:  500,
		MemoryMiB: 1024,
	}
}

func defaultMinIOResourceRequest() materialize.PodResourceRequest {
	return materialize.PodResourceRequest{
		CPUMilli:  250,
		MemoryMiB: 256,
	}
}

func parseDeployRequest(
	args []string,
) (deployRequest, error) {
	flags := flag.NewFlagSet(
		"deploy",
		flag.ContinueOnError,
	)

	flags.SetOutput(
		io.Discard,
	)

	seed := flags.Int64(
		"seed",
		0,
		"",
	)

	regime := flags.String(
		"regime",
		"",
		"",
	)

	generatorSHA := flags.String(
		"generator-sha",
		"",
		"",
	)

	worldSchemaVersion := flags.String(
		"world-schema-version",
		"",
		"",
	)

	generationConfigVersion := flags.String(
		"generation-config-version",
		"",
		"",
	)

	// --load-profile is the requested deterministic healthy load profile
	// (generation config v4). It is world semantics, required with no
	// default: the generator refuses a missing or unknown profile.
	loadProfile := flags.String(
		"load-profile",
		"",
		"",
	)

	arenaImageDigest := flags.String(
		"arena-image-digest",
		"",
		"",
	)

	episodeID := flags.String(
		"episode-id",
		"",
		"",
	)

	profileName := flags.String(
		"profile-name",
		"",
		"",
	)
	clusterCPUMilli := flags.Int(
		"cluster-cpu-milli",
		0,
		"",
	)
	clusterMemoryMiB := flags.Int(
		"cluster-memory-mib",
		0,
		"",
	)
	clusterPods := flags.Int(
		"cluster-pods",
		0,
		"",
	)

	arenaImageRepository := flags.String(
		"arena-image-repository",
		"",
		"",
	)

	// --trace-sink asks for the episode-scoped trace plane. It is
	// execution/control-plane input only: the WorldSpec is byte-identical
	// either way, and without it the generated bundle is byte-for-byte the
	// DAY4_FINAL bundle.
	traceSink := flags.Bool(
		"trace-sink",
		false,
		"",
	)

	// --episode-steady-rps is the steady arrival rate an episode plan asks
	// this world's in-cluster generator to drive. Like --trace-sink it is
	// execution/control-plane input only: the generated WorldSpec is
	// byte-identical either way. Unset (0) keeps the generated world's own
	// traffic profile and rate, which is what arena-ctl deploys.
	episodeSteadyRPS := flags.Int(
		"episode-steady-rps",
		0,
		"",
	)

	// --episode-load-profile-traffic makes the episode's traffic the
	// world's own requested healthy load profile, executed exactly as
	// requested or refused before any workload is driven.
	episodeLoadProfileTraffic := flags.Bool(
		"episode-load-profile-traffic",
		false,
		"",
	)

	// --world-overrides is a V2 experiment contract's sealed world
	// inputs (worldgen.WorldOverrides) as strict JSON. Unset: today's world.
	worldOverrides := flags.String(
		"world-overrides",
		"",
		"",
	)

	if err := flags.Parse(args); err != nil {
		return deployRequest{}, fmt.Errorf(
			"parse deploy arguments: %w",
			err,
		)
	}

	if flags.NArg() != 0 {
		return deployRequest{}, fmt.Errorf(
			"deploy does not accept positional arguments",
		)
	}

	required := []struct {
		name  string
		value string
	}{
		{"regime", *regime},
		{"generator-sha", *generatorSHA},
		{"world-schema-version", *worldSchemaVersion},
		{"generation-config-version", *generationConfigVersion},
		{"load-profile", *loadProfile},
		{"arena-image-digest", *arenaImageDigest},
		{"episode-id", *episodeID},
		{"profile-name", *profileName},
		{"arena-image-repository", *arenaImageRepository},
	}

	for _, field := range required {
		if field.value == "" {
			return deployRequest{}, fmt.Errorf(
				"--%s is required",
				field.name,
			)
		}
	}

	clusterInputs := []struct {
		name  string
		value int
	}{
		{"cluster-cpu-milli", *clusterCPUMilli},
		{"cluster-memory-mib", *clusterMemoryMiB},
		{"cluster-pods", *clusterPods},
	}

	for _, field := range clusterInputs {
		if field.value <= 0 {
			return deployRequest{}, fmt.Errorf(
				"--%s must be > 0",
				field.name,
			)
		}
	}

	if err := worldgen.CheckLoadProfile(
		worldgen.HealthyLoadProfile(*loadProfile),
	); err != nil {
		return deployRequest{}, fmt.Errorf(
			"--load-profile: %w",
			err,
		)
	}

	if *episodeSteadyRPS < 0 || *episodeSteadyRPS > traffic.MaxRequestsPerSecond {
		return deployRequest{}, fmt.Errorf(
			"--episode-steady-rps must be in 1..%d",
			traffic.MaxRequestsPerSecond,
		)
	}

	if *episodeLoadProfileTraffic && *episodeSteadyRPS != 0 {
		return deployRequest{}, fmt.Errorf(
			"--episode-load-profile-traffic and --episode-steady-rps are exclusive: an episode drives one traffic plan",
		)
	}

	var overrides *worldgen.WorldOverrides
	if *worldOverrides != "" {
		dec := json.NewDecoder(strings.NewReader(*worldOverrides))
		dec.DisallowUnknownFields()
		var o worldgen.WorldOverrides
		if err := dec.Decode(&o); err != nil || dec.More() {
			return deployRequest{}, fmt.Errorf("--world-overrides is not one strict overrides object: %v", err)
		}
		if o.Schema != worldgen.WorldOverridesSchema || o.IsZero() {
			return deployRequest{}, fmt.Errorf("--world-overrides: schema %q with at least one override required", o.Schema)
		}
		overrides = &o
	}

	return deployRequest{
		EpisodeSteadyRPS:          *episodeSteadyRPS,
		EpisodeLoadProfileTraffic: *episodeLoadProfileTraffic,

		GenerationInput: worldgen.GenerationInput{
			Seed:                    *seed,
			Regime:                  *regime,
			GeneratorSHA:            *generatorSHA,
			WorldSchemaVersion:      *worldSchemaVersion,
			GenerationConfigVersion: *generationConfigVersion,
			LoadProfile:             worldgen.HealthyLoadProfile(*loadProfile),
			TraceSink:               *traceSink,
			Overrides:               overrides,
		},

		EpisodeID: *episodeID,

		Profile: materialize.DeploymentProfile{
			Resources: defaultExecutionResourceProfile(),
			ClusterCapacity: materialize.ClusterCapacitySpec{
				CPUMilli:  *clusterCPUMilli,
				MemoryMiB: *clusterMemoryMiB,
				Pods:      *clusterPods,
			},
			Name: *profileName,

			ArenaNodeImage: *arenaImageRepository + "@" +
				*arenaImageDigest,

			TrafficImage: *arenaImageRepository + "@" +
				*arenaImageDigest,

			RedisImage: currentRedisImage,

			PostgresImage: currentPostgresImage,

			OTelCollectorImage: currentOTelCollectorImage,
		},
	}, nil
}

// EnvDiagnosticMinIOImage selects DiagnosticMinIOImage for MinIO worlds.
const EnvDiagnosticMinIOImage = "ARENA_DIAGNOSTIC_MINIO_IMAGE"

// F09-MINIO-CONTRACT-1 (C10): the scientific MinIO image is a versioned,
// source-bound dependency contract, chosen by the human-approved run
// configuration (d9live RunConfig.MinIOImageContract) and handed to every
// stage as EnvMinIOImageContract; it is never an arbitrary reference.
//
//   - MinIOImageContractV1 is currentMinIOImage. It is the default: unset
//     or empty selects it.
//   - MinIOImageContractV2 is MinIOImageV2, the Chainguard build
//     (RELEASE.2026-09-22T19-25-18Z) the nine-family diagnostic lane
//     qualified (the world pod spec, TestMinIOBackendIntegration, F09
//     Gate-A and E2). Selecting it is a scientific dependency-contract
//     change a human approves; it does not claim equivalence with v1.
const (
	EnvMinIOImageContract = "ARENA_MINIO_IMAGE_CONTRACT"
	MinIOImageContractV1  = "arena.minio-image.v1"
	MinIOImageContractV2  = "arena.minio-image.v2"
	MinIOImageV2          = "cgr.dev/chainguard/minio@sha256:" +
		"ad134b2dd572ae0d989d6807c3e45516cc75a34883a8021db2ff04be5d1d496a"
)

// MinIOImageForContract is the one image a MinIO image contract pins.
func MinIOImageForContract(contract string) (string, error) {
	switch contract {
	case "", MinIOImageContractV1:
		return currentMinIOImage, nil
	case MinIOImageContractV2:
		return MinIOImageV2, nil
	}

	return "", fmt.Errorf("%s=%q is not a MinIO image contract (%s, %s)", EnvMinIOImageContract, contract, MinIOImageContractV1, MinIOImageContractV2)
}

// minIOImageForDeploy is the image of the selected MinIO image contract
// (EnvMinIOImageContract), or the diagnostic substitute when
// EnvDiagnosticMinIOImage names it exactly; any other value, or both
// switches at once, refuses the deploy (never an unpinned or arbitrary
// image).
func minIOImageForDeploy(lookup func(string) (string, bool)) (string, error) {
	contract, _ := lookup(EnvMinIOImageContract)
	v, ok := lookup(EnvDiagnosticMinIOImage)
	if contract != "" && ok && v != "" {
		return "", fmt.Errorf("%s and %s are both set: a world has exactly one MinIO image contract", EnvMinIOImageContract, EnvDiagnosticMinIOImage)
	}
	if contract != "" {
		return MinIOImageForContract(contract)
	}
	switch {
	case !ok || v == "":
		return currentMinIOImage, nil
	case v == DiagnosticMinIOImage:
		return DiagnosticMinIOImage, nil
	default:
		return "", fmt.Errorf("%s=%q is not the allowlisted diagnostic MinIO image %s", EnvDiagnosticMinIOImage, v, DiagnosticMinIOImage)
	}
}
