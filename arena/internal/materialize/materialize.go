package materialize

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/psekashyap/odys/arena/internal/config"
	"io"
	"regexp"
	"sort"
	"strings"

	"github.com/psekashyap/odys/arena/internal/worldgen"
)

const (
	namespacePrefix = "arena-"

	namespacePlaceholder       = "__ARENA_NAMESPACE__"
	logicalArenaNodeImage      = "__ARENA_NODE_IMAGE__"
	logicalArenaNodeCPU        = "__ARENA_NODE_CPU__"
	logicalArenaNodeMemory     = "__ARENA_NODE_MEMORY__"
	logicalTrafficCPU          = "__ARENA_TRAFFIC_CPU__"
	logicalTrafficMemory       = "__ARENA_TRAFFIC_MEMORY__"
	logicalRedisCPU            = "__ARENA_REDIS_CPU__"
	logicalRedisMemory         = "__ARENA_REDIS_MEMORY__"
	logicalPostgresCPU         = "__ARENA_POSTGRES_CPU__"
	logicalPostgresMemory      = "__ARENA_POSTGRES_MEMORY__"
	logicalRabbitMQCPU         = "__ARENA_RABBITMQ_CPU__"
	logicalRabbitMQMemory      = "__ARENA_RABBITMQ_MEMORY__"
	logicalKafkaCPU            = "__ARENA_KAFKA_CPU__"
	logicalKafkaMemory         = "__ARENA_KAFKA_MEMORY__"
	logicalMinIOCPU            = "__ARENA_MINIO_CPU__"
	logicalMinIOMemory         = "__ARENA_MINIO_MEMORY__"
	logicalOTelCollectorCPU    = "__ARENA_OTEL_COLLECTOR_CPU__"
	logicalOTelCollectorMemory = "__ARENA_OTEL_COLLECTOR_MEMORY__"
	logicalTrafficImage        = "__ARENA_TRAFFIC_IMAGE__"
	logicalRedisImage          = "__ARENA_REDIS_IMAGE__"
	logicalPostgresImage       = "__ARENA_POSTGRES_IMAGE__"
	logicalRabbitMQImage       = "__ARENA_RABBITMQ_IMAGE__"
	logicalKafkaImage          = "__ARENA_KAFKA_IMAGE__"
	logicalMinIOImage          = "__ARENA_MINIO_IMAGE__"
	logicalOTelCollectorImage  = "__ARENA_OTEL_COLLECTOR_IMAGE__"
)

var (
	runtimePlaceholderPattern = regexp.MustCompile(
		`__[A-Z0-9_]+__`,
	)

	episodeIDPattern = regexp.MustCompile(
		`^[a-z0-9](?:[a-z0-9-]*[a-z0-9])?$`,
	)

	profileNamePattern = regexp.MustCompile(
		`^[a-z0-9](?:[a-z0-9-]*[a-z0-9])?$`,
	)

	registryComponentPattern = regexp.MustCompile(
		`^[a-z0-9](?:[a-z0-9.-]*[a-z0-9])?(?::[0-9]+)?$`,
	)

	repositoryPathComponentPattern = regexp.MustCompile(
		`^[a-z0-9]+(?:[._-]+[a-z0-9]+)*$`,
	)
)

type PodResourceRequest struct {
	CPUMilli  int `json:"cpu_milli"`
	MemoryMiB int `json:"memory_mib"`
}

type ExecutionResourceProfile struct {
	ArenaNode     PodResourceRequest  `json:"arena_node"`
	Traffic       PodResourceRequest  `json:"traffic"`
	Redis         PodResourceRequest  `json:"redis"`
	Postgres      PodResourceRequest  `json:"postgres"`
	RabbitMQ      *PodResourceRequest `json:"rabbitmq,omitempty"`
	Kafka         *PodResourceRequest `json:"kafka,omitempty"`
	MinIO         *PodResourceRequest `json:"minio,omitempty"`
	OTelCollector PodResourceRequest  `json:"otel_collector"`
	// ArenaNodeLimit is the CPU and memory limit of every arena-node service
	// container (docs/SCALE.md). nil renders no limits block. The trace sink
	// keeps its own memory limit from the world's retention contract.
	ArenaNodeLimit *PodResourceRequest `json:"arena_node_limit,omitempty"`
}

func (r PodResourceRequest) validate(name string) error {
	if r.CPUMilli <= 0 {
		return fmt.Errorf("%s cpu_milli must be > 0", name)
	}
	if r.MemoryMiB <= 0 {
		return fmt.Errorf("%s memory_mib must be > 0", name)
	}
	return nil
}

func (r ExecutionResourceProfile) Validate() error {
	items := []struct {
		name string
		req  PodResourceRequest
	}{
		{"arena_node", r.ArenaNode},
		{"traffic", r.Traffic},
		{"redis", r.Redis},
		{"postgres", r.Postgres},
		{"otel_collector", r.OTelCollector},
	}

	for _, item := range items {
		if err := item.req.validate(item.name); err != nil {
			return err
		}
	}

	if r.RabbitMQ != nil {
		if err := r.RabbitMQ.validate(
			"rabbitmq",
		); err != nil {
			return err
		}
	}

	if r.Kafka != nil {
		if err := r.Kafka.validate(
			"kafka",
		); err != nil {
			return err
		}
	}

	if r.MinIO != nil {
		if err := r.MinIO.validate(
			"minio",
		); err != nil {
			return err
		}
	}

	if r.ArenaNodeLimit != nil {
		if err := r.ArenaNodeLimit.validate("arena_node_limit"); err != nil {
			return err
		}
		if r.ArenaNodeLimit.CPUMilli < r.ArenaNode.CPUMilli ||
			r.ArenaNodeLimit.MemoryMiB < r.ArenaNode.MemoryMiB {
			return fmt.Errorf("arena_node_limit must not be below the arena_node request")
		}
	}
	return nil
}

// withArenaNodeLimits renders the arena-node limits block right after the
// memory request line of a service deployment's only container, at the
// indentation of its requests block.
func withArenaNodeLimits(text string, memoryRequestLine string, limit PodResourceRequest) (string, error) {
	if strings.Count(text, memoryRequestLine) != 1 {
		return "", fmt.Errorf("arena-node memory request line count=%d want=1", strings.Count(text, memoryRequestLine))
	}
	at := strings.Index(text, memoryRequestLine)
	lineStart := strings.LastIndex(text[:at], "\n") + 1
	indent := text[lineStart:at]
	if strings.TrimLeft(indent, " ") != "" || len(indent) < 2 {
		return "", fmt.Errorf("arena-node memory request is not an indented YAML line")
	}
	if strings.Contains(text, "\n"+indent[2:]+"limits:\n") {
		return "", fmt.Errorf("arena-node deployment already declares limits")
	}
	end := at + len(memoryRequestLine)
	block := fmt.Sprintf("%slimits:\n%scpu: \"%dm\"\n%smemory: \"%dMi\"\n",
		indent[2:], indent, limit.CPUMilli, indent, limit.MemoryMiB)
	return text[:end] + block + text[end:], nil
}

type ClusterCapacitySpec struct {
	CPUMilli  int `json:"cpu_milli"`
	MemoryMiB int `json:"memory_mib"`
	Pods      int `json:"pods"`
}

func (c ClusterCapacitySpec) Validate() error {
	if c.CPUMilli <= 0 {
		return fmt.Errorf(
			"cluster capacity cpu_milli must be > 0",
		)
	}

	if c.MemoryMiB <= 0 {
		return fmt.Errorf(
			"cluster capacity memory_mib must be > 0",
		)
	}

	if c.Pods <= 0 {
		return fmt.Errorf(
			"cluster capacity pods must be > 0",
		)
	}

	return nil
}

type DeploymentProfile struct {
	Resources          ExecutionResourceProfile `json:"resources"`
	ClusterCapacity    ClusterCapacitySpec      `json:"cluster_capacity"`
	Name               string                   `json:"name"`
	ArenaNodeImage     string                   `json:"arena_node_image"`
	TrafficImage       string                   `json:"traffic_image"`
	RedisImage         string                   `json:"redis_image"`
	PostgresImage      string                   `json:"postgres_image"`
	RabbitMQImage      string                   `json:"rabbitmq_image,omitempty"`
	KafkaImage         string                   `json:"kafka_image,omitempty"`
	MinIOImage         string                   `json:"minio_image,omitempty"`
	OTelCollectorImage string                   `json:"otel_collector_image"`
}

type Result struct {
	Namespace                string
	DeploymentProfileSHA256  string
	MaterializedBundleSHA256 string
	ServiceDeploySHA         map[string]string
	Files                    map[string][]byte
}

func (p DeploymentProfile) Validate() error {
	if p.Name == "" {
		return fmt.Errorf(
			"deployment profile name is required",
		)
	}

	if strings.TrimSpace(p.Name) != p.Name {
		return fmt.Errorf(
			"deployment profile name must not contain surrounding whitespace",
		)
	}

	if len(p.Name) > 63 ||
		!profileNamePattern.MatchString(p.Name) {
		return fmt.Errorf(
			"deployment profile name %q must be lowercase DNS-label compatible",
			p.Name,
		)
	}

	images := []struct {
		name  string
		value string
	}{
		{"arena_node_image", p.ArenaNodeImage},
		{"traffic_image", p.TrafficImage},
		{"redis_image", p.RedisImage},
		{"postgres_image", p.PostgresImage},
		{"otel_collector_image", p.OTelCollectorImage},
	}

	for _, image := range images {
		if err := validateImmutableImageReference(
			image.name,
			image.value,
		); err != nil {
			return err
		}
	}

	rabbitImageConfigured :=
		strings.TrimSpace(p.RabbitMQImage) != ""
	rabbitResourcesConfigured :=
		p.Resources.RabbitMQ != nil

	if rabbitImageConfigured !=
		rabbitResourcesConfigured {
		return fmt.Errorf(
			"rabbitmq_image and rabbitmq resources must be configured together",
		)
	}

	if rabbitImageConfigured {
		if err := validateImmutableImageReference(
			"rabbitmq_image",
			p.RabbitMQImage,
		); err != nil {
			return err
		}
	}

	kafkaImageConfigured :=
		strings.TrimSpace(p.KafkaImage) != ""
	kafkaResourcesConfigured :=
		p.Resources.Kafka != nil

	if kafkaImageConfigured !=
		kafkaResourcesConfigured {
		return fmt.Errorf(
			"kafka_image and kafka resources must be configured together",
		)
	}

	if kafkaImageConfigured {
		if err := validateImmutableImageReference(
			"kafka_image",
			p.KafkaImage,
		); err != nil {
			return err
		}
	}

	minioImageConfigured :=
		strings.TrimSpace(p.MinIOImage) != ""
	minioResourcesConfigured :=
		p.Resources.MinIO != nil

	if minioImageConfigured !=
		minioResourcesConfigured {
		return fmt.Errorf(
			"minio_image and minio resources must be configured together",
		)
	}

	if minioImageConfigured {
		if err := validateImmutableImageReference(
			"minio_image",
			p.MinIOImage,
		); err != nil {
			return err
		}
	}

	if err := p.Resources.Validate(); err != nil {
		return fmt.Errorf(
			"validate execution resources: %w",
			err,
		)
	}

	if err := p.ClusterCapacity.Validate(); err != nil {
		return err
	}

	return nil
}

func validateImmutableImageRepository(
	name string,
	value string,
) error {
	components := strings.Split(
		value,
		"/",
	)

	if len(components) == 0 {
		return fmt.Errorf(
			"%s repository is required",
			name,
		)
	}

	for _, component := range components {
		if component == "" {
			return fmt.Errorf(
				"%s repository contains an empty path component",
				name,
			)
		}
	}

	lastIndex :=
		len(components) - 1

	last :=
		components[lastIndex]

	// The immutable reference may retain an ordinary image tag
	// before the digest, for example redis:7@sha256:...
	//
	// Only the final path component can carry that tag.
	if tagIndex := strings.LastIndex(
		last,
		":",
	); tagIndex >= 0 {
		if tagIndex == 0 ||
			tagIndex == len(last)-1 {

			return fmt.Errorf(
				"%s repository has an invalid tag boundary",
				name,
			)
		}

		components[lastIndex] =
			last[:tagIndex]
	}

	repositoryStart := 0

	if len(components) > 1 {
		first := components[0]

		// Follow familiar container-image naming:
		// a first component containing "." or ":" or equal to
		// "localhost" is the registry authority.
		if first == "localhost" ||
			strings.Contains(first, ".") ||
			strings.Contains(first, ":") {

			if !registryComponentPattern.MatchString(
				first,
			) {
				return fmt.Errorf(
					"%s registry component %q is invalid",
					name,
					first,
				)
			}

			repositoryStart = 1
		}
	}

	if repositoryStart >= len(components) {
		return fmt.Errorf(
			"%s repository path is required",
			name,
		)
	}

	for _, component := range components[repositoryStart:] {

		if !repositoryPathComponentPattern.MatchString(
			component,
		) {
			return fmt.Errorf(
				"%s repository path component %q is invalid",
				name,
				component,
			)
		}
	}

	return nil
}

func validateImmutableImageReference(
	name string,
	value string,
) error {
	if value == "" {
		return fmt.Errorf(
			"%s is required",
			name,
		)
	}

	if strings.TrimSpace(value) != value ||
		strings.ContainsAny(value, " \t\r\n") {
		return fmt.Errorf(
			"%s must not contain whitespace",
			name,
		)
	}

	if strings.Contains(value, "://") {
		return fmt.Errorf(
			"%s must not contain a URL scheme",
			name,
		)
	}

	const separator = "@sha256:"

	parts := strings.Split(value, separator)
	if len(parts) != 2 ||
		parts[0] == "" ||
		len(parts[1]) != 64 {
		return fmt.Errorf(
			"%s must be an immutable image reference ending in @sha256:<64 lowercase hex>",
			name,
		)
	}

	if err := validateImmutableImageRepository(
		name,
		parts[0],
	); err != nil {
		return err
	}

	for _, ch := range parts[1] {
		if (ch < '0' || ch > '9') &&
			(ch < 'a' || ch > 'f') {
			return fmt.Errorf(
				"%s digest must contain lowercase hexadecimal only",
				name,
			)
		}
	}

	return nil
}

func ProfileSHA256(
	profile DeploymentProfile,
) (string, error) {
	if err := profile.Validate(); err != nil {
		return "", err
	}

	raw, err := json.Marshal(profile)
	if err != nil {
		return "", fmt.Errorf(
			"encode deployment profile: %w",
			err,
		)
	}

	sum := sha256.Sum256(raw)

	return hex.EncodeToString(
		sum[:],
	), nil
}

func Materialize(
	source worldgen.Bundle,
	episodeID string,
	profile DeploymentProfile,
) (Result, error) {
	if err := validateEpisodeID(
		episodeID,
	); err != nil {
		return Result{}, err
	}

	if err := profile.Validate(); err != nil {
		return Result{}, fmt.Errorf(
			"validate deployment profile: %w",
			err,
		)
	}

	if source.WorldBundleSHA256 == "" {
		return Result{}, fmt.Errorf(
			"source world bundle hash is required",
		)
	}

	if len(source.Files) == 0 {
		return Result{}, fmt.Errorf(
			"source world bundle files are required",
		)
	}

	profileSHA, err := ProfileSHA256(
		profile,
	)
	if err != nil {
		return Result{}, fmt.Errorf(
			"hash deployment profile: %w",
			err,
		)
	}

	namespace, err := EpisodeNamespace(
		episodeID,
	)
	if err != nil {
		return Result{}, err
	}

	files := cloneFiles(
		source.Files,
	)

	namespaceReplacements := 0

	paths := make(
		[]string,
		0,
		len(files),
	)

	for path := range files {
		paths = append(
			paths,
			path,
		)
	}

	sort.Strings(paths)

	imageCounts := map[string]int{
		"arena_node":     0,
		"traffic":        0,
		"redis":          0,
		"postgres":       0,
		"rabbitmq":       0,
		"kafka":          0,
		"minio":          0,
		"otel_collector": 0,
	}

	datastoreDeploymentKinds := make(
		map[string]string,
		len(source.World.Datastores),
	)

	expectedProviderImages := map[string]int{
		"redis":    0,
		"postgres": 0,
		"rabbitmq": 0,
		"kafka":    0,
		"minio":    0,
	}

	for _, resource := range source.World.Datastores {
		switch resource.Kind {
		case "redis", "postgres", "minio":
		default:
			return Result{}, fmt.Errorf(
				"unsupported datastore resource %q kind %q",
				resource.Name,
				resource.Kind,
			)
		}

		if resource.Kind == "minio" &&
			(profile.MinIOImage == "" ||
				profile.Resources.MinIO == nil) {
			return Result{}, fmt.Errorf(
				"MinIO world requires minio_image and minio execution resources",
			)
		}

		deploymentPath := "manifests/infra/" +
			resource.Name +
			"-deployment.yaml"

		if _, duplicate := datastoreDeploymentKinds[deploymentPath]; duplicate {
			return Result{}, fmt.Errorf(
				"duplicate datastore deployment path %q",
				deploymentPath,
			)
		}

		datastoreDeploymentKinds[deploymentPath] =
			resource.Kind

		expectedProviderImages[resource.Kind]++
	}

	rabbitDeploymentPath := ""
	kafkaDeploymentPath := ""

	if source.World.AsyncTransport != nil {
		switch source.World.AsyncTransport.Provider {
		case "redis_streams":
			// No separate provider workload. Historical and explicit
			// Redis Streams realizations continue to use the existing
			// datastore-backed Redis deployment.

		case "rabbitmq":
			if source.World.AsyncTransport.ResourceName == "" {
				return Result{}, fmt.Errorf(
					"RabbitMQ async transport resource name is required",
				)
			}

			if profile.RabbitMQImage == "" ||
				profile.Resources.RabbitMQ == nil {
				return Result{}, fmt.Errorf(
					"RabbitMQ world requires rabbitmq_image and rabbitmq execution resources",
				)
			}

			rabbitDeploymentPath =
				"manifests/infra/" +
					source.World.AsyncTransport.ResourceName +
					"-deployment.yaml"

			expectedProviderImages["rabbitmq"] = 1

		case "kafka":
			if source.World.AsyncTransport.ResourceName == "" {
				return Result{}, fmt.Errorf(
					"Kafka async transport resource name is required",
				)
			}

			if profile.KafkaImage == "" ||
				profile.Resources.Kafka == nil {
				return Result{}, fmt.Errorf(
					"Kafka world requires kafka_image and kafka execution resources",
				)
			}

			kafkaDeploymentPath =
				"manifests/infra/" +
					source.World.AsyncTransport.ResourceName +
					"-deployment.yaml"

			// K5-C deliberately uses the pinned image for
			// both config init and broker containers.
			expectedProviderImages["kafka"] = 2

		default:
			return Result{}, fmt.Errorf(
				"unsupported async transport provider %q",
				source.World.AsyncTransport.Provider,
			)
		}
	}

	for _, path := range paths {
		if !strings.HasPrefix(
			path,
			"manifests/",
		) {
			continue
		}

		text := string(
			files[path],
		)

		namespaceReplacements += strings.Count(
			text,
			namespacePlaceholder,
		)

		text = strings.ReplaceAll(
			text,
			namespacePlaceholder,
			namespace,
		)

		imageKey := ""
		image := ""

		switch {
		case path == "manifests/traffic/deployment.yaml":
			imageKey = "traffic"
			image = profile.TrafficImage

		case datastoreDeploymentKinds[path] == "redis":
			imageKey = "redis"
			image = profile.RedisImage

		case datastoreDeploymentKinds[path] == "postgres":
			imageKey = "postgres"
			image = profile.PostgresImage

		case datastoreDeploymentKinds[path] == "minio":
			imageKey = "minio"
			image = profile.MinIOImage

		case rabbitDeploymentPath != "" &&
			path == rabbitDeploymentPath:
			imageKey = "rabbitmq"
			image = profile.RabbitMQImage

		case kafkaDeploymentPath != "" &&
			path == kafkaDeploymentPath:
			imageKey = "kafka"
			image = profile.KafkaImage

		case path == "manifests/infra/otel-deployment.yaml":
			imageKey = "otel_collector"
			image = profile.OTelCollectorImage

		// The episode-scoped trace sink ships in the Arena runtime image
		// and takes the Arena node CPU request, so it needs no profile
		// field, no second digest and no second image-preparation path.
		// Its memory is NOT the Arena node request: it is the world's
		// retention contract worldgen renders with the sink's retention
		// bounds (LD-001, D6-TR-01), so the manifest carries no memory
		// placeholder.
		// It is only present when the world was generated with the trace
		// plane enabled.
		case path == traceSinkManifest:
			imageKey = "arena_node"
			image = profile.ArenaNodeImage

		case strings.HasPrefix(
			path,
			"manifests/services/",
		) &&
			strings.HasSuffix(
				path,
				"/deployment.yaml",
			):
			imageKey = "arena_node"
			image = profile.ArenaNodeImage
		}

		if image != "" {
			expectedPlaceholder :=
				imagePlaceholderForKey(imageKey)
			if expectedPlaceholder == "" {
				return Result{}, fmt.Errorf(
					"unknown image key %q for %s",
					imageKey,
					path,
				)
			}

			expectedImageFields := 1

			if imageKey == "kafka" {
				expectedImageFields = 2
			}

			updated, replacements, err :=
				replaceManifestImageCount(
					text,
					expectedPlaceholder,
					image,
					expectedImageFields,
				)
			if err != nil {
				return Result{}, fmt.Errorf(
					"materialize image for %s: %w",
					path,
					err,
				)
			}

			text = updated
			imageCounts[imageKey] += replacements

			request, cpuPlaceholder, memoryPlaceholder, err :=
				resourceMaterializationForKey(
					profile.Resources,
					imageKey,
				)
			if err != nil {
				return Result{}, fmt.Errorf(
					"resolve resources for %s: %w",
					path,
					err,
				)
			}

			if strings.Count(text, cpuPlaceholder) != 1 {
				return Result{}, fmt.Errorf(
					"manifest %s %s CPU placeholder count=%d want=1",
					path,
					imageKey,
					strings.Count(text, cpuPlaceholder),
				)
			}

			wantMemoryPlaceholders := 1
			if path == traceSinkManifest {
				wantMemoryPlaceholders = 0
			}

			if strings.Count(text, memoryPlaceholder) != wantMemoryPlaceholders {
				return Result{}, fmt.Errorf(
					"manifest %s %s memory placeholder count=%d want=%d",
					path,
					imageKey,
					strings.Count(text, memoryPlaceholder),
					wantMemoryPlaceholders,
				)
			}

			text = strings.Replace(
				text,
				cpuPlaceholder,
				fmt.Sprintf(
					"%dm",
					request.CPUMilli,
				),
				1,
			)

			memoryRequestLine := fmt.Sprintf("memory: \"%dMi\"\n", request.MemoryMiB)
			text = strings.Replace(
				text,
				memoryPlaceholder,
				fmt.Sprintf(
					"%dMi",
					request.MemoryMiB,
				),
				1,
			)

			if imageKey == "arena_node" && path != traceSinkManifest &&
				profile.Resources.ArenaNodeLimit != nil {
				text, err = withArenaNodeLimits(text, memoryRequestLine, *profile.Resources.ArenaNodeLimit)
				if err != nil {
					return Result{}, fmt.Errorf("arena-node limits for %s: %w", path, err)
				}
			}
		}

		if err := validateMaterializedRuntimePlaceholders(
			path,
			text,
		); err != nil {
			return Result{}, err
		}

		files[path] = []byte(
			text,
		)
	}

	if namespaceReplacements == 0 {
		return Result{}, fmt.Errorf(
			"source bundle contains no namespace placeholders to materialize",
		)
	}

	if imageCounts["arena_node"] == 0 {
		return Result{}, fmt.Errorf(
			"source bundle contains no Arena node deployments",
		)
	}

	for _, key := range []string{
		"traffic",
		"otel_collector",
	} {
		if imageCounts[key] != 1 {
			return Result{}, fmt.Errorf(
				"materialized image count for %s=%d want=1",
				key,
				imageCounts[key],
			)
		}
	}

	for _, key := range []string{
		"redis",
		"postgres",
		"rabbitmq",
		"kafka",
		"minio",
	} {
		want := expectedProviderImages[key]

		if imageCounts[key] != want {
			return Result{}, fmt.Errorf(
				"materialized image count for %s=%d want=%d",
				key,
				imageCounts[key],
				want,
			)
		}
	}

	serviceDeploySHA, err :=
		materializeServiceDeployIdentities(
			files,
			source,
			profile,
		)
	if err != nil {
		return Result{}, fmt.Errorf(
			"materialize service deployment identities: %w",
			err,
		)
	}

	observationRaw, ok := source.Files["observation_template.json"]
	if !ok {
		return Result{}, fmt.Errorf(
			"source observation_template.json is required",
		)
	}

	observationTemplate, err := decodeObservationTemplate(
		observationRaw,
	)
	if err != nil {
		return Result{}, fmt.Errorf(
			"decode observation template: %w",
			err,
		)
	}

	observation := BrainObservation{
		ObservationSchemaVersion: observationTemplate.ObservationSchemaVersion,
		WorldSchemaVersion:       observationTemplate.WorldSchemaVersion,
		GeneratorSHA:             observationTemplate.GeneratorSHA,
		ServiceCount:             observationTemplate.ServiceCount,
		TelemetryPolicy:          observationTemplate.TelemetryPolicy,
		EpisodeID:                episodeID,
	}

	observationBytes, err := canonicalJSON(
		observation,
	)
	if err != nil {
		return Result{}, fmt.Errorf(
			"encode materialized observation: %w",
			err,
		)
	}

	if strings.Contains(
		string(observationBytes),
		source.WorldBundleSHA256,
	) {
		return Result{}, fmt.Errorf(
			"materialized observation leaks private world bundle hash",
		)
	}

	files["observation.json"] =
		observationBytes

	worldTruthRaw, ok := source.Files["world_truth.json"]
	if !ok {
		return Result{}, fmt.Errorf(
			"source world_truth.json is required",
		)
	}

	if _, err := decodeJSONObject(worldTruthRaw); err != nil {
		return Result{}, fmt.Errorf(
			"decode world truth: %w",
			err,
		)
	}

	files["world_truth.json"] =
		append([]byte(nil), worldTruthRaw...)

	clusterReport, err := evaluateClusterCapacity(
		source,
		profile,
	)
	if err != nil {
		return Result{}, err
	}

	clusterReportRaw, err := json.Marshal(
		clusterReport,
	)
	if err != nil {
		return Result{}, fmt.Errorf(
			"encode cluster capacity report: %w",
			err,
		)
	}

	files["private/cluster_capacity.json"] =
		clusterReportRaw

	materializedSHA := filesSHA256(
		files,
	)

	return Result{
		Namespace: namespace,

		DeploymentProfileSHA256: profileSHA,

		MaterializedBundleSHA256: materializedSHA,
		ServiceDeploySHA:         serviceDeploySHA,

		Files: files,
	}, nil
}

type clusterCapacityValues struct {
	CPUMilli  int `json:"cpu_milli"`
	MemoryMiB int `json:"memory_mib"`
	Pods      int `json:"pods"`
}

type clusterHeadroomPercent struct {
	CPU    int `json:"cpu"`
	Memory int `json:"memory"`
	Pods   int `json:"pods"`
}

type clusterWorkloadCounts struct {
	ArenaNode     int `json:"arena_node"`
	Traffic       int `json:"traffic"`
	Redis         int `json:"redis"`
	Postgres      int `json:"postgres"`
	RabbitMQ      int `json:"rabbitmq,omitempty"`
	Kafka         int `json:"kafka,omitempty"`
	MinIO         int `json:"minio,omitempty"`
	OTelCollector int `json:"otel_collector"`
	// TraceSink is 1 when the bundle carries the episode trace sink. Its
	// memory is the fixed worldgen retention contract, not a profile
	// field, and it was previously not counted at all (LD-001).
	TraceSink int `json:"trace_sink,omitempty"`
}

// traceSinkManifest is the bundle path of the trace sink Deployment.
const traceSinkManifest = "manifests/infra/trace-sink-deployment.yaml"

type clusterCapacityReport struct {
	Capacity        clusterCapacityValues  `json:"capacity"`
	Requested       clusterCapacityValues  `json:"requested"`
	SafeLimit       clusterCapacityValues  `json:"safe_limit"`
	HeadroomPercent clusterHeadroomPercent `json:"headroom_percent"`
	WorkloadCounts  clusterWorkloadCounts  `json:"workload_counts"`
	RequestedPVCs   int                    `json:"requested_pvcs"`
	WithinCapacity  bool                   `json:"within_capacity"`
}

func evaluateClusterCapacity(
	source worldgen.Bundle,
	profile DeploymentProfile,
) (clusterCapacityReport, error) {
	counts := clusterWorkloadCounts{
		ArenaNode:     len(source.World.Services),
		Traffic:       1,
		OTelCollector: 1,
	}
	// A V2 replica override (worldgen.WorldOverrides) requests one more
	// arena-node pod per extra replica; nil adds nothing.
	if o := source.World.Overrides; o != nil {
		for _, r := range o.Replicas {
			counts.ArenaNode += r.Replicas - 1
		}
	}

	for _, resource := range source.World.Datastores {
		switch resource.Kind {
		case "redis":
			counts.Redis++

		case "postgres":
			counts.Postgres++

		case "minio":
			counts.MinIO++

		default:
			return clusterCapacityReport{}, fmt.Errorf(
				"cluster capacity encountered unsupported datastore kind %q",
				resource.Kind,
			)
		}
	}

	traceSinkMemoryMiB := 0
	if _, ok := source.Files[traceSinkManifest]; ok {
		counts.TraceSink = 1
		contract, err := worldgen.TraceSinkContractForWorld(source.World)
		if err != nil {
			return clusterCapacityReport{}, fmt.Errorf("trace sink capacity: %w", err)
		}
		traceSinkMemoryMiB = contract.MemoryMiB
	}

	minioRequest := PodResourceRequest{}

	if counts.MinIO > 0 {
		if profile.Resources.MinIO == nil {
			return clusterCapacityReport{}, fmt.Errorf(
				"MinIO cluster capacity requires execution resources",
			)
		}

		minioRequest =
			*profile.Resources.MinIO
	}

	rabbitRequest := PodResourceRequest{}
	kafkaRequest := PodResourceRequest{}

	if source.World.AsyncTransport != nil {
		switch source.World.AsyncTransport.Provider {
		case "redis_streams":
			// Existing Redis workload accounting is already captured
			// through World.Datastores.

		case "rabbitmq":
			if profile.Resources.RabbitMQ == nil {
				return clusterCapacityReport{}, fmt.Errorf(
					"RabbitMQ cluster capacity requires execution resources",
				)
			}

			counts.RabbitMQ = 1
			rabbitRequest =
				*profile.Resources.RabbitMQ

		case "kafka":
			if profile.Resources.Kafka == nil {
				return clusterCapacityReport{}, fmt.Errorf(
					"Kafka cluster capacity requires execution resources",
				)
			}

			counts.Kafka = 1

			kafkaRequest =
				*profile.Resources.Kafka

		default:
			return clusterCapacityReport{}, fmt.Errorf(
				"cluster capacity encountered unsupported async transport %q",
				source.World.AsyncTransport.Provider,
			)
		}
	}

	requested := clusterCapacityValues{
		CPUMilli: counts.ArenaNode*
			profile.Resources.ArenaNode.CPUMilli +
			counts.Traffic*
				profile.Resources.Traffic.CPUMilli +
			counts.Redis*
				profile.Resources.Redis.CPUMilli +
			counts.Postgres*
				profile.Resources.Postgres.CPUMilli +
			counts.RabbitMQ*
				rabbitRequest.CPUMilli +
			counts.Kafka*
				kafkaRequest.CPUMilli +
			counts.MinIO*
				minioRequest.CPUMilli +
			counts.OTelCollector*
				profile.Resources.OTelCollector.CPUMilli +
			counts.TraceSink*
				profile.Resources.ArenaNode.CPUMilli,

		MemoryMiB: counts.ArenaNode*
			profile.Resources.ArenaNode.MemoryMiB +
			counts.Traffic*
				profile.Resources.Traffic.MemoryMiB +
			counts.Redis*
				profile.Resources.Redis.MemoryMiB +
			counts.Postgres*
				profile.Resources.Postgres.MemoryMiB +
			counts.RabbitMQ*
				rabbitRequest.MemoryMiB +
			counts.Kafka*
				kafkaRequest.MemoryMiB +
			counts.MinIO*
				minioRequest.MemoryMiB +
			counts.OTelCollector*
				profile.Resources.OTelCollector.MemoryMiB +
			counts.TraceSink*
				traceSinkMemoryMiB,

		Pods: counts.ArenaNode +
			counts.Traffic +
			counts.Redis +
			counts.Postgres +
			counts.RabbitMQ +
			counts.Kafka +
			counts.MinIO +
			counts.OTelCollector +
			counts.TraceSink,
	}

	capacity := clusterCapacityValues{
		CPUMilli:  profile.ClusterCapacity.CPUMilli,
		MemoryMiB: profile.ClusterCapacity.MemoryMiB,
		Pods:      profile.ClusterCapacity.Pods,
	}

	safeLimit := clusterCapacityValues{
		CPUMilli: capacity.CPUMilli * 85 / 100,
		MemoryMiB: capacity.MemoryMiB *
			85 / 100,
		Pods: capacity.Pods * 90 / 100,
	}

	requestedPVCs := 0

	for path, raw := range source.Files {
		if !strings.HasPrefix(
			path,
			"manifests/",
		) {
			continue
		}

		if strings.Contains(
			string(raw),
			"kind: PersistentVolumeClaim",
		) {
			requestedPVCs++
		}
	}

	report := clusterCapacityReport{
		Capacity:  capacity,
		Requested: requested,
		SafeLimit: safeLimit,
		HeadroomPercent: clusterHeadroomPercent{
			CPU:    15,
			Memory: 15,
			Pods:   10,
		},
		WorkloadCounts: counts,
		RequestedPVCs:  requestedPVCs,
		WithinCapacity: requested.CPUMilli <=
			safeLimit.CPUMilli &&
			requested.MemoryMiB <=
				safeLimit.MemoryMiB &&
			requested.Pods <=
				safeLimit.Pods,
	}

	if report.WithinCapacity {
		return report, nil
	}

	reasons := make(
		[]string,
		0,
		3,
	)

	if requested.CPUMilli >
		safeLimit.CPUMilli {
		reasons = append(
			reasons,
			fmt.Sprintf(
				"cpu_milli requested=%d safe_limit=%d capacity=%d",
				requested.CPUMilli,
				safeLimit.CPUMilli,
				capacity.CPUMilli,
			),
		)
	}

	if requested.MemoryMiB >
		safeLimit.MemoryMiB {
		reasons = append(
			reasons,
			fmt.Sprintf(
				"memory_mib requested=%d safe_limit=%d capacity=%d",
				requested.MemoryMiB,
				safeLimit.MemoryMiB,
				capacity.MemoryMiB,
			),
		)
	}

	if requested.Pods >
		safeLimit.Pods {
		reasons = append(
			reasons,
			fmt.Sprintf(
				"pods requested=%d safe_limit=%d capacity=%d",
				requested.Pods,
				safeLimit.Pods,
				capacity.Pods,
			),
		)
	}

	return report, fmt.Errorf(
		"cluster capacity unsafe: %s",
		strings.Join(
			reasons,
			"; ",
		),
	)
}

func resourceMaterializationForKey(
	resources ExecutionResourceProfile,
	key string,
) (
	PodResourceRequest,
	string,
	string,
	error,
) {
	switch key {
	case "arena_node":
		return resources.ArenaNode,
			logicalArenaNodeCPU,
			logicalArenaNodeMemory,
			nil
	case "traffic":
		return resources.Traffic,
			logicalTrafficCPU,
			logicalTrafficMemory,
			nil
	case "redis":
		return resources.Redis,
			logicalRedisCPU,
			logicalRedisMemory,
			nil
	case "postgres":
		return resources.Postgres,
			logicalPostgresCPU,
			logicalPostgresMemory,
			nil
	case "rabbitmq":
		if resources.RabbitMQ == nil {
			return PodResourceRequest{},
				"",
				"",
				fmt.Errorf(
					"rabbitmq execution resources are not configured",
				)
		}

		return *resources.RabbitMQ,
			logicalRabbitMQCPU,
			logicalRabbitMQMemory,
			nil

	case "kafka":
		if resources.Kafka == nil {
			return PodResourceRequest{},
				"",
				"",
				fmt.Errorf(
					"kafka execution resources are not configured",
				)
		}

		return *resources.Kafka,
			logicalKafkaCPU,
			logicalKafkaMemory,
			nil

	case "minio":
		if resources.MinIO == nil {
			return PodResourceRequest{},
				"",
				"",
				fmt.Errorf(
					"minio execution resources are not configured",
				)
		}

		return *resources.MinIO,
			logicalMinIOCPU,
			logicalMinIOMemory,
			nil

	case "otel_collector":
		return resources.OTelCollector,
			logicalOTelCollectorCPU,
			logicalOTelCollectorMemory,
			nil
	default:
		return PodResourceRequest{},
			"",
			"",
			fmt.Errorf(
				"unknown workload key %q",
				key,
			)
	}
}

func imagePlaceholderForKey(
	key string,
) string {
	switch key {
	case "arena_node":
		return logicalArenaNodeImage
	case "traffic":
		return logicalTrafficImage
	case "redis":
		return logicalRedisImage
	case "postgres":
		return logicalPostgresImage
	case "rabbitmq":
		return logicalRabbitMQImage

	case "kafka":
		return logicalKafkaImage

	case "minio":
		return logicalMinIOImage

	case "otel_collector":
		return logicalOTelCollectorImage
	default:
		return ""
	}
}

func validateMaterializedRuntimePlaceholders(
	path string,
	text string,
) error {
	placeholders :=
		runtimePlaceholderPattern.FindAllString(
			text,
			-1,
		)

	for _, placeholder := range placeholders {
		if !isKnownRuntimePlaceholder(
			placeholder,
		) {
			return fmt.Errorf(
				"manifest %s contains unknown runtime placeholder %q",
				path,
				placeholder,
			)
		}
	}

	if len(placeholders) == 0 {
		return nil
	}

	if placeholders[0] ==
		namespacePlaceholder {
		return fmt.Errorf(
			"manifest %s retained namespace placeholder",
			path,
		)
	}

	return fmt.Errorf(
		"manifest %s retained runtime placeholder %q after materialization",
		path,
		placeholders[0],
	)
}

func isKnownRuntimePlaceholder(
	placeholder string,
) bool {
	switch placeholder {
	case namespacePlaceholder,
		logicalArenaNodeImage,
		logicalArenaNodeCPU,
		logicalArenaNodeMemory,
		logicalTrafficImage,
		logicalTrafficCPU,
		logicalTrafficMemory,
		logicalRedisImage,
		logicalRedisCPU,
		logicalRedisMemory,
		logicalPostgresImage,
		logicalPostgresCPU,
		logicalPostgresMemory,
		logicalRabbitMQImage,
		logicalRabbitMQCPU,
		logicalRabbitMQMemory,
		logicalKafkaImage,
		logicalKafkaCPU,
		logicalKafkaMemory,
		logicalMinIOImage,
		logicalMinIOCPU,
		logicalMinIOMemory,
		logicalOTelCollectorImage,
		logicalOTelCollectorCPU,
		logicalOTelCollectorMemory:
		return true

	default:
		return false
	}
}

func replaceManifestImage(
	text string,
	expectedPlaceholder string,
	image string,
) (string, int, error) {
	return replaceManifestImageCount(
		text,
		expectedPlaceholder,
		image,
		1,
	)
}

func replaceManifestImageCount(
	text string,
	expectedPlaceholder string,
	image string,
	expectedCount int,
) (string, int, error) {
	if expectedCount <= 0 {
		return "", 0, fmt.Errorf(
			"deployment manifest expected image field count=%d must be > 0",
			expectedCount,
		)
	}

	lines := strings.Split(
		text,
		"\n",
	)

	replacements := 0

	expectedImageLine :=
		"image: " + expectedPlaceholder

	for index, line := range lines {
		trimmed := strings.TrimSpace(
			line,
		)

		if !strings.HasPrefix(
			trimmed,
			"image: ",
		) {
			continue
		}

		replacements++

		if trimmed != expectedImageLine {
			return "", replacements, fmt.Errorf(
				"deployment manifest image %q want logical placeholder %q",
				strings.TrimPrefix(
					trimmed,
					"image: ",
				),
				expectedPlaceholder,
			)
		}

		indentLength :=
			len(line) -
				len(strings.TrimLeft(
					line,
					" \t",
				))

		lines[index] =
			line[:indentLength] +
				"image: " +
				image
	}

	if replacements != expectedCount {
		return "", replacements, fmt.Errorf(
			"deployment manifest image field count=%d want=%d",
			replacements,
			expectedCount,
		)
	}

	return strings.Join(
		lines,
		"\n",
	), replacements, nil
}

func validateEpisodeID(
	episodeID string,
) error {
	if episodeID == "" {
		return fmt.Errorf(
			"episode ID is required",
		)
	}

	// Kubernetes Namespace names are limited to 63 characters.
	// "arena-" consumes six, leaving at most 57 for the opaque episode ID.
	if len(episodeID) > 57 {
		return fmt.Errorf(
			"episode ID length=%d exceeds maximum 57",
			len(episodeID),
		)
	}

	if strings.TrimSpace(
		episodeID,
	) != episodeID {
		return fmt.Errorf(
			"episode ID must not contain surrounding whitespace",
		)
	}

	if !episodeIDPattern.MatchString(
		episodeID,
	) {
		return fmt.Errorf(
			"episode ID %q must contain only lowercase alphanumeric characters and interior hyphens",
			episodeID,
		)
	}

	return nil
}

func cloneFiles(
	source map[string][]byte,
) map[string][]byte {
	result := make(
		map[string][]byte,
		len(source)+2,
	)

	for path, raw := range source {
		result[path] = append(
			[]byte(nil),
			raw...,
		)
	}

	return result
}

type BrainObservation struct {
	ObservationSchemaVersion string                           `json:"observation_schema_version"`
	WorldSchemaVersion       string                           `json:"world_schema_version"`
	GeneratorSHA             string                           `json:"generator_sha"`
	ServiceCount             int                              `json:"service_count"`
	TelemetryPolicy          worldgen.TelemetryPolicyTemplate `json:"telemetry_policy"`
	EpisodeID                string                           `json:"episode_id"`
}

func decodeObservationTemplate(
	raw []byte,
) (worldgen.ObservationManifestTemplate, error) {
	decoder := json.NewDecoder(
		strings.NewReader(
			string(raw),
		),
	)

	var observation worldgen.ObservationManifestTemplate
	if err := decoder.Decode(
		&observation,
	); err != nil {
		return worldgen.ObservationManifestTemplate{}, err
	}

	var trailing any
	if err := decoder.Decode(
		&trailing,
	); err != io.EOF {
		if err == nil {
			return worldgen.ObservationManifestTemplate{}, fmt.Errorf(
				"JSON contains multiple top-level values",
			)
		}

		return worldgen.ObservationManifestTemplate{}, fmt.Errorf(
			"decode trailing JSON data: %w",
			err,
		)
	}

	return observation, nil
}

func decodeJSONObject(
	raw []byte,
) (map[string]any, error) {
	decoder := json.NewDecoder(
		strings.NewReader(
			string(raw),
		),
	)

	decoder.UseNumber()

	var document map[string]any

	if err := decoder.Decode(
		&document,
	); err != nil {
		return nil, err
	}

	var trailing any

	if err := decoder.Decode(
		&trailing,
	); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf(
				"JSON contains multiple top-level values",
			)
		}

		return nil, fmt.Errorf(
			"decode trailing JSON data: %w",
			err,
		)
	}

	if document == nil {
		return nil, fmt.Errorf(
			"JSON root must be an object",
		)
	}

	return document, nil
}

func canonicalJSON(
	value any,
) ([]byte, error) {
	raw, err := json.MarshalIndent(
		value,
		"",
		"  ",
	)
	if err != nil {
		return nil, err
	}

	raw = append(
		raw,
		'\n',
	)

	return raw, nil
}

const serviceDeployHashDomain = "arena.service.deploy.v1"

type serviceDeployIdentityManifest struct {
	SchemaVersion    string            `json:"schema_version"`
	HashDomain       string            `json:"hash_domain"`
	ArenaNodeImage   string            `json:"arena_node_image"`
	ServiceDeploySHA map[string]string `json:"service_deploy_sha"`
}

func DeriveServiceDeploySHA(
	serviceName string,
	runtimeImage string,
	configRaw []byte,
) (string, error) {
	serviceName = strings.TrimSpace(
		serviceName,
	)
	if serviceName == "" {
		return "", fmt.Errorf(
			"service deploy identity requires service name",
		)
	}

	runtimeImage = strings.TrimSpace(
		runtimeImage,
	)
	if runtimeImage == "" {
		return "", fmt.Errorf(
			"service deploy identity requires runtime image",
		)
	}

	cfg, err := config.Load(
		bytes.NewReader(
			configRaw,
		),
	)
	if err != nil {
		return "", fmt.Errorf(
			"decode service config for deployment identity: %w",
			err,
		)
	}

	if cfg.Service.Name != serviceName {
		return "", fmt.Errorf(
			"service config identity mismatch",
		)
	}

	// Previous deployment identity is metadata about this release,
	// not an input to the next release identity.
	cfg.Service.DeploySHA = ""

	normalizedConfig, err := json.Marshal(
		cfg,
	)
	if err != nil {
		return "", fmt.Errorf(
			"encode normalized service config identity: %w",
			err,
		)
	}

	hasher := sha256.New()

	var lengthBuffer [8]byte

	parts := [][]byte{
		[]byte(
			serviceDeployHashDomain,
		),
		[]byte(
			serviceName,
		),
		[]byte(
			runtimeImage,
		),
		normalizedConfig,
	}

	for _, part := range parts {
		binary.BigEndian.PutUint64(
			lengthBuffer[:],
			uint64(
				len(part),
			),
		)

		_, _ = hasher.Write(
			lengthBuffer[:],
		)

		_, _ = hasher.Write(
			part,
		)
	}

	return fmt.Sprintf(
		"%x",
		hasher.Sum(nil),
	), nil
}

var serviceDeploySHAPattern = regexp.MustCompile(
	`^[0-9a-f]{64}$`,
)

func replaceServiceDeploySHAField(
	raw []byte,
	deploySHA string,
) ([]byte, int, error) {
	if !serviceDeploySHAPattern.MatchString(
		deploySHA,
	) {
		return nil, 0, fmt.Errorf(
			"service deploy SHA must be 64 lowercase hexadecimal characters",
		)
	}

	lines := bytes.SplitAfter(
		raw,
		[]byte("\n"),
	)

	replacements := 0

	for index, line := range lines {
		hasNewline := bytes.HasSuffix(
			line,
			[]byte("\n"),
		)

		body := bytes.TrimSuffix(
			line,
			[]byte("\n"),
		)

		trimmed := bytes.TrimSpace(
			body,
		)

		if !bytes.HasPrefix(
			trimmed,
			[]byte(
				"deploy_sha:",
			),
		) {
			continue
		}

		keyEnd := bytes.IndexByte(
			trimmed,
			':',
		)

		if keyEnd != len(
			"deploy_sha",
		) {
			continue
		}

		indentLength :=
			len(body) -
				len(
					bytes.TrimLeft(
						body,
						" \t",
					),
				)

		indent := append(
			[]byte(nil),
			body[:indentLength]...,
		)

		replacement := append(
			indent,
			[]byte(
				"deploy_sha: "+
					deploySHA,
			)...,
		)

		if hasNewline {
			replacement = append(
				replacement,
				'\n',
			)
		}

		lines[index] = replacement
		replacements++
	}

	return bytes.Join(
		lines,
		nil,
	), replacements, nil
}

// RewriteServiceDeploySHA applies the materializer's deploy identity
// transform to one service config: exactly one deploy_sha line is replaced.
// Gate A uses it to reproduce the live ConfigMap bytes; it never derives
// the identity itself (see DeriveServiceDeploySHA).
func RewriteServiceDeploySHA(
	raw []byte,
	deploySHA string,
) ([]byte, error) {
	rewritten, count, err :=
		replaceServiceDeploySHAField(
			raw,
			deploySHA,
		)
	if err != nil {
		return nil, err
	}

	if count != 1 {
		return nil, fmt.Errorf(
			"service deploy identity replacements=%d want=1",
			count,
		)
	}

	return rewritten, nil
}

func materializeServiceDeployIdentities(
	files map[string][]byte,
	source worldgen.Bundle,
	profile DeploymentProfile,
) (map[string]string, error) {
	if len(
		source.World.Services,
	) == 0 {
		return nil, fmt.Errorf(
			"service deployment identity requires generated services",
		)
	}

	result := make(
		map[string]string,
		len(
			source.World.Services,
		),
	)

	for _, service := range source.World.Services {
		name := strings.TrimSpace(
			service.Name,
		)

		if name == "" {
			return nil, fmt.Errorf(
				"service deployment identity encountered empty service name",
			)
		}

		configPath :=
			"configs/" +
				name +
				".yaml"

		configTemplate, ok :=
			source.Files[configPath]
		if !ok {
			return nil, fmt.Errorf(
				"service deployment identity missing generated config for %q",
				name,
			)
		}

		deploySHA, err :=
			DeriveServiceDeploySHA(
				name,
				profile.ArenaNodeImage,
				configTemplate,
			)
		if err != nil {
			return nil, fmt.Errorf(
				"derive service deploy identity for %q: %w",
				name,
				err,
			)
		}

		if _, duplicate :=
			result[name]; duplicate {
			return nil, fmt.Errorf(
				"duplicate service deploy identity for %q",
				name,
			)
		}

		result[name] = deploySHA

		targets := []string{
			configPath,
			"manifests/services/" +
				name +
				"/configmap.yaml",
		}

		for _, targetPath := range targets {
			raw, ok :=
				files[targetPath]
			if !ok {
				return nil, fmt.Errorf(
					"service deployment identity missing materialized path %q",
					targetPath,
				)
			}

			rewritten,
				count,
				err :=
				replaceServiceDeploySHAField(
					raw,
					deploySHA,
				)
			if err != nil {
				return nil, fmt.Errorf(
					"rewrite service deploy identity in %q: %w",
					targetPath,
					err,
				)
			}

			if count != 1 {
				return nil, fmt.Errorf(
					"service deployment identity replacements in %q=%d want=1",
					targetPath,
					count,
				)
			}

			files[targetPath] =
				rewritten
		}

		validated, err :=
			config.Load(
				bytes.NewReader(
					files[configPath],
				),
			)
		if err != nil {
			return nil, fmt.Errorf(
				"validate materialized service config for %q: %w",
				name,
				err,
			)
		}

		if validated.Service.DeploySHA !=
			deploySHA {
			return nil, fmt.Errorf(
				"materialized deploy identity mismatch for %q",
				name,
			)
		}
	}

	manifest :=
		serviceDeployIdentityManifest{
			SchemaVersion: "v1",

			HashDomain: serviceDeployHashDomain,

			ArenaNodeImage: profile.ArenaNodeImage,

			ServiceDeploySHA: result,
		}

	raw, err := json.Marshal(
		manifest,
	)
	if err != nil {
		return nil, fmt.Errorf(
			"encode service deployment identity manifest: %w",
			err,
		)
	}

	files["private/service_deploy_identity.json"] = raw

	return result, nil
}

func filesSHA256(
	files map[string][]byte,
) string {
	paths := make(
		[]string,
		0,
		len(files),
	)

	for path := range files {
		paths = append(
			paths,
			path,
		)
	}

	sort.Strings(paths)

	hasher := sha256.New()

	var lengthBuffer [8]byte

	for _, path := range paths {
		pathBytes := []byte(path)

		binary.BigEndian.PutUint64(
			lengthBuffer[:],
			uint64(len(pathBytes)),
		)

		_, _ = hasher.Write(
			lengthBuffer[:],
		)

		_, _ = hasher.Write(
			pathBytes,
		)

		raw := files[path]

		binary.BigEndian.PutUint64(
			lengthBuffer[:],
			uint64(len(raw)),
		)

		_, _ = hasher.Write(
			lengthBuffer[:],
		)

		_, _ = hasher.Write(
			raw,
		)
	}

	return hex.EncodeToString(
		hasher.Sum(nil),
	)
}

// EpisodeNamespace is the namespace an episode materializes into. It is the
// one rule: the namespace prefix and the opaque episode ID, exactly as
// Materialize derives it. Cleanup after a partly-applied deploy needs the
// namespace without a materialization result, so the rule is named here
// rather than restated by a caller.
func EpisodeNamespace(episodeID string) (string, error) {
	if err := validateEpisodeID(episodeID); err != nil {
		return "", err
	}

	return namespacePrefix + episodeID, nil
}
