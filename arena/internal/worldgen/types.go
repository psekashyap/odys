package worldgen

import "math"

type TargetKind string

const (
	TargetKindActor           TargetKind = "actor"
	TargetKindResource        TargetKind = "resource"
	TargetKindLogicalResource TargetKind = "logical_resource"
)

type TargetRef struct {
	Kind TargetKind `json:"kind"`
	Name string     `json:"name"`
}

type BindingKind string

const (
	BindingKindCalls      BindingKind = "calls"
	BindingKindBalancesTo BindingKind = "balances_to"
	BindingKindReads      BindingKind = "reads"
	BindingKindWrites     BindingKind = "writes"
	BindingKindProduces   BindingKind = "produces"
	BindingKindConsumes   BindingKind = "consumes"
	BindingKindRoutesTo   BindingKind = "routes_to"
)

type BindingSpec struct {
	Kind   BindingKind `json:"kind"`
	Source TargetRef   `json:"source"`
	Target TargetRef   `json:"target"`
}

type GenerationInput struct {
	Seed                    int64  `json:"seed"`
	Regime                  string `json:"regime"`
	GeneratorSHA            string `json:"generator_sha"`
	WorldSchemaVersion      string `json:"world_schema_version"`
	GenerationConfigVersion string `json:"generation_config_version"`

	// LoadProfile is the requested deterministic healthy load profile
	// (generation config v4). It is world semantics: it fixes the world's
	// serialized traffic. It never perturbs the generated topology or the
	// provider realization: provider selection hashes selectionIdentity,
	// which excludes it. Campaign/runtime provenance and runtime
	// observations never belong in GenerationInput.
	LoadProfile HealthyLoadProfile `json:"load_profile"`

	// RequestedAsyncProvider is execution/control-plane input only.
	// It must never become part of model-visible or serialized world input.
	RequestedAsyncProvider string `json:"-"`

	// TraceSink asks for the episode-scoped trace plane: the arena trace
	// sink Deployment/Service and a second `otlp` exporter on the existing
	// OTel collector beside its `debug` one. Like RequestedAsyncProvider it
	// is execution/control-plane input only and never model-visible or part
	// of serialized world input; the WorldSpec is byte-identical with and
	// without it, only the deployable manifests differ. Left false, the
	// bundle is byte-for-byte the DAY4_FINAL bundle.
	TraceSink bool `json:"-"`

	// Overrides are a V2 experiment contract's sealed world inputs
	// (overrides.go): replicas, PostgreSQL lock_timeout_ms and targeted
	// load. They are world semantics recorded in the WorldSpec and bundle,
	// never topology: selectionIdentity excludes them. Nil is today's
	// world, byte for byte.
	Overrides *WorldOverrides `json:"overrides,omitempty"`
}

// generationSelectionIdentity is the part of GenerationInput that
// deterministic provider selection hashes: exactly the topology identity
// tuple. Its canonical JSON is byte-identical to the GenerationInput JSON
// of generation config v1-v3, so v4 changes selection only through its own
// version label and never through the load profile.
type generationSelectionIdentity struct {
	Seed                    int64  `json:"seed"`
	Regime                  string `json:"regime"`
	GeneratorSHA            string `json:"generator_sha"`
	WorldSchemaVersion      string `json:"world_schema_version"`
	GenerationConfigVersion string `json:"generation_config_version"`
}

func (input GenerationInput) selectionIdentity() generationSelectionIdentity {
	return generationSelectionIdentity{
		Seed:                    input.Seed,
		Regime:                  input.Regime,
		GeneratorSHA:            input.GeneratorSHA,
		WorldSchemaVersion:      input.WorldSchemaVersion,
		GenerationConfigVersion: input.GenerationConfigVersion,
	}
}

type Bundle struct {
	World             WorldSpec
	Files             map[string][]byte
	WorldBundleSHA256 string
	WorldSeal         WorldSeal
}

type WorldSpec struct {
	Seed                           int64                      `json:"seed"`
	Regime                         string                     `json:"regime"`
	GeneratorSHA                   string                     `json:"generator_sha"`
	WorldSchemaVersion             string                     `json:"world_schema_version"`
	GenerationConfigVersion        string                     `json:"generation_config_version"`
	ProviderPolicyCatalogueVersion string                     `json:"provider_policy_catalogue_version"`
	ProviderPolicySHA256           string                     `json:"provider_policy_sha256"`
	FaultSchemaVersion             string                     `json:"fault_schema_version"`
	ServiceCount                   int                        `json:"service_count"`
	ServiceDomains                 []ServiceDomainSpec        `json:"service_domains"`
	Components                     []ComponentSpec            `json:"components"`
	EntryServices                  []string                   `json:"entry_services"`
	Services                       []ServiceSpec              `json:"services"`
	Edges                          []EdgeSpec                 `json:"edges"`
	Queues                         []QueueSpec                `json:"queues"`
	AsyncTransport                 *AsyncTransportRealization `json:"async_transport,omitempty"`
	Datastores                     []DatastoreResourceSpec    `json:"datastores"`
	Bindings                       []BindingSpec              `json:"bindings"`
	MotifInstances                 []MotifInstance            `json:"motif_instances"`
	Traffic                        TrafficConfiguration       `json:"traffic"`
	// LoadProfile is the requested healthy load profile of a v4 world;
	// absent from historical (v1-v3) worlds, which keep their own label.
	LoadProfile *LoadProfileRequest `json:"load_profile,omitempty"`
	// Overrides are the sealed V2 world overrides the world was generated
	// with; absent from every world generated without them.
	Overrides *WorldOverrides `json:"overrides,omitempty"`
	// LatencyResolution is the latency-histogram resolution the world's
	// runtime achieves under a latency_buckets override, for every series
	// of the latency histograms (overrides.go); absent otherwise
	// (DefBuckets).
	LatencyResolution *LatencyResolution `json:"latency_resolution,omitempty"`
}

type MotifInstance struct {
	ID        string   `json:"id"`
	Kind      string   `json:"kind"`
	Actors    []string `json:"actors"`
	Resources []string `json:"resources"`
}

type ComponentSpec struct {
	ID            string      `json:"id"`
	Members       []TargetRef `json:"members"`
	EntryServices []string    `json:"entry_services"`
}

type ServiceDomainSpec struct {
	ID string `json:"id"`
}

type ServiceSpec struct {
	Name            string          `json:"name"`
	Role            string          `json:"role"`
	Component       string          `json:"component"`
	Domain          string          `json:"domain"`
	Layer           int             `json:"layer"`
	Work            WorkloadProfile `json:"work"`
	MaxConcurrent   int             `json:"max_concurrent"`
	ShedLoadAbove   float64         `json:"shed_load_above"`
	GracefulDegrade bool            `json:"graceful_degrade"`
	Datastores      []string        `json:"datastores"`
	Slots           ServiceSlotMap  `json:"slots"`
}

type WorkloadProfile struct {
	CPUMilliseconds int `json:"cpu_ms"`
	AllocKiB        int `json:"alloc_kib"`
}

type EdgeSpec struct {
	From         string `json:"from"`
	To           string `json:"to"`
	Kind         string `json:"kind"`
	Queue        string `json:"queue,omitempty"`
	TimeoutMs    int    `json:"timeout_ms"`
	RetryCount   int    `json:"retry_count"`
	BackoffMs    int    `json:"backoff_ms"`
	Parallel     bool   `json:"parallel"`
	Required     bool   `json:"required"`
	PayloadBytes int    `json:"payload_bytes"`
}

type QueueSpec struct {
	Name            string `json:"name"`
	Producer        string `json:"producer"`
	Consumer        string `json:"consumer"`
	BackingResource string `json:"backing_resource"`
}

type AsyncTransportRealization struct {
	Provider         string                `json:"provider"`
	ResourceName     string                `json:"resource_name"`
	Queues           []string              `json:"queues"`
	RabbitMQCapacity *RabbitMQCapacitySpec `json:"rabbitmq_capacity,omitempty"`
	KafkaCapacity    *KafkaCapacitySpec    `json:"kafka_capacity,omitempty"`
}

type ProviderCapacitySpec struct {
	MaxConnections int     `json:"max_connections,omitempty"`
	MaxClients     int     `json:"max_clients,omitempty"`
	Headroom       float64 `json:"headroom"`
}

type DatastoreResourceSpec struct {
	Name     string               `json:"name"`
	Kind     string               `json:"kind"`
	Services []string             `json:"services"`
	Capacity ProviderCapacitySpec `json:"capacity"`
}

type SlotBinding struct {
	Slot   string `json:"slot"`
	Target string `json:"target"`
}

type RouteSlotBinding struct {
	Slot    string   `json:"slot"`
	Targets []string `json:"targets"`
}

type ServiceSlotMap struct {
	Calls      []SlotBinding      `json:"calls"`
	Routes     []RouteSlotBinding `json:"routes"`
	Queues     []SlotBinding      `json:"queues"`
	Datastores []SlotBinding      `json:"datastores"`
}

type TrafficConfiguration struct {
	Profile                   string   `json:"profile"`
	BaselineUtilizationTarget float64  `json:"baseline_utilization_target"`
	EntryServices             []string `json:"entry_services"`
	RequestsPerSecond         int      `json:"requests_per_second"`
	BurstMultiplier           float64  `json:"burst_multiplier"`
	// RequestsPerSecondMilli / BurstPeakRequestsPerSecondMilli are the
	// exact fractional rates of a v4 world (traffic.Config fractional
	// mode); RequestsPerSecond is then 0. Historical worlds omit them.
	RequestsPerSecondMilli          int64 `json:"requests_per_second_milli,omitempty"`
	BurstPeakRequestsPerSecondMilli int64 `json:"burst_peak_requests_per_second_milli,omitempty"`
	// TargetedStreams are a V2 world's targeted-load streams
	// (WorldOverrides.TargetedLoad), driven in addition to the entry
	// traffic; absent otherwise.
	TargetedStreams []TargetedStream `json:"targeted_streams,omitempty"`
}

// Fractional reports whether the traffic carries exact fractional rates.
func (t TrafficConfiguration) Fractional() bool {
	return t.RequestsPerSecondMilli != 0 || t.BurstPeakRequestsPerSecondMilli != 0
}

// BaseMilliRPS is the exact base rate in thousandths of a request per
// second, from either representation.
func (t TrafficConfiguration) BaseMilliRPS() int64 {
	if t.Fractional() {
		return t.RequestsPerSecondMilli
	}

	return int64(t.RequestsPerSecond) * 1000
}

// PeakMilliRPS is the exact peak arrival rate: the fractional burst peak,
// or ceil(rps * burst multiplier) requests per second for an integer
// configuration (the capacity model's integer peak).
func (t TrafficConfiguration) PeakMilliRPS() int64 {
	if t.Fractional() {
		if t.BurstPeakRequestsPerSecondMilli > 0 {
			return t.BurstPeakRequestsPerSecondMilli
		}

		return t.RequestsPerSecondMilli
	}
	mult := t.BurstMultiplier
	if mult < 1 {
		mult = 1
	}

	return int64(math.Ceil(float64(t.RequestsPerSecond)*mult)) * 1000
}

type TelemetryPolicyTemplate struct {
	RequestedDurationSeconds int    `json:"requested_duration_seconds"`
	WarmupDurationSeconds    int    `json:"warmup_duration_seconds"`
	CollectionPolicy         string `json:"collection_policy"`
}

type ObservationManifestTemplate struct {
	ObservationSchemaVersion string                  `json:"observation_schema_version"`
	WorldSchemaVersion       string                  `json:"world_schema_version"`
	GeneratorSHA             string                  `json:"generator_sha"`
	ServiceCount             int                     `json:"service_count"`
	TelemetryPolicy          TelemetryPolicyTemplate `json:"telemetry_policy"`
}

type WorldTruth struct {
	Seed                    int64     `json:"seed"`
	Regime                  string    `json:"regime"`
	GeneratorSHA            string    `json:"generator_sha"`
	WorldSchemaVersion      string    `json:"world_schema_version"`
	GenerationConfigVersion string    `json:"generation_config_version"`
	FaultSchemaVersion      string    `json:"fault_schema_version"`
	Topology                WorldSpec `json:"topology"`
}

type WorldSeal struct {
	WorldBundleSHA256    string `json:"world_bundle_sha256"`
	GeneratorSHA         string `json:"generator_sha"`
	WorldSchemaVersion   string `json:"world_schema_version"`
	ProviderPolicySHA256 string `json:"provider_policy_sha256"`
}

type PrivateTopology struct {
	ServiceDomains []ServiceDomainSpec        `json:"service_domains"`
	Components     []ComponentSpec            `json:"components"`
	EntryServices  []string                   `json:"entry_services"`
	Services       []ServiceSpec              `json:"services"`
	Edges          []EdgeSpec                 `json:"edges"`
	Queues         []QueueSpec                `json:"queues"`
	AsyncTransport *AsyncTransportRealization `json:"async_transport,omitempty"`
	Datastores     []DatastoreResourceSpec    `json:"datastores"`
}

type PrivateSlotMap struct {
	Services []ServiceSlotTruth `json:"services"`
}

type ServiceSlotTruth struct {
	Service string         `json:"service"`
	Slots   ServiceSlotMap `json:"slots"`
}
