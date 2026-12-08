package liveworld

import (
	"bytes"
	"fmt"
	"io"
	"math"
	"regexp"
	"sort"
	"strings"

	"github.com/psekashyap/odys/arena/internal/materialize"
	"github.com/psekashyap/odys/arena/internal/worldgen"
	"gopkg.in/yaml.v3"
)

var deployPlanNamespacePattern = regexp.MustCompile(
	`^arena-[a-z0-9-]+$`,
)

type deployPlan struct {
	// World and ManifestBytes are temporary compatibility aliases for the
	// complete deterministic plan. The phased executor must not use them.
	World         DeployedWorld
	ManifestBytes []byte

	BaselineWorld         DeployedWorld
	CompleteWorld         DeployedWorld
	BaselineManifestBytes []byte
	TrafficManifestBytes  []byte
	trafficDecision       qualificationTrafficDecision
	trafficIngress        []string
	asyncExpectations     []asyncExpectation
}

type manifestProjection struct {
	Kind string `yaml:"kind"`

	Metadata struct {
		Name      string `yaml:"name"`
		Namespace string `yaml:"namespace"`
	} `yaml:"metadata"`
}

func buildAsyncExpectation(
	world worldgen.WorldSpec,
	queue worldgen.QueueSpec,
) (asyncExpectation, error) {
	expectation := asyncExpectation{
		Queue:           queue.Name,
		Consumer:        queue.Consumer,
		Producer:        queue.Producer,
		BackingResource: queue.BackingResource,
	}

	if world.AsyncTransport == nil {
		// Historical Day4A representation.
		// Provider stays empty so existing private truth remains stable.
		return expectation, nil
	}

	realization := world.AsyncTransport

	queueRealized := false

	for _, queueName := range realization.Queues {
		if queueName == queue.Name {
			queueRealized = true
			break
		}
	}

	if !queueRealized {
		return asyncExpectation{}, fmt.Errorf(
			"queue %q missing from async transport realization",
			queue.Name,
		)
	}

	switch realization.Provider {
	case "redis_streams":
		if queue.BackingResource == "" {
			return asyncExpectation{}, fmt.Errorf(
				"redis_streams queue %q has empty backing resource",
				queue.Name,
			)
		}

		if realization.ResourceName != "" &&
			realization.ResourceName != queue.BackingResource {
			return asyncExpectation{}, fmt.Errorf(
				"redis_streams queue %q backing=%q realization=%q",
				queue.Name,
				queue.BackingResource,
				realization.ResourceName,
			)
		}

		expectation.Provider = "redis_streams"

	case "rabbitmq":
		if realization.ResourceName == "" {
			return asyncExpectation{}, fmt.Errorf(
				"rabbitmq realization resource name is required",
			)
		}

		if queue.BackingResource != "" {
			return asyncExpectation{}, fmt.Errorf(
				"rabbitmq queue %q retained datastore backing %q",
				queue.Name,
				queue.BackingResource,
			)
		}

		expectation.Provider = "rabbitmq"
		expectation.BackingResource =
			realization.ResourceName

	case "kafka":
		if realization.ResourceName == "" {
			return asyncExpectation{}, fmt.Errorf(
				"kafka realization resource name is required",
			)
		}

		if queue.BackingResource != "" {
			return asyncExpectation{}, fmt.Errorf(
				"kafka queue %q retained datastore backing %q",
				queue.Name,
				queue.BackingResource,
			)
		}

		expectation.Provider = "kafka"
		expectation.BackingResource =
			realization.ResourceName

	default:
		return asyncExpectation{}, fmt.Errorf(
			"unsupported async transport provider %q",
			realization.Provider,
		)
	}

	return expectation, nil
}

// buildDeployPlan is the arena-ctl plan: the world drives its own generated
// traffic.
func buildDeployPlan(
	source worldgen.Bundle,
	materialized materialize.Result,
) (deployPlan, error) {
	return buildEpisodeDeployPlan(source, materialized, 0)
}

// buildEpisodeDeployPlan is the same plan for a deployment whose traffic an
// episode plan asked for (episodeSteadyRPS > 0).
func buildEpisodeDeployPlan(
	source worldgen.Bundle,
	materialized materialize.Result,
	episodeSteadyRPS int,
) (deployPlan, error) {
	return buildEpisodeDeployPlanForTraffic(source, materialized, episodeTraffic{SteadyRPS: episodeSteadyRPS})
}

// episodeTraffic is what an episode's in-cluster generator drives: the
// plan's steady rate (clamped to the world's capacity), or the world's own
// requested Factory-v4 healthy load profile (never clamped). Zero is the
// world's own traffic outside an episode.
type episodeTraffic struct {
	SteadyRPS   int
	LoadProfile bool
}

// buildEpisodeDeployPlanForTraffic is buildEpisodeDeployPlan for either
// episode traffic source. A load profile the world's execution capacity
// does not admit is refused here: before any credential is provisioned and
// before any manifest is applied, so its workload is never driven.
func buildEpisodeDeployPlanForTraffic(
	source worldgen.Bundle,
	materialized materialize.Result,
	traffic episodeTraffic,
) (deployPlan, error) {
	if traffic.LoadProfile && traffic.SteadyRPS != 0 {
		return deployPlan{}, fmt.Errorf("an episode drives one traffic plan: steady rate and load profile are exclusive")
	}
	episodeSteadyRPS := traffic.SteadyRPS
	if !deployPlanNamespacePattern.MatchString(
		materialized.Namespace,
	) {
		return deployPlan{}, fmt.Errorf(
			"invalid materialized namespace %q",
			materialized.Namespace,
		)
	}

	namespacePath := "manifests/namespace.yaml"

	namespaceRaw, ok := materialized.Files[namespacePath]
	if !ok {
		return deployPlan{}, fmt.Errorf(
			"materialized namespace manifest is required",
		)
	}

	namespaceProjection, err := decodeManifestProjection(
		namespaceRaw,
	)
	if err != nil {
		return deployPlan{}, fmt.Errorf(
			"decode namespace manifest: %w",
			err,
		)
	}

	if namespaceProjection.Kind != "Namespace" ||
		namespaceProjection.Metadata.Name != materialized.Namespace ||
		namespaceProjection.Metadata.Namespace != "" {
		return deployPlan{}, fmt.Errorf(
			"namespace manifest does not match materialized namespace",
		)
	}

	paths := make(
		[]string,
		0,
		len(materialized.Files),
	)

	for path := range materialized.Files {
		if path == namespacePath {
			continue
		}

		if !strings.HasPrefix(
			path,
			"manifests/",
		) {
			continue
		}

		if !strings.HasSuffix(
			path,
			".yaml",
		) {
			continue
		}

		paths = append(
			paths,
			path,
		)
	}

	sort.Strings(paths)

	baselineParts := [][]byte{
		namespaceRaw,
	}

	trafficParts := make(
		[][]byte,
		0,
	)

	completeParts := [][]byte{
		namespaceRaw,
	}

	baselineDeployments := make(
		map[string]struct{},
	)

	completeDeployments := make(
		map[string]struct{},
	)

	for _, path := range paths {
		raw := materialized.Files[path]

		projection, err := decodeManifestProjection(
			raw,
		)
		if err != nil {
			return deployPlan{}, fmt.Errorf(
				"decode manifest %s: %w",
				path,
				err,
			)
		}

		if projection.Kind == "" ||
			projection.Metadata.Name == "" {
			return deployPlan{}, fmt.Errorf(
				"manifest %s lacks kind or metadata.name",
				path,
			)
		}

		if projection.Kind == "Namespace" {
			return deployPlan{}, fmt.Errorf(
				"manifest %s contains unexpected additional Namespace",
				path,
			)
		}

		if projection.Metadata.Namespace !=
			materialized.Namespace {
			return deployPlan{}, fmt.Errorf(
				"manifest %s targets namespace %q instead of %q",
				path,
				projection.Metadata.Namespace,
				materialized.Namespace,
			)
		}

		isTraffic := strings.HasPrefix(
			path,
			"manifests/traffic/",
		)

		if projection.Kind == "Deployment" {
			name := projection.Metadata.Name

			if _, exists := completeDeployments[name]; exists {
				return deployPlan{}, fmt.Errorf(
					"duplicate Deployment identity %q",
					name,
				)
			}

			if name == "arena-traffic" &&
				!isTraffic {
				return deployPlan{}, fmt.Errorf(
					"arena-traffic Deployment must be in manifests/traffic/",
				)
			}

			completeDeployments[name] = struct{}{}

			if !isTraffic {
				baselineDeployments[name] = struct{}{}
			}
		}

		if isTraffic {
			trafficParts = append(
				trafficParts,
				raw,
			)
		} else {
			baselineParts = append(
				baselineParts,
				raw,
			)
		}

		completeParts = append(
			completeParts,
			raw,
		)
	}

	if len(trafficParts) > 0 {
		if _, exists := completeDeployments["arena-traffic"]; !exists {
			return deployPlan{}, fmt.Errorf(
				"traffic manifests exist without arena-traffic Deployment",
			)
		}
	}

	sortedWorkloads := func(
		deployments map[string]struct{},
	) []string {
		workloads := make(
			[]string,
			0,
			len(deployments),
		)

		for name := range deployments {
			workloads = append(
				workloads,
				name,
			)
		}

		sort.Strings(workloads)

		return workloads
	}

	baselineWorld := DeployedWorld{
		Namespace: materialized.Namespace,
		EntryServices: append(
			[]string(nil),
			source.World.EntryServices...,
		),
		ExpectedWorkloads: sortedWorkloads(
			baselineDeployments,
		),
	}

	completeWorld := DeployedWorld{
		Namespace: materialized.Namespace,
		EntryServices: append(
			[]string(nil),
			source.World.EntryServices...,
		),
		ExpectedWorkloads: sortedWorkloads(
			completeDeployments,
		),
	}

	if err := validateDeployedWorld(
		baselineWorld,
	); err != nil {
		return deployPlan{}, fmt.Errorf(
			"validate baseline deploy plan: %w",
			err,
		)
	}

	if err := validateDeployedWorld(
		completeWorld,
	); err != nil {
		return deployPlan{}, fmt.Errorf(
			"validate complete deploy plan: %w",
			err,
		)
	}

	asyncExpectations := make(
		[]asyncExpectation,
		0,
		len(source.World.Queues),
	)

	for _, queue := range source.World.Queues {
		expectation, err := buildAsyncExpectation(
			source.World,
			queue,
		)
		if err != nil {
			return deployPlan{}, fmt.Errorf(
				"derive async expectation for queue %q: %w",
				queue.Name,
				err,
			)
		}

		asyncExpectations = append(
			asyncExpectations,
			expectation,
		)
	}

	sort.Slice(
		asyncExpectations,
		func(left int, right int) bool {
			return asyncExpectations[left].Queue <
				asyncExpectations[right].Queue
		},
	)

	// A Kafka world whose post-activation traffic qualification cannot
	// finish within its declared share of the gate budget is refused here,
	// before any manifest is applied (D6-PCR-01). Production qualification
	// runs the default sample count and poll interval.
	if err := checkKafkaTrafficQualificationFeasible(
		asyncExpectations,
		defaultTrafficQualificationSampleCount,
		defaultTrafficQualificationPollInterval,
	); err != nil {
		return deployPlan{}, fmt.Errorf(
			"validate Kafka traffic qualification budget: %w",
			err,
		)
	}

	baselineBytes := joinManifestDocuments(
		baselineParts,
	)

	trafficBytes := joinManifestDocuments(
		trafficParts,
	)

	var (
		effectiveTrafficBytes []byte
		trafficDecision       qualificationTrafficDecision
	)
	if traffic.LoadProfile {
		effectiveTrafficBytes, trafficDecision, err =
			applyLoadProfileTrafficPolicyToManifest(
				source.World,
				trafficBytes,
			)
	} else {
		effectiveTrafficBytes, trafficDecision, err =
			applyTrafficPolicyToManifest(
				source.World,
				trafficBytes,
				episodeSteadyRPS,
			)
	}
	if err != nil {
		return deployPlan{}, fmt.Errorf(
			"apply qualification traffic policy: %w",
			err,
		)
	}

	trafficBytes = effectiveTrafficBytes

	// Historical Day4A worlds deployed outside an episode keep their
	// traffic bytes and never run the execution model; their queues keep
	// the zero noise model, i.e. the strictest floor. Every other world's
	// traffic policy already required the model, so it is required here.
	if err := attachQueueNoiseModels(
		source.World,
		trafficDecision,
		asyncExpectations,
	); err != nil && (episodeSteadyRPS > 0 || traffic.LoadProfile ||
		(source.World.AsyncTransport != nil && len(source.World.Queues) > 0)) {
		return deployPlan{}, fmt.Errorf(
			"derive async divergence noise models: %w",
			err,
		)
	}

	completeBytes := joinManifestDocuments(
		completeParts,
	)

	return deployPlan{
		// Temporary aliases. The second GREEN removes executor reliance on
		// these complete-world fields.
		World: cloneDeployedWorld(
			completeWorld,
		),
		ManifestBytes: append(
			[]byte(nil),
			completeBytes...,
		),

		BaselineWorld: cloneDeployedWorld(
			baselineWorld,
		),

		CompleteWorld: cloneDeployedWorld(
			completeWorld,
		),

		BaselineManifestBytes: append(
			[]byte(nil),
			baselineBytes...,
		),

		trafficIngress: append(
			[]string(nil),
			source.World.Traffic.EntryServices...,
		),
		asyncExpectations: append(
			[]asyncExpectation(nil),
			asyncExpectations...,
		),
		TrafficManifestBytes: append(
			[]byte(nil),
			trafficBytes...,
		),
		trafficDecision: trafficDecision,
	}, nil
}

func joinManifestDocuments(
	parts [][]byte,
) []byte {
	var buffer bytes.Buffer

	for index, part := range parts {
		buffer.Write(part)

		if len(part) == 0 ||
			part[len(part)-1] != '\n' {
			buffer.WriteByte('\n')
		}

		if index < len(parts)-1 {
			buffer.WriteString("---\n")
		}
	}

	return buffer.Bytes()
}

func decodeManifestProjection(
	raw []byte,
) (manifestProjection, error) {
	var projection manifestProjection

	decoder := yaml.NewDecoder(
		bytes.NewReader(raw),
	)

	if err := decoder.Decode(
		&projection,
	); err != nil {
		return manifestProjection{}, err
	}

	var extra any

	err := decoder.Decode(
		&extra,
	)

	if err != io.EOF {
		if err == nil {
			return manifestProjection{}, fmt.Errorf(
				"multiple YAML documents are not allowed",
			)
		}

		return manifestProjection{}, err
	}

	return projection, nil
}

// attachQueueNoiseModels records, on each async expectation, the traffic
// its queue is known to carry at the qualification rate: the peak arrival
// rate (effective RPS x effective burst x arrival multiplicity), one
// request's burst and the consumer's in-flight capacity. Post-activation
// qualification derives its sustained-divergence noise floor from it
// (D6-RC-04). A world the execution model cannot evaluate fails here.
func attachQueueNoiseModels(
	world worldgen.WorldSpec,
	decision qualificationTrafficDecision,
	expectations []asyncExpectation,
) error {
	if len(expectations) == 0 {
		return nil
	}
	amplification, err := worldgen.EvaluateWorldRequestAmplification(world)
	if err != nil {
		return err
	}
	concurrency := worldgen.QueueConsumerConcurrency(world)
	for index := range expectations {
		queue := expectations[index].Queue
		multiplicity, ok := amplification.QueueMultiplicity[queue]
		if !ok {
			return fmt.Errorf("queue %q has no modelled arrival multiplicity", queue)
		}
		c, ok := concurrency[queue]
		if !ok || c <= 0 {
			return fmt.Errorf("queue %q has no consumer concurrency", queue)
		}
		expectations[index].Noise = queueNoiseModel{
			ArrivalPerSecond:    queueArrivalPerSecond(decision, multiplicity),
			BurstRecords:        int64(math.Ceil(multiplicity - 1e-9)),
			ConsumerConcurrency: int64(c),
		}
	}

	return nil
}

// queueArrivalPerSecond is a queue's peak modelled arrival rate at the
// qualification traffic decision: effective RPS x effective burst (at least
// 1) x the queue's arrival multiplicity. The Factory planner predicts the
// Kafka progress rule with the same formula (factory/planner.py
// queue_progress_problem; testdata/queue-progress-screen.json pins both).
func queueArrivalPerSecond(decision qualificationTrafficDecision, multiplicity float64) float64 {
	burst := decision.EffectiveBurstMultiplier
	if burst < 1 {
		burst = 1
	}

	return float64(decision.EffectiveMilliRPS) / 1000 * burst * multiplicity
}
