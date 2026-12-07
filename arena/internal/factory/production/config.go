// Package production is the D7F4_CONTINUOUS_PRODUCTION_V1 selection
// authority: the sealed production authority, its sealed 24-slot epoch
// template, the deterministic, outcome-blind epoch schedule derivation and
// the episode-claim verification arena-gate runs before any world exists.
//
// It is a pure-function package. It reads only its embedded authority and
// novelty corpus and the arguments it is given; it opens no file, reads no
// ledger, no dataset manifest, no DQ sidecar, no model or anomaly score and
// no episode outcome (pinned by TestProductionPackageImportsNoOutcomeSource).
// An epoch schedule is therefore a function of exactly
//
//	(sealed authority, runtime, sealed Gate-A parameters, epoch index, prior epoch schedule)
//
// and a production can continue indefinitely without any outcome choosing
// a future seed.
package production

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"

	"github.com/psekashyap/odys/arena/internal/factory"
)

// Identity of this authority version.
const (
	AuthoritySchema = "arena.factory.production-authority.v1"
	SelectorVersion = "arena.factory.production-selector.v1"
	CampaignID      = "D7F4_CONTINUOUS_PRODUCTION_V1"
	EpochSize       = 24
	HealthySlots    = 14
	FaultSlots      = 10
)

//go:embed configs/*.json novelty/*.json
var sealedFS embed.FS

// ConfigFile is the embedded production authority. CampaignID keeps its
// recorded spelling (freezes, seed domains and evidence carry it); the file
// has a plain name.
const ConfigFile = "configs/continuous-production.json"

// noveltyFiles maps each novelty file name a sealed authority records to its
// embedded file. The recorded names are part of the authority bytes, whose
// SHA-256 later authorities, schedules and receipts carry, so they stay as
// recorded; the embedded files have plain names and unchanged bytes (each is
// pinned by its own SHA-256 in the authority).
var noveltyFiles = map[string]string{
	"topology-reference-set-pre-v4.json": "topology-reference-set.json",
	"factory-v4-historical-worlds.json":  "historical-worlds.json",
	"factory-v4-g1-g36-worlds.json":      "bounded-campaign-worlds.json",
	"d9-g1-g36-worlds.json":              "bounded-campaign-freeze-worlds.json",
	"d9-d7-e0001-worlds.json":            "production-first-epoch-worlds.json",
	"d9-day8-worlds.json":                "package-worlds.json",
}

// ErrInvalidAuthority reports an unusable production authority (fail closed).
var ErrInvalidAuthority = errors.New("production: invalid production authority")

var (
	identifierPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	sha256Pattern     = regexp.MustCompile(`^[0-9a-f]{64}$`)
	gitSHAPattern     = regexp.MustCompile(`^[0-9a-f]{40}$`)
	digestPattern     = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	repoPattern       = regexp.MustCompile(`^[a-z0-9][a-z0-9._/-]{0,254}[a-z0-9]$`)
)

// Contracts pins every Factory-v4 contract the production runs under.
type Contracts struct {
	DatasetQualityContract           string `json:"dataset_quality_contract"`
	TelemetryCompletenessSchema      string `json:"telemetry_completeness_schema"`
	ProvenanceSchema                 string `json:"provenance_schema"`
	GenerationConfigVersion          string `json:"generation_config_version"`
	WorldSchemaVersion               string `json:"world_schema_version"`
	ControlledFaultLoadQualification string `json:"controlled_fault_load_qualification"`
	HealthyScenario                  string `json:"healthy_scenario"`
	HealthyScenarioVersion           int    `json:"healthy_scenario_version"`
	ControlledFaultScenario          string `json:"controlled_fault_scenario"`
	ControlledFaultScenarioVersion   int    `json:"controlled_fault_scenario_version"`
	ObservationWindowSeconds         int    `json:"observation_window_seconds"`
	HarnessBaselineSeconds           int    `json:"harness_baseline_seconds"`
	PreInjectionSegmentSeconds       int    `json:"pre_injection_segment_seconds"`
	FaultActiveSeconds               int    `json:"fault_active_seconds"`
	HarnessRecoveryRole              string `json:"harness_recovery_role"`
	BrainRemediationUnderTest        string `json:"brain_remediation_under_test"`
}

// Cohort is the runtime cohort identity the controller verifies read-only.
type Cohort struct {
	ID                    string   `json:"runtime_cohort_id"`
	KubeContext           string   `json:"kube_context"`
	KubeSystemUID         string   `json:"kube_system_uid"`
	Nodes                 []string `json:"nodes"`
	HostCPUs              int      `json:"host_cpus"`
	HostMemTotalGiBMin    int      `json:"host_mem_total_gib_min"`
	WorldNamespacePattern string   `json:"world_namespace_regex"`
}

// Deployment is the declared cluster capacity worlds are admitted against.
type Deployment struct {
	ProfileName      string `json:"profile_name"`
	ClusterCPUMilli  int    `json:"cluster_cpu_milli"`
	ClusterMemoryMiB int    `json:"cluster_memory_mib"`
	ClusterPods      int    `json:"cluster_pods"`
}

// SeedDomain is the half-open production seed range [Start, Start+Size).
type SeedDomain struct {
	Start int64  `json:"start"`
	Size  int64  `json:"size"`
	Basis string `json:"basis"`
}

// Contains reports whether seed is in the domain.
func (d SeedDomain) Contains(seed int64) bool { return seed >= d.Start && seed < d.Start+d.Size }

// SeedRange is a forbidden half-open range with its basis.
type SeedRange struct {
	Start int64  `json:"start"`
	End   int64  `json:"end"`
	Basis string `json:"basis"`
}

// RegistryPin pins an exclusion registry the excluded seeds were derived from.
type RegistryPin struct {
	Name           string  `json:"name"`
	SHA256         string  `json:"sha256"`
	InDomainSeeds  []int64 `json:"in_domain_seeds"`
	TotalSeedCount int     `json:"total_seed_count"`
}

// Execution pins the execution invariants.
type Execution struct {
	MaxConcurrentWorlds      int      `json:"max_concurrent_worlds"`
	AutomaticRetry           bool     `json:"automatic_retry"`
	BoundedByGenerationCount bool     `json:"bounded_by_generation_count"`
	Termination              []string `json:"termination"`
	GenerationIdentity       string   `json:"generation_identity"`
}

// HealthyCell is one sealed healthy (regime, profile) cell and its slots per epoch.
type HealthyCell struct {
	Regime      string `json:"regime"`
	LoadProfile string `json:"load_profile"`
	Count       int    `json:"count"`
}

// PlanningCorpus records the immutable pre-production counts the template
// was derived from, once.
type PlanningCorpus struct {
	Healthy         int            `json:"healthy"`
	ControlledFault int            `json:"controlled_fault"`
	Regimes         map[string]int `json:"regimes"`
	Profiles        map[string]int `json:"profiles"`
}

// EpochPolicy is the sealed epoch template.
type EpochPolicy struct {
	Size                       int            `json:"size"`
	HealthySlots               int            `json:"healthy_slots"`
	ControlledFaultSlots       int            `json:"controlled_fault_slots"`
	SeedsPerSlot               int            `json:"seeds_per_slot"`
	AllocationBasis            string         `json:"allocation_basis"`
	PlanningCorpus             PlanningCorpus `json:"planning_corpus"`
	HealthyCells               []HealthyCell  `json:"healthy_cells"`
	ControlledFaultRegimes     []string       `json:"controlled_fault_regimes"`
	ControlledFaultLoadProfile string         `json:"controlled_fault_load_profile"`
	ControlledFaultCells       []HealthyCell  `json:"controlled_fault_cells"`
	GateACanaryLoadProfile     string         `json:"gate_a_canary_load_profile"`
	TrainingStratification     string         `json:"training_stratification"`
	ControlledFaultRotation    string         `json:"controlled_fault_rotation"`
	Interleave                 string         `json:"interleave"`
}

// EffectReceipt is a family's predeclared Gate-A effect criterion.
type EffectReceipt struct {
	AffectedSignal      string  `json:"affected_signal"`
	MinAffectedOps      int64   `json:"min_affected_ops"`
	MinAffectedFraction float64 `json:"min_affected_fraction"`
}

// FaultFamily is one admitted wave-1 controlled-fault family.
type FaultFamily struct {
	Family            string             `json:"family"`
	Wave              int                `json:"wave"`
	ActuatorID        string             `json:"actuator_id"`
	ProviderKind      string             `json:"provider_kind"`
	Operation         string             `json:"operation"`
	ExpectedCondition string             `json:"expected_experimental_condition"`
	TargetRule        string             `json:"target_rule"`
	Ladder            []map[string]int64 `json:"ladder"`
	TimeoutBoundary   string             `json:"timeout_boundary,omitempty"`
	EffectReceipt     EffectReceipt      `json:"effect_receipt"`
	// SelectionUnit, ParameterSemantics and RetryAmplificationExpected state
	// what a parameter selects (D7A-SCI-001). SERVICE_ERROR's error_ppm is the
	// probability that a TRACE is deterministically selected for failure,
	// not an expected fraction of failing attempts or operations.
	SelectionUnit              string `json:"selection_unit,omitempty"`
	ParameterSemantics         string `json:"parameter_semantics,omitempty"`
	RetryAmplificationExpected bool   `json:"retry_amplification_expected,omitempty"`
}

// ServiceErrorSelectionUnit is SERVICE_ERROR's selection unit: the runtime
// selects whole traces (intervention.selected keys on the trace id), so every
// retry within a selected trace fails too.
const ServiceErrorSelectionUnit = "TRACE"

// Novelty pins the embedded novelty corpus.
type Novelty struct {
	NearDuplicateThreshold float64 `json:"near_duplicate_threshold"`
	ReferenceSetFile       string  `json:"reference_set_file"`
	ReferenceSetSHA256     string  `json:"reference_set_sha256"`
	ReferenceSetSize       int     `json:"reference_set_size"`
	HistoricalWorldsFile   string  `json:"historical_worlds_file"`
	HistoricalWorldsSHA256 string  `json:"historical_worlds_sha256"`
	HistoricalWorldsCount  int     `json:"historical_worlds_count"`
	CorpusWorldsFile       string  `json:"corpus_worlds_file"`
	CorpusWorldsSHA256     string  `json:"corpus_worlds_sha256"`
	CorpusWorldsCount      int     `json:"corpus_worlds_count"`
}

// HistoricalRefusals pins what this authority refuses to run under.
type HistoricalRefusals struct {
	CampaignIDs                []string `json:"campaign_ids"`
	AuthorizationSHA256s       []string `json:"authorization_sha256s"`
	HistoricalLedgerHeadSHA256 string   `json:"historical_ledger_head_sha256"`
	HistoricalLedgerEntries    int      `json:"historical_ledger_entries"`
}

// AuthorityRevision is this authority version's qualification revision.
const AuthorityRevision = 4

// QualificationLineage records the earlier authority versions whose Gate-A
// qualification scopes this version supersedes. A Gate-A receipt and its
// sealed parameters are credentials for the exact executable that produced
// them, and the Gate-A attempt registry scopes attempts by authority SHA-256;
// a new source revision is therefore qualified under a new authority version
// with its own, fresh registry scope. Superseded scopes, receipts and sealed
// parameters stay immutable historical evidence: nothing is inherited.
type QualificationLineage struct {
	AuthorityRevision           int      `json:"authority_revision"`
	SupersededAuthoritySHA256s  []string `json:"superseded_production_authority_sha256s"`
	InheritsGateAQualifications bool     `json:"inherits_gate_a_qualifications"`
	Basis                       string   `json:"basis"`
}

// DiskFloors are the observational disk floors (free GiB on the root).
type DiskFloors struct {
	WarningFreeGiB         float64 `json:"warning_free_gib"`
	PauseAtBoundaryFreeGiB float64 `json:"pause_at_boundary_free_gib"`
	HardStopFreeGiB        float64 `json:"hard_stop_free_gib"`
	ObserverMayDelete      bool    `json:"observer_may_delete"`
}

// MemoryFloors are the host memory floors.
type MemoryFloors struct {
	PreflightAvailableGiBMin int `json:"preflight_available_gib_min"`
	ExecuteAvailableGiBMin   int `json:"execute_available_gib_min"`
}

// ReviewThresholds are the rolling-window hard scientific stop rules. They
// only ever stop the production; they never change a schedule.
type ReviewThresholds struct {
	RollingWindowExecuted                  int      `json:"rolling_window_executed"`
	MaxConsecutiveReview                   int      `json:"max_consecutive_review"`
	MaxConsecutiveNotTrainable             int      `json:"max_consecutive_not_trainable"`
	FractionEvaluationMinExecuted          int      `json:"fraction_evaluation_min_executed"`
	MaxReviewFraction                      float64  `json:"max_review_fraction"`
	MaxExcludeFraction                     float64  `json:"max_exclude_fraction"`
	MaxNotTrainableFraction                float64  `json:"max_not_trainable_fraction"`
	SameReasonWindowLimit                  int      `json:"same_reason_window_limit"`
	SameFamilyEffectNotObservedConsecutive int      `json:"same_family_effect_not_observed_consecutive"`
	ContinuableReviewReasons               []string `json:"continuable_review_reasons"`
}

// TelemetryGates are the per-episode telemetry gates.
type TelemetryGates struct {
	MinCoveragePctInclude         float64 `json:"min_coverage_pct_include"`
	MinCoveragePctImmediateReview float64 `json:"min_coverage_pct_immediate_review"`
	MaxMissing                    int     `json:"max_missing"`
	MaxCollectionFailed           int     `json:"max_collection_failed"`
	MaxFailedFetchesInWindow      int     `json:"max_failed_fetches_in_window"`
	CounterResetSignalsReviewAt   int     `json:"counter_reset_signals_review_at"`
	MemoryObservedZeroReview      bool    `json:"memory_observed_zero_review"`
}

// ControllerPolicy is the machine-enforced controller policy.
type ControllerPolicy struct {
	MaxEpisodeDurationSeconds        int              `json:"max_episode_duration_seconds"`
	CleanupGraceSeconds              int              `json:"cleanup_grace_seconds"`
	PollIntervalSeconds              int              `json:"poll_interval_seconds"`
	Disk                             DiskFloors       `json:"disk"`
	Memory                           MemoryFloors     `json:"memory"`
	InotifyMaxUserInstances          int              `json:"inotify_max_user_instances"`
	InotifyMaxUserWatchesMin         int              `json:"inotify_max_user_watches_min"`
	NodesReady                       int              `json:"nodes_ready"`
	EmptySlotReviewAfterConsecutive  int              `json:"empty_slot_review_after_consecutive"`
	ControlledFaultSlotPolicyDefault string           `json:"controlled_fault_slot_policy_default"`
	ReviewThresholds                 ReviewThresholds `json:"review_thresholds"`
	TelemetryGates                   TelemetryGates   `json:"telemetry_gates"`
}

// Authority is the sealed production authority.
type Authority struct {
	Schema                 string               `json:"schema"`
	SelectorVersion        string               `json:"selector_version"`
	Program                string               `json:"program"`
	CampaignID             string               `json:"campaign_id"`
	Classification         string               `json:"classification"`
	DistributionClaim      string               `json:"distribution_claim"`
	Contracts              Contracts            `json:"contracts"`
	Cohort                 Cohort               `json:"cohort"`
	Deployment             Deployment           `json:"deployment"`
	SeedDomain             SeedDomain           `json:"seed_domain"`
	ForbiddenSeedRanges    []SeedRange          `json:"forbidden_seed_ranges"`
	ExcludedSeeds          []int64              `json:"excluded_seeds"`
	ExcludedSeedRegistries []RegistryPin        `json:"excluded_seed_registries"`
	Execution              Execution            `json:"execution"`
	Epoch                  EpochPolicy          `json:"epoch"`
	FaultFamilies          []FaultFamily        `json:"fault_families"`
	DeferredFaultFamilies  []string             `json:"deferred_fault_families"`
	Novelty                Novelty              `json:"novelty"`
	HistoricalRefusals     HistoricalRefusals   `json:"historical_authority_refusals"`
	QualificationLineage   QualificationLineage `json:"qualification_lineage"`
	Controller             ControllerPolicy     `json:"controller"`
}

// CorpusMember is one world of the immutable novelty base corpus.
type CorpusMember struct {
	WorldID     string                      `json:"world_id"`
	Source      string                      `json:"source"`
	Seed        int64                       `json:"seed"`
	Fingerprint factory.TopologyFingerprint `json:"fingerprint"`
	// WorldBundleSHA256 is recorded where the corpus file pins it (D9
	// corpus files); empty otherwise.
	WorldBundleSHA256 string `json:"world_bundle_sha256,omitempty"`
}

// Novelty corpus sources.
const (
	SourceReference  = "PRE_V4_REFERENCE_SET"
	SourceHistorical = "FACTORY_V4_HISTORICAL"
	SourceCorpus     = "FACTORY_V4_G1_G36_FREEZE"
	SourceProduction = "THIS_PRODUCTION"
)

// Sealed is the embedded authority, its bytes and SHA-256, and its verified
// novelty base corpus.
type Sealed struct {
	Authority Authority
	Raw       []byte
	SHA256    string
	Base      []CorpusMember
}

// Family returns the admitted family named f.
func (a Authority) Family(f string) (FaultFamily, bool) {
	for _, x := range a.FaultFamilies {
		if x.Family == f {
			return x, true
		}
	}

	return FaultFamily{}, false
}

// FamilyByActuator returns the admitted family whose actuator is id.
func (a Authority) FamilyByActuator(id string) (FaultFamily, bool) {
	for _, x := range a.FaultFamilies {
		if x.ActuatorID == id {
			return x, true
		}
	}

	return FaultFamily{}, false
}

func strictDecode(raw []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("trailing data")
	}

	return nil
}

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)

	return hex.EncodeToString(s[:])
}

// Load returns the embedded sealed production authority.
func Load() (Sealed, error) {
	raw, err := sealedFS.ReadFile(ConfigFile)
	if err != nil {
		return Sealed{}, fmt.Errorf("%w: %v", ErrInvalidAuthority, err)
	}

	return Decode(raw, EmbeddedNovelty)
}

// Decode strictly decodes and validates an authority and loads its pinned
// novelty corpus through read. Exported so tests can prove tampering fails.
func Decode(raw []byte, read func(string) ([]byte, error)) (Sealed, error) {
	var a Authority
	if err := strictDecode(raw, &a); err != nil {
		return Sealed{}, fmt.Errorf("%w: %v", ErrInvalidAuthority, err)
	}
	if err := a.Validate(); err != nil {
		return Sealed{}, err
	}
	s := Sealed{Authority: a, Raw: append([]byte(nil), raw...), SHA256: sha256Hex(raw)}
	base, err := loadCorpus(a.Novelty, read)
	if err != nil {
		return Sealed{}, err
	}
	s.Base = base

	return s, nil
}

func pinned(read func(string) ([]byte, error), name, sha string) ([]byte, error) {
	raw, err := read(name)
	if err != nil {
		return nil, fmt.Errorf("%w: novelty file %s: %v", ErrInvalidAuthority, name, err)
	}
	if got := sha256Hex(raw); got != sha {
		return nil, fmt.Errorf("%w: novelty file %s sha256 %s, pinned %s", ErrInvalidAuthority, name, got, sha)
	}

	return raw, nil
}

func corpusErr(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidAuthority, fmt.Sprintf(format, args...))
}

// decodeReferenceSet decodes the pinned pre-v4 topology reference set.
func decodeReferenceSet(raw []byte, size int) ([]CorpusMember, error) {
	var ref struct {
		Schema string                      `json:"schema"`
		Source *factory.ReferenceSetSource `json:"source,omitempty"`
		Worlds []factory.CorpusWorld       `json:"worlds"`
	}
	if err := strictDecode(raw, &ref); err != nil || ref.Schema != factory.ReferenceSetSchema || len(ref.Worlds) != size {
		return nil, corpusErr("reference set schema %q, %d worlds: %v", ref.Schema, len(ref.Worlds), err)
	}
	out := make([]CorpusMember, 0, len(ref.Worlds))
	for _, w := range ref.Worlds {
		out = append(out, CorpusMember{WorldID: w.WorldID, Source: SourceReference, Fingerprint: w.Fingerprint})
	}

	return out, nil
}

// decodeWorldsFile decodes one pinned seeded-worlds corpus file.
func decodeWorldsFile(raw []byte, file, schema, source string, count int) ([]CorpusMember, error) {
	type world struct {
		WorldID            string                      `json:"world_id"`
		CampaignGeneration int64                       `json:"campaign_generation,omitempty"`
		ProductionID       string                      `json:"production_id,omitempty"`
		Regime             string                      `json:"regime"`
		Seed               int64                       `json:"seed"`
		LoadProfile        string                      `json:"load_profile,omitempty"`
		GeneratorSHA       string                      `json:"generator_sha"`
		SourceEvidence     string                      `json:"source_evidence"`
		SidecarSHA256      string                      `json:"sidecar_sha256,omitempty"`
		SourceSHA256       string                      `json:"source_sha256,omitempty"`
		WorldBundleSHA256  string                      `json:"world_bundle_sha256,omitempty"`
		Fingerprint        factory.TopologyFingerprint `json:"fingerprint"`
	}
	var doc struct {
		Schema                 string   `json:"schema"`
		Note                   string   `json:"note"`
		Excluded               []string `json:"excluded_without_fingerprint,omitempty"`
		FreezeRoot             string   `json:"freeze_root,omitempty"`
		FreezeSHA256SUMSSHA256 string   `json:"freeze_sha256sums_sha256,omitempty"`
		Worlds                 []world  `json:"worlds"`
	}
	if err := strictDecode(raw, &doc); err != nil || doc.Schema != schema || len(doc.Worlds) != count {
		return nil, corpusErr("%s: schema %q, %d worlds (want %d): %v", file, doc.Schema, len(doc.Worlds), count, err)
	}
	out := make([]CorpusMember, 0, len(doc.Worlds))
	for _, w := range doc.Worlds {
		if w.Fingerprint.Version != factory.TopologyFingerprintVersion || w.Seed == 0 {
			return nil, corpusErr("%s: world %s has no v1 fingerprint or seed", file, w.WorldID)
		}
		if w.WorldBundleSHA256 != "" && !sha256Pattern.MatchString(w.WorldBundleSHA256) {
			return nil, corpusErr("%s: world %s bundle %q", file, w.WorldID, w.WorldBundleSHA256)
		}
		out = append(out, CorpusMember{WorldID: w.WorldID, Source: source, Seed: w.Seed, Fingerprint: w.Fingerprint, WorldBundleSHA256: w.WorldBundleSHA256})
	}

	return out, nil
}

// finishCorpus refuses empty or duplicate world IDs and orders by world ID.
func finishCorpus(out []CorpusMember) ([]CorpusMember, error) {
	seen := map[string]bool{}
	for _, m := range out {
		if m.WorldID == "" || seen[m.WorldID] {
			return nil, corpusErr("empty or duplicate corpus world %q", m.WorldID)
		}
		seen[m.WorldID] = true
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].WorldID < out[j].WorldID })

	return out, nil
}

func loadCorpus(n Novelty, read func(string) ([]byte, error)) ([]CorpusMember, error) {
	refRaw, err := pinned(read, n.ReferenceSetFile, n.ReferenceSetSHA256)
	if err != nil {
		return nil, err
	}
	out, err := decodeReferenceSet(refRaw, n.ReferenceSetSize)
	if err != nil {
		return nil, err
	}
	for _, f := range []struct {
		file, sha, schema, source string
		count                     int
	}{
		{n.HistoricalWorldsFile, n.HistoricalWorldsSHA256, "arena.factory.factory-v4-historical-worlds.v1", SourceHistorical, n.HistoricalWorldsCount},
		{n.CorpusWorldsFile, n.CorpusWorldsSHA256, "arena.factory.factory-v4-g1-g36-worlds.v1", SourceCorpus, n.CorpusWorldsCount},
	} {
		raw, err := pinned(read, f.file, f.sha)
		if err != nil {
			return nil, err
		}
		ws, err := decodeWorldsFile(raw, f.file, f.schema, f.source, f.count)
		if err != nil {
			return nil, err
		}
		out = append(out, ws...)
	}

	return finishCorpus(out)
}

// regimes and profiles this authority may name.
var (
	eligibleRegimes = map[string]bool{"small_sparse": true, "small_dense": true, "medium_mixed": true}
	healthyProfiles = map[string]bool{"HEALTHY_LOW": true, "HEALTHY_NORMAL": true, "HEALTHY_HIGH": true}
	highRegimes     = map[string]bool{"small_sparse": true, "small_dense": true}
	// wave1 is the only admitted family set (decision: wave-1 scope).
	wave1 = map[string]struct{ actuator, kind string }{
		"LATENCY_DEGRADATION": {"F-SERVICE-LATENCY", "workload_control"},
		"SERVICE_ERROR":       {"F-ERROR-RATE", "workload_control"},
		"DB_LOCK_CONTENTION":  {"F-PG-LOCK-CONTENTION", "postgresql"},
		"REDIS_SLOW":          {"F-REDIS-LATENCY", "redis"},
	}
	targetRules = map[string]string{
		"LATENCY_DEGRADATION": TargetRuleSyncCallersBelowTimeout,
		"SERVICE_ERROR":       TargetRuleServiceExercised,
		"DB_LOCK_CONTENTION":  TargetRulePostgresContention,
		"REDIS_SLOW":          TargetRuleRedisSlotExercised,
	}
	deferredRequired = []string{"QUEUE_BACKLOG", "RETRY_STORM", "DLQ_OR_POISON", "BAD_DEPLOY", "TRAFFIC_SPIKE", "LOAD_CRASH", "POD_CRASH"}
)

// Validate checks every invariant of the authority.
func (a Authority) Validate() error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", ErrInvalidAuthority, fmt.Sprintf(format, args...))
	}
	if a.Schema != AuthoritySchema || a.SelectorVersion != SelectorVersion || a.CampaignID != CampaignID {
		return bad("schema %q / selector %q / campaign %q", a.Schema, a.SelectorVersion, a.CampaignID)
	}
	for _, f := range []struct{ name, v string }{{"program", a.Program}, {"classification", a.Classification}, {"distribution_claim", a.DistributionClaim},
		{"cohort", a.Cohort.ID}, {"kube_context", a.Cohort.KubeContext}, {"profile_name", a.Deployment.ProfileName}} {
		if !identifierPattern.MatchString(f.v) {
			return bad("%s %q", f.name, f.v)
		}
	}
	if err := a.validateContracts(); err != nil {
		return err
	}
	if err := a.validateSeeds(); err != nil {
		return err
	}
	e := a.Execution
	if e.MaxConcurrentWorlds != 1 || e.AutomaticRetry || e.BoundedByGenerationCount {
		return bad("execution must be one world, no automatic retry, not bounded by a generation count")
	}
	if fmt.Sprint(e.Termination) != fmt.Sprint([]string{"HUMAN_STOP", "DATASET_SUFFICIENCY_DECISION", "HARD_STOP"}) {
		return bad("termination %v", e.Termination)
	}
	if err := a.validateEpoch(); err != nil {
		return err
	}
	if err := a.validateFamilies(); err != nil {
		return err
	}
	if a.Novelty.NearDuplicateThreshold != factory.NearDuplicateThreshold {
		return bad("near duplicate threshold %v must equal the DQ threshold %v", a.Novelty.NearDuplicateThreshold, factory.NearDuplicateThreshold)
	}
	for _, s := range []string{a.Novelty.ReferenceSetSHA256, a.Novelty.HistoricalWorldsSHA256, a.Novelty.CorpusWorldsSHA256, a.HistoricalRefusals.HistoricalLedgerHeadSHA256} {
		if !sha256Pattern.MatchString(s) {
			return bad("sha256 %q", s)
		}
	}
	if len(a.HistoricalRefusals.CampaignIDs) == 0 || len(a.HistoricalRefusals.AuthorizationSHA256s) == 0 {
		return bad("historical authority refusals must be pinned")
	}
	for _, id := range a.HistoricalRefusals.CampaignIDs {
		if id == CampaignID {
			return bad("the production refuses itself")
		}
	}
	if err := a.QualificationLineage.validate(); err != nil {
		return err
	}

	return a.validateController()
}

// validateContracts checks the contracts, cohort and deployment (shared by
// D7 and D9).
func (a Authority) validateContracts() error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", ErrInvalidAuthority, fmt.Sprintf(format, args...))
	}
	c := a.Contracts
	for _, v := range []struct{ name, got, want string }{
		{"dataset_quality_contract", c.DatasetQualityContract, factory.DatasetQualityContract},
		{"telemetry_completeness_schema", c.TelemetryCompletenessSchema, factory.TelemetryCompletenessSchema},
		{"provenance_schema", c.ProvenanceSchema, factory.ProvenanceSchema},
		{"generation_config_version", c.GenerationConfigVersion, factory.GenerationConfigVersion},
		{"controlled_fault_load_qualification", c.ControlledFaultLoadQualification, factory.ControlledFaultLoadQualificationVersion},
		{"world_schema_version", c.WorldSchemaVersion, "v1"},
		{"healthy_scenario", c.HealthyScenario, "E1"},
		{"controlled_fault_scenario", c.ControlledFaultScenario, "E2"},
		{"harness_recovery_role", c.HarnessRecoveryRole, HarnessRecoveryRole},
		{"brain_remediation_under_test", c.BrainRemediationUnderTest, BrainRemediationUnderTest},
	} {
		if v.got != v.want {
			return bad("%s %q, this build's contract is %q", v.name, v.got, v.want)
		}
	}
	// The harness's fixed Factory timing: a 1020 s window, a v5 fault
	// injected from 180 s and removed at its 600 s backstop.
	if c.HealthyScenarioVersion != 12 || c.ControlledFaultScenarioVersion != 5 || c.ObservationWindowSeconds != 1020 ||
		c.HarnessBaselineSeconds != 120 || c.PreInjectionSegmentSeconds != 180 || c.FaultActiveSeconds != 600 {
		return bad("episode timing contract %+v", c)
	}
	if a.Cohort.KubeSystemUID == "" || len(a.Cohort.Nodes) == 0 || a.Cohort.HostCPUs <= 0 || a.Cohort.HostMemTotalGiBMin <= 0 {
		return bad("cohort identity incomplete")
	}
	if _, err := regexp.Compile(a.Cohort.WorldNamespacePattern); err != nil || a.Cohort.WorldNamespacePattern == "" {
		return bad("world namespace regex %q", a.Cohort.WorldNamespacePattern)
	}
	if a.Deployment.ClusterCPUMilli <= 0 || a.Deployment.ClusterMemoryMiB <= 0 || a.Deployment.ClusterPods <= 0 {
		return bad("deployment capacity must be positive")
	}

	return nil
}

func (l QualificationLineage) validate() error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: qualification lineage: %s", ErrInvalidAuthority, fmt.Sprintf(format, args...))
	}
	if l.AuthorityRevision != AuthorityRevision {
		return bad("authority_revision %d, this build's is %d", l.AuthorityRevision, AuthorityRevision)
	}
	if l.InheritsGateAQualifications {
		return bad("an authority version never inherits a superseded Gate-A qualification")
	}
	if len(l.SupersededAuthoritySHA256s) == 0 || strings.TrimSpace(l.Basis) == "" {
		return bad("superseded authorities and basis must be pinned")
	}
	seen := map[string]bool{}
	for _, h := range l.SupersededAuthoritySHA256s {
		if !sha256Pattern.MatchString(h) || seen[h] {
			return bad("superseded authority sha256 %q", h)
		}
		seen[h] = true
	}

	return nil
}

func (a Authority) validateSeeds() error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", ErrInvalidAuthority, fmt.Sprintf(format, args...))
	}
	d := a.SeedDomain
	if d.Start < 1 || d.Size < 1 || d.Start > (1<<62)-d.Size || d.Basis == "" {
		return bad("seed domain must be a positive range with its basis")
	}
	if len(a.ForbiddenSeedRanges) == 0 {
		return bad("forbidden seed ranges must name every earlier domain")
	}
	for _, r := range a.ForbiddenSeedRanges {
		if r.End <= r.Start || r.Basis == "" {
			return bad("forbidden range [%d,%d) needs extent and basis", r.Start, r.End)
		}
		if r.Start < d.Start+d.Size && d.Start < r.End {
			return bad("seed domain overlaps forbidden range [%d,%d) (%s)", r.Start, r.End, r.Basis)
		}
	}
	if a.ExcludedSeeds == nil || !sort.SliceIsSorted(a.ExcludedSeeds, func(i, j int) bool { return a.ExcludedSeeds[i] < a.ExcludedSeeds[j] }) {
		return bad("excluded_seeds must be an explicit sorted list")
	}
	excluded := map[int64]bool{}
	for _, s := range a.ExcludedSeeds {
		excluded[s] = true
	}
	if len(a.ExcludedSeedRegistries) == 0 {
		return bad("excluded seed registries must be pinned")
	}
	for _, r := range a.ExcludedSeedRegistries {
		if r.Name == "" || !sha256Pattern.MatchString(r.SHA256) || r.TotalSeedCount < 1 || r.InDomainSeeds == nil {
			return bad("registry %q incomplete", r.Name)
		}
		for _, s := range r.InDomainSeeds {
			if !d.Contains(s) || !excluded[s] {
				return bad("registry %s in-domain seed %d not excluded", r.Name, s)
			}
		}
	}

	return nil
}

func (a Authority) validateEpoch() error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", ErrInvalidAuthority, fmt.Sprintf(format, args...))
	}
	p := a.Epoch
	if p.Size != EpochSize || p.HealthySlots != HealthySlots || p.ControlledFaultSlots != FaultSlots || p.HealthySlots+p.ControlledFaultSlots != p.Size {
		return bad("epoch %d = %d healthy + %d controlled-fault; the sealed allocation is 24 = 14 + 10", p.Size, p.HealthySlots, p.ControlledFaultSlots)
	}
	if p.SeedsPerSlot < 1 || p.SeedsPerSlot > 64 || p.AllocationBasis == "" {
		return bad("seeds per slot %d / allocation basis", p.SeedsPerSlot)
	}
	if p.PlanningCorpus.Healthy != 36 || p.PlanningCorpus.ControlledFault != 0 {
		return bad("planning corpus must be the immutable G1-G36 corpus (36 healthy, 0 controlled-fault)")
	}
	n := 0
	for _, c := range p.HealthyCells {
		if !eligibleRegimes[c.Regime] || !healthyProfiles[c.LoadProfile] || c.Count < 1 {
			return bad("healthy cell %+v", c)
		}
		if c.LoadProfile == "HEALTHY_HIGH" && !highRegimes[c.Regime] {
			return bad("HEALTHY_HIGH is not eligible in %s", c.Regime)
		}
		n += c.Count
	}
	if n != p.HealthySlots {
		return bad("healthy cells hold %d slots, want %d", n, p.HealthySlots)
	}
	if len(p.ControlledFaultRegimes) == 0 {
		return bad("controlled-fault regimes")
	}
	for _, r := range p.ControlledFaultRegimes {
		if !eligibleRegimes[r] {
			return bad("controlled-fault regime %q", r)
		}
	}
	if p.ControlledFaultLoadProfile != "SEALED_STRATIFIED" || p.GateACanaryLoadProfile != "HEALTHY_NORMAL" {
		return bad("controlled-fault profiles must be sealed strata; Gate A and canary remain NORMAL")
	}
	wantCells, _ := json.Marshal(p.HealthyCells)
	gotCells, _ := json.Marshal(p.ControlledFaultCells)
	if !bytes.Equal(wantCells, gotCells) || p.TrainingStratification != TrainingStratification {
		return bad("controlled-fault cells must match healthy allocation and require training stratification")
	}
	if p.Interleave == "" || p.ControlledFaultRotation == "" {
		return bad("interleave / rotation rule must be recorded")
	}

	return nil
}

func (a Authority) validateFamilies() error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", ErrInvalidAuthority, fmt.Sprintf(format, args...))
	}
	if len(a.FaultFamilies) != len(wave1) {
		return bad("%d fault families; wave 1 admits exactly %d", len(a.FaultFamilies), len(wave1))
	}
	seen := map[string]bool{}
	for _, f := range a.FaultFamilies {
		w, ok := wave1[f.Family]
		if !ok || seen[f.Family] || f.Wave != 1 {
			return bad("family %q (wave %d) is not an admitted wave-1 family", f.Family, f.Wave)
		}
		seen[f.Family] = true
		if err := validateFamilyBinding(f, w.actuator, w.kind, a.Contracts.FaultActiveSeconds); err != nil {
			return err
		}
	}
	for _, d := range deferredRequired {
		found := false
		for _, x := range a.DeferredFaultFamilies {
			found = found || x == d
		}
		if !found {
			return bad("deferred family %s must be named", d)
		}
		if _, ok := wave1[d]; ok {
			return bad("deferred family %s is admitted", d)
		}
	}

	return nil
}

// validateFamilyBinding checks one admitted family's binding, ladder,
// selection contract and effect criterion (shared by D7 and D9).
// DBLockHoldMs is the fixed DB_LOCK_CONTENTION lock hold.
const DBLockHoldMs int64 = 240_000

func validateFamilyBinding(f FaultFamily, actuator, kind string, faultActiveSeconds int) error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", ErrInvalidAuthority, fmt.Sprintf(format, args...))
	}
	if f.ActuatorID != actuator || f.ProviderKind != kind || f.TargetRule != targetRules[f.Family] || f.ExpectedCondition == "" || f.Operation == "" {
		return bad("family %s binding %+v", f.Family, f)
	}
	if f.Family == "DB_LOCK_CONTENTION" && (len(f.Ladder) != 1 || len(f.Ladder[0]) != 2 || f.Ladder[0]["lock_rows"] != 1) {
		return bad("DB_LOCK_CONTENTION requires one predeclared row-1 qualification; row counts do not establish severity")
	}
	if len(f.Ladder) < 2 && f.Family != "DB_LOCK_CONTENTION" {
		return bad("family %s needs a predeclared parameter ladder", f.Family)
	}
	for i, rung := range f.Ladder {
		if len(rung) == 0 {
			return bad("family %s rung %d empty", f.Family, i)
		}
		if i > 0 && !moreSevere(f.Ladder[i-1], rung) {
			return bad("family %s ladder must be strictly increasing in severity at rung %d", f.Family, i)
		}
	}
	if f.Family == "LATENCY_DEGRADATION" {
		for _, rung := range f.Ladder {
			if rung["latency_ms"] >= CallTimeoutBoundaryMs {
				return bad("LATENCY_DEGRADATION rung %d ms is not below the %d ms call-timeout boundary", rung["latency_ms"], CallTimeoutBoundaryMs)
			}
		}
	}
	if f.Family == "SERVICE_ERROR" && (f.SelectionUnit != ServiceErrorSelectionUnit || !f.RetryAmplificationExpected ||
		!strings.Contains(f.ParameterSemantics, "trace") || !strings.Contains(f.ParameterSemantics, "NOT")) {
		return bad("SERVICE_ERROR must declare selection_unit TRACE, retry amplification and trace-level error_ppm semantics (D7A-SCI-001)")
	}
	if f.Family != "SERVICE_ERROR" && (f.SelectionUnit != "" || f.ParameterSemantics != "" || f.RetryAmplificationExpected) {
		return bad("family %s declares an undefined selection contract", f.Family)
	}
	if f.Family == "DB_LOCK_CONTENTION" {
		for _, rung := range f.Ladder {
			// The lock is held 240 s, not to the 600 s backstop
			// (faultActiveSeconds): the 300 s maximum is a safety bound,
			// not configuration -- the F4 actuator's parameter range and,
			// independently, the datastore capability (maxRowLockHold)
			// refuse a longer hold, and the F04-BOUNDED-LOCK rule admits
			// at most 240 s (docs/SAFETY.md). The lock clears natively at
			// its hold and the held fault ends there
			// (episodeharness.holdToBackstop), so an F04 remediation, and
			// any HIGH approval it needs, must land within onset + 240 s.
			if rung["hold_ms"] != DBLockHoldMs || DBLockHoldMs > int64(faultActiveSeconds)*1000 {
				return bad("DB_LOCK_CONTENTION hold_ms must be the fixed %d ms lock hold", DBLockHoldMs)
			}
		}
	}
	r := f.EffectReceipt
	if r.AffectedSignal == "" || r.MinAffectedOps < 1 || r.MinAffectedFraction <= 0 || r.MinAffectedFraction > 1 {
		return bad("family %s effect receipt %+v", f.Family, r)
	}

	return nil
}

// moreSevere reports whether b is at least as severe as a in every
// parameter and strictly more in one (same parameter set).
func moreSevere(a, b map[string]int64) bool {
	if len(a) != len(b) {
		return false
	}
	strict := false
	for k, va := range a {
		vb, ok := b[k]
		if !ok || vb < va {
			return false
		}
		strict = strict || vb > va
	}

	return strict
}

func (a Authority) validateController() error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", ErrInvalidAuthority, fmt.Sprintf(format, args...))
	}
	c := a.Controller
	if c.MaxEpisodeDurationSeconds <= 0 || c.CleanupGraceSeconds <= 0 || c.PollIntervalSeconds <= 0 {
		return bad("controller durations must be positive")
	}
	d := c.Disk
	if !(d.HardStopFreeGiB > 0 && d.HardStopFreeGiB < d.PauseAtBoundaryFreeGiB && d.PauseAtBoundaryFreeGiB < d.WarningFreeGiB) || d.ObserverMayDelete {
		return bad("disk floors must satisfy 0 < hard (%v) < pause (%v) < warning (%v) and no observer may delete", d.HardStopFreeGiB, d.PauseAtBoundaryFreeGiB, d.WarningFreeGiB)
	}
	if d.WarningFreeGiB != 40 || d.PauseAtBoundaryFreeGiB != 25 || d.HardStopFreeGiB != 12 {
		return bad("disk floors are the decided 40/25/12 GiB")
	}
	if c.Memory.PreflightAvailableGiBMin <= 0 || c.Memory.ExecuteAvailableGiBMin <= 0 || c.NodesReady < 1 || c.InotifyMaxUserInstances < 1 {
		return bad("host floors incomplete")
	}
	if c.EmptySlotReviewAfterConsecutive < 1 {
		return bad("empty slot review threshold")
	}
	if c.ControlledFaultSlotPolicyDefault != SlotPolicyPause {
		return bad("the default controlled-fault slot policy is PAUSE")
	}
	t := c.ReviewThresholds
	if t.RollingWindowExecuted < 1 || t.MaxConsecutiveReview < 1 || t.MaxConsecutiveNotTrainable < 1 || t.SameFamilyEffectNotObservedConsecutive < 1 {
		return bad("review thresholds")
	}

	return nil
}

// Controlled-fault slot policies when an authorization does not admit
// CONTROLLED_FAULT: stop at the slot (PAUSE) or record it skipped. Either
// depends only on the authorization, never on an outcome.
const (
	SlotPolicyPause        = "PAUSE"
	SlotPolicySkipRecorded = "SKIP_RECORDED"
)

// Experiment-restoration metadata every production episode carries.
const (
	HarnessRecoveryRole       = "EXPERIMENT_RESTORATION"
	BrainRemediationUnderTest = "NO"
)

// CallTimeoutBoundaryMs is the generated worlds' service call timeout
// (S-DEPENDENCY-TIMEOUT-CASCADE); a wave-1 latency rung stays below it.
const CallTimeoutBoundaryMs = 1000
