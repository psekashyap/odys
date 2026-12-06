package campaign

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

	"github.com/psekashyap/odys/arena/internal/factory"
)

// Selector v2 identity. v2 adds a sealed per-generation cell schedule,
// cross-generation seed uniqueness and a selection-time novelty gate, so it
// selects differently from v1: it is a new selector version. v1 (and its
// embedded qualification-campaign.json config) is untouched and remains
// the authority of the historical G000000 freeze only.
const (
	SelectorVersionV2      = "arena.factory.campaign-selector.v2"
	SelectorConfigSchemaV2 = "arena.factory.campaign-selector-config.v2"
	FreezeSchemaV2         = "arena.factory.campaign-selection-freeze.v2"
	HistoricalWorldsSchema = "arena.factory.factory-v4-historical-worlds.v1"

	// Authorization block kinds, in their only legal order.
	BlockKindPilot     = "PILOT"
	BlockKindMain      = "MAIN"
	BlockKindExtension = "EXTENSION"

	// InotifyModeExact: the host and every node must read exactly the
	// authority value (the Day-6 D6-LOG-01 rule).
	InotifyModeExact = "EXACT"
)

//go:embed configs-bounded/*.json novelty/*.json
var sealedV2 embed.FS

// boundedConfigFiles names the embedded v2 authority of each sealed campaign
// (the campaign ID keeps its recorded spelling; see campaignConfigFiles).
var boundedConfigFiles = map[string]string{
	"D7F4_BOUNDED_16VCPU_CAMPAIGN_V1": "bounded-campaign.json",
}

// noveltyFiles maps each novelty file name a sealed authority records to its
// embedded file. The recorded names are part of the authority bytes, whose
// SHA-256 issued freezes and receipts carry, so they stay as recorded; the
// embedded files have plain names and unchanged bytes (each is pinned by its
// own SHA-256 in the authority).
var noveltyFiles = map[string]string{
	"topology-reference-set-pre-v4.json": "topology-reference-set.json",
	"factory-v4-historical-worlds.json":  "historical-worlds.json",
}

// readNovelty reads the embedded novelty file a sealed authority names.
func readNovelty(name string) ([]byte, error) {
	file, ok := noveltyFiles[name]
	if !ok {
		return nil, fmt.Errorf("campaign: no embedded novelty file %q", name)
	}

	return sealedV2.ReadFile("novelty/" + file)
}

// BoundsV2 are the campaign's episode bounds and execution invariants.
type BoundsV2 struct {
	MinEpisodes         int  `json:"min_episodes"`
	TargetEpisodes      int  `json:"target_episodes"`
	MaxEpisodes         int  `json:"max_episodes"`
	MaxConcurrentWorlds int  `json:"max_concurrent_worlds"`
	AutomaticRetry      bool `json:"automatic_retry"`
}

// BlockV2 is one human authorization block: a contiguous generation range
// that runs only under its own authorization record.
type BlockV2 struct {
	Name                 string `json:"name"`
	Kind                 string `json:"kind"`
	FirstGeneration      int64  `json:"first_generation"`
	LastGeneration       int64  `json:"last_generation"`
	HumanReviewGateAfter bool   `json:"human_review_gate_after"`
	Requires             string `json:"requires"`
}

// CellV2 is one generation's sealed cell: exactly one regime and one load
// profile. The cell of a generation never changes.
type CellV2 struct {
	Generation  int64  `json:"generation"`
	Block       string `json:"block"`
	Regime      string `json:"regime"`
	LoadProfile string `json:"load_profile"`
}

// RegimePolicyV2 separates source-eligible regimes this cohort runs from
// those it defers (capacity), without touching the five-regime rule.
type RegimePolicyV2 struct {
	Eligible       []string `json:"eligible"`
	Deferred       []string `json:"deferred"`
	DeferredReason string   `json:"deferred_reason"`
}

// ProfilePolicyV2 classifies the healthy load profiles for this campaign.
type ProfilePolicyV2 struct {
	Required        []string `json:"required"`
	Optional        []string `json:"optional"`
	OptionalRegimes []string `json:"optional_regimes"`
	Deferred        []string `json:"deferred"`
}

// SeedRange is a half-open seed range [Start, End) with its basis.
type SeedRange struct {
	Start int64  `json:"start"`
	End   int64  `json:"end"`
	Basis string `json:"basis"`
}

// RegistryPin names an external seed registry the excluded seeds were
// derived from; the in-domain seeds it holds must all be excluded.
type RegistryPin struct {
	Name           string  `json:"name"`
	SHA256         string  `json:"sha256"`
	InDomainSeeds  []int64 `json:"in_domain_seeds"`
	TotalSeedCount int     `json:"total_seed_count"`
}

// NoveltyV2 pins the novelty corpus. Both files are embedded in the build;
// the config binds them by SHA-256, so the corpus is part of the sealed
// selector authority.
type NoveltyV2 struct {
	NearDuplicateThreshold float64 `json:"near_duplicate_threshold"`
	ReferenceSetFile       string  `json:"reference_set_file"`
	ReferenceSetSHA256     string  `json:"reference_set_sha256"`
	ReferenceSetSize       int     `json:"reference_set_size"`
	HistoricalWorldsFile   string  `json:"historical_worlds_file"`
	HistoricalWorldsSHA256 string  `json:"historical_worlds_sha256"`
	HistoricalWorldsCount  int     `json:"historical_worlds_count"`
}

// CohortV2 is the runtime cohort identity the controller verifies read-only.
type CohortV2 struct {
	ID                    string   `json:"runtime_cohort_id"`
	KubeContext           string   `json:"kube_context"`
	KubeSystemUID         string   `json:"kube_system_uid"`
	Nodes                 []string `json:"nodes"`
	HostCPUs              int      `json:"host_cpus"`
	HostMemTotalGiBMin    int      `json:"host_mem_total_gib_min"`
	WorldNamespacePattern string   `json:"world_namespace_regex"`
}

// HostFloorsV2 are the read-only host/cluster safety floors.
type HostFloorsV2 struct {
	PreflightDiskFreeGiBMin     int    `json:"preflight_disk_free_gib_min"`
	PreflightDiskUsedPctMax     int    `json:"preflight_disk_used_pct_max"`
	PreflightMemAvailableGiBMin int    `json:"preflight_mem_available_gib_min"`
	ExecuteDiskFreeGiBMin       int    `json:"execute_disk_free_gib_min"`
	ExecuteMemAvailableGiBMin   int    `json:"execute_mem_available_gib_min"`
	InotifyMaxUserInstances     int    `json:"inotify_max_user_instances"`
	InotifyMode                 string `json:"inotify_mode"`
	InotifyAuthority            string `json:"inotify_authority"`
	InotifyMaxUserWatchesMin    int    `json:"inotify_max_user_watches_min"`
	NodesReady                  int    `json:"nodes_ready"`
	RuntimeImageOnEveryNode     bool   `json:"runtime_image_on_every_node"`
	// NoAutomaticRemediation must be true: the campaign controller
	// inspects the host and cluster and never repairs them. Scope (V2): it
	// does not govern FACTORY_AUTO_REMEDIATION, the episode-stage
	// application remediation inside an owned world, which only the Day 9
	// run configuration's optional factory_auto_remediation key can enable
	// (d9live.RunConfig); this config has no such key, so strict decoding
	// refuses one here.
	NoAutomaticRemediation bool `json:"no_automatic_remediation"`
}

// ReviewThresholdsV2 are the outcome-pattern thresholds (design section 9).
type ReviewThresholdsV2 struct {
	MaxConsecutiveReview          int      `json:"max_consecutive_review"`
	MaxReviewFraction             float64  `json:"max_review_fraction"`
	MaxExcludeFraction            float64  `json:"max_exclude_fraction"`
	MaxNotTrainableFraction       float64  `json:"max_not_trainable_fraction"`
	FractionEvaluationMinExecuted int      `json:"fraction_evaluation_min_executed"`
	MaxConsecutiveNotTrainable    int      `json:"max_consecutive_not_trainable"`
	SameReasonCampaignLimit       int      `json:"same_reason_campaign_limit"`
	SameCellNotTrainableLimit     int      `json:"same_cell_not_trainable_limit"`
	SameCellReviewSameReasonLimit int      `json:"same_cell_review_same_reason_limit"`
	ContinuableReviewReasons      []string `json:"continuable_review_reasons"`
}

// TelemetryGatesV2 are the per-episode telemetry gates (design section 10).
type TelemetryGatesV2 struct {
	MinCoveragePctInclude         float64 `json:"min_coverage_pct_include"`
	MinCoveragePctImmediateReview float64 `json:"min_coverage_pct_immediate_review"`
	MaxMissing                    int     `json:"max_missing"`
	MaxCollectionFailed           int     `json:"max_collection_failed"`
	MaxFailedFetchesInWindow      int     `json:"max_failed_fetches_in_window"`
	CounterResetSignalsReviewAt   int     `json:"counter_reset_signals_review_at"`
	MemoryObservedZeroReview      bool    `json:"memory_observed_zero_review"`
	KubeletMaxGapSeconds          float64 `json:"kubelet_max_gap_seconds"`
	PrometheusMaxGapSeconds       float64 `json:"prometheus_max_gap_seconds"`
}

// AcceptanceLevelV2 is one campaign acceptance level (design section 13).
type AcceptanceLevelV2 struct {
	AllPrimaryClosed          bool           `json:"all_primary_generations_closed"`
	ExecutedMin               int            `json:"executed_min"`
	IncludeRateMin            float64        `json:"include_rate_min"`
	ReviewRateMax             float64        `json:"review_rate_max"`
	NotTrainableRateMax       float64        `json:"not_trainable_rate_max"`
	TrainableExcludeMax       int            `json:"trainable_exclude_max"`
	IncludePerRegimeMin       int            `json:"include_per_regime_min"`
	IncludePerRequiredCellMin int            `json:"include_per_required_cell_min"`
	IncludePerProfileMin      map[string]int `json:"include_per_profile_min"`
	MaxRegimeShareOfInclude   float64        `json:"max_regime_share_of_include"`
	MaxProfileShareOfInclude  float64        `json:"max_profile_share_of_include"`
	CleanupFailureMax         int            `json:"cleanup_failure_max"`
	ArchiveFailureMax         int            `json:"archive_failure_max"`
	TelemetryFailureMax       int            `json:"telemetry_failure_max"`
	InfrastructureFailureMax  int            `json:"infrastructure_failure_max"`
	UnresolvedStopsMax        int            `json:"unresolved_stops_max"`
}

// AcceptanceV2 holds both GREEN levels; anything else is RED_ABORTED.
type AcceptanceV2 struct {
	CriteriaVersion     string            `json:"criteria_version"`
	GreenComplete       AcceptanceLevelV2 `json:"green_complete"`
	GreenWithReview     AcceptanceLevelV2 `json:"green_with_review"`
	HighIncludeFraction float64           `json:"high_include_fraction_if_executed"`
}

// ExtensionRuleV2 is the only condition under which the extension block
// may be authorized.
type ExtensionRuleV2 struct {
	RequiresAllPrimaryClosed bool     `json:"requires_all_primary_closed"`
	RequiredCellIncludeMin   int      `json:"required_cell_include_min"`
	InfrastructureRules      []string `json:"infrastructure_rules"`
	RunsAllOrNone            bool     `json:"runs_all_or_none"`
}

// ControllerPolicyV2 is the machine-enforced controller policy.
type ControllerPolicyV2 struct {
	MaxEpisodeDurationSeconds int                `json:"max_episode_duration_seconds"`
	CleanupGraceSeconds       int                `json:"cleanup_grace_seconds"`
	PollIntervalSeconds       int                `json:"poll_interval_seconds"`
	HostFloors                HostFloorsV2       `json:"host_floors"`
	ReviewThresholds          ReviewThresholdsV2 `json:"review_thresholds"`
	TelemetryGates            TelemetryGatesV2   `json:"telemetry_gates"`
	Acceptance                AcceptanceV2       `json:"acceptance"`
	Extension                 ExtensionRuleV2    `json:"extension"`
}

// SelectorConfigV2 is a bounded multi-generation campaign's sealed authority.
type SelectorConfigV2 struct {
	Schema                      string             `json:"schema"`
	SelectorVersion             string             `json:"selector_version"`
	Program                     string             `json:"program"`
	CampaignID                  string             `json:"campaign_id"`
	Classification              string             `json:"classification"`
	DistributionClaim           string             `json:"distribution_claim"`
	Scenario                    string             `json:"scenario"`
	DatasetQualityContract      string             `json:"dataset_quality_contract"`
	TelemetryCompletenessSchema string             `json:"telemetry_completeness_schema"`
	ProvenanceSchema            string             `json:"provenance_schema"`
	GenerationConfigVersion     string             `json:"generation_config_version"`
	WorldSchemaVersion          string             `json:"world_schema_version"`
	Cohort                      CohortV2           `json:"cohort"`
	Deployment                  Deployment         `json:"deployment"`
	SeedDomain                  SeedDomain         `json:"seed_domain"`
	ForbiddenSeedRanges         []SeedRange        `json:"forbidden_seed_ranges"`
	ExcludedSeeds               []int64            `json:"excluded_seeds"`
	ExcludedSeedRegistries      []RegistryPin      `json:"excluded_seed_registries"`
	Bounds                      BoundsV2           `json:"bounds"`
	SeedsPerCell                int                `json:"seeds_per_cell"`
	Regimes                     RegimePolicyV2     `json:"regimes"`
	Profiles                    ProfilePolicyV2    `json:"profiles"`
	Blocks                      []BlockV2          `json:"blocks"`
	Schedule                    []CellV2           `json:"schedule"`
	Novelty                     NoveltyV2          `json:"novelty"`
	Controller                  ControllerPolicyV2 `json:"controller"`
}

// SealedConfigV2 is the embedded v2 authority, its bytes and SHA-256, plus
// the verified novelty corpus it pins.
type SealedConfigV2 struct {
	Config     SelectorConfigV2
	Raw        []byte
	SHA256     string
	Reference  []factory.CorpusWorld
	Historical HistoricalWorlds
}

// HistoricalWorld is one Factory-v4 live world recorded before this
// campaign, with the topology fingerprint its DQ sidecar recorded.
type HistoricalWorld struct {
	WorldID        string                      `json:"world_id"`
	Regime         string                      `json:"regime"`
	Seed           int64                       `json:"seed"`
	GeneratorSHA   string                      `json:"generator_sha"`
	SourceEvidence string                      `json:"source_evidence"`
	SidecarSHA256  string                      `json:"sidecar_sha256"`
	Fingerprint    factory.TopologyFingerprint `json:"fingerprint"`
}

// HistoricalWorlds is the sealed list of earlier Factory-v4 live worlds.
type HistoricalWorlds struct {
	Schema   string            `json:"schema"`
	Note     string            `json:"note"`
	Excluded []string          `json:"excluded_without_fingerprint"`
	Worlds   []HistoricalWorld `json:"worlds"`
}

// ErrInvalidSelectorConfigV2 reports an unusable v2 authority; every
// validation failure wraps it (fail closed).
var ErrInvalidSelectorConfigV2 = errors.New("campaign: invalid v2 campaign authority")

var (
	blockNamePattern = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)
	gitSHA40Pattern  = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

// requiredProfiles, deferred regimes etc. are checked against the build's
// own contracts, never against free text.
func (c SelectorConfigV2) Validate() error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", ErrInvalidSelectorConfigV2, fmt.Sprintf(format, args...))
	}
	if c.Schema != SelectorConfigSchemaV2 || c.SelectorVersion != SelectorVersionV2 {
		return bad("schema %q / selector_version %q, this selector is %s", c.Schema, c.SelectorVersion, SelectorVersionV2)
	}
	for _, f := range []struct{ name, v string }{
		{"program", c.Program}, {"campaign_id", c.CampaignID}, {"classification", c.Classification},
		{"cohort.runtime_cohort_id", c.Cohort.ID}, {"cohort.kube_context", c.Cohort.KubeContext},
		{"world_schema_version", c.WorldSchemaVersion}, {"deployment.profile_name", c.Deployment.ProfileName},
	} {
		if !identifierPattern.MatchString(f.v) {
			return bad("%s %q is missing or not an identifier", f.name, f.v)
		}
	}
	if c.DistributionClaim != QualificationTranche {
		return bad("distribution_claim %q", c.DistributionClaim)
	}
	if c.Scenario != "E1" {
		return bad("scenario %q: a bounded healthy campaign runs E1 only", c.Scenario)
	}
	// The Factory-v4 contracts are pinned, never bumped by a campaign.
	for _, v := range []struct{ name, got, want string }{
		{"dataset_quality_contract", c.DatasetQualityContract, factory.DatasetQualityContract},
		{"telemetry_completeness_schema", c.TelemetryCompletenessSchema, factory.TelemetryCompletenessSchema},
		{"provenance_schema", c.ProvenanceSchema, factory.ProvenanceSchema},
		{"generation_config_version", c.GenerationConfigVersion, factory.GenerationConfigVersion},
	} {
		if v.got != v.want {
			return bad("%s %q, this build's contract is %s", v.name, v.got, v.want)
		}
	}
	if c.Cohort.KubeSystemUID == "" || len(c.Cohort.Nodes) == 0 || c.Cohort.HostCPUs <= 0 || c.Cohort.HostMemTotalGiBMin <= 0 {
		return bad("cohort identity is incomplete")
	}
	if _, err := regexp.Compile(c.Cohort.WorldNamespacePattern); err != nil || c.Cohort.WorldNamespacePattern == "" {
		return bad("cohort world_namespace_regex %q", c.Cohort.WorldNamespacePattern)
	}
	if c.Deployment.ClusterCPUMilli <= 0 || c.Deployment.ClusterMemoryMiB <= 0 || c.Deployment.ClusterPods <= 0 {
		return bad("deployment cluster capacity must be positive")
	}
	if err := c.validateSeeds(); err != nil {
		return err
	}
	b := c.Bounds
	if !(b.MinEpisodes >= 1 && b.MinEpisodes <= b.TargetEpisodes && b.TargetEpisodes <= b.MaxEpisodes) {
		return bad("bounds must satisfy 1 <= MIN (%d) <= TARGET (%d) <= MAX (%d)", b.MinEpisodes, b.TargetEpisodes, b.MaxEpisodes)
	}
	if b.MaxConcurrentWorlds != 1 {
		return bad("max_concurrent_worlds %d: a bounded campaign runs exactly one world at a time", b.MaxConcurrentWorlds)
	}
	if b.AutomaticRetry {
		return bad("automatic_retry must be false")
	}
	if c.SeedsPerCell < 1 || c.SeedsPerCell > 64 {
		return bad("seeds_per_cell %d outside 1..64", c.SeedsPerCell)
	}
	if err := c.validateRegimesProfiles(); err != nil {
		return err
	}
	if err := c.validateBlocksSchedule(); err != nil {
		return err
	}
	if c.Novelty.NearDuplicateThreshold != factory.NearDuplicateThreshold {
		return bad("near_duplicate_threshold %v must equal the DQ threshold %v", c.Novelty.NearDuplicateThreshold, factory.NearDuplicateThreshold)
	}
	for _, f := range []struct{ name, file, sha string }{
		{"reference set", c.Novelty.ReferenceSetFile, c.Novelty.ReferenceSetSHA256},
		{"historical worlds", c.Novelty.HistoricalWorldsFile, c.Novelty.HistoricalWorldsSHA256},
	} {
		if !identifierPattern.MatchString(f.file) || !sha256HexRegexp.MatchString(f.sha) {
			return bad("novelty %s file %q / sha256 %q", f.name, f.file, f.sha)
		}
	}

	return c.Controller.validate(c)
}

func (c SelectorConfigV2) validateSeeds() error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", ErrInvalidSelectorConfigV2, fmt.Sprintf(format, args...))
	}
	d := c.SeedDomain
	if d.Start < 1 || d.Size < 1 || d.Start > (1<<62)-d.Size || d.Basis == "" {
		return bad("seed_domain must be a positive range with its recorded basis")
	}
	if len(c.ForbiddenSeedRanges) == 0 {
		return bad("forbidden_seed_ranges must name every earlier campaign/qualification domain")
	}
	for _, r := range c.ForbiddenSeedRanges {
		if r.End <= r.Start || r.Basis == "" {
			return bad("forbidden seed range [%d,%d) needs a positive extent and basis", r.Start, r.End)
		}
		if r.Start < d.Start+d.Size && d.Start < r.End {
			return bad("seed domain [%d,%d) overlaps forbidden range [%d,%d) (%s)", d.Start, d.Start+d.Size, r.Start, r.End, r.Basis)
		}
	}
	if c.ExcludedSeeds == nil || !sort.SliceIsSorted(c.ExcludedSeeds, func(i, j int) bool { return c.ExcludedSeeds[i] < c.ExcludedSeeds[j] }) {
		return bad("excluded_seeds must be an explicit sorted list")
	}
	excluded := map[int64]bool{}
	for i, s := range c.ExcludedSeeds {
		if i > 0 && s == c.ExcludedSeeds[i-1] {
			return bad("excluded seed %d repeated", s)
		}
		excluded[s] = true
	}
	if len(c.ExcludedSeedRegistries) == 0 {
		return bad("excluded_seed_registries must pin the registries the exclusions were derived from")
	}
	for _, r := range c.ExcludedSeedRegistries {
		if r.Name == "" || !sha256HexRegexp.MatchString(r.SHA256) || r.TotalSeedCount < 1 || r.InDomainSeeds == nil {
			return bad("excluded seed registry %q is incomplete", r.Name)
		}
		for _, s := range r.InDomainSeeds {
			if !d.Contains(s) {
				return bad("registry %s lists %d as in-domain but it is not", r.Name, s)
			}
			if !excluded[s] {
				return bad("registry %s seed %d is in the seed domain but not excluded", r.Name, s)
			}
		}
	}

	return nil
}

func (c SelectorConfigV2) validateRegimesProfiles() error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", ErrInvalidSelectorConfigV2, fmt.Sprintf(format, args...))
	}
	seen := map[string]bool{}
	for _, r := range append(append([]string{}, c.Regimes.Eligible...), c.Regimes.Deferred...) {
		if !knownRegimes[r] || seen[r] {
			return bad("regime %q is unknown or classified twice", r)
		}
		seen[r] = true
	}
	if len(seen) != len(knownRegimes) || len(c.Regimes.Eligible) == 0 || c.Regimes.DeferredReason == "" {
		return bad("every one of the five regimes must be classified eligible or deferred, with the deferral reason")
	}
	seenP := map[string]bool{}
	all := append(append(append([]string{}, c.Profiles.Required...), c.Profiles.Optional...), c.Profiles.Deferred...)
	for _, p := range all {
		if seenP[p] {
			return bad("profile %q classified twice", p)
		}
		seenP[p] = true
	}
	if len(c.Profiles.Required) == 0 {
		return bad("no required profile")
	}
	for _, p := range append(append([]string{}, c.Profiles.Required...), c.Profiles.Optional...) {
		if !steadyProfiles[p] {
			return bad("profile %q is not a steady healthy profile and cannot be drawn", p)
		}
	}
	eligible := map[string]bool{}
	for _, r := range c.Regimes.Eligible {
		eligible[r] = true
	}
	for _, r := range c.Profiles.OptionalRegimes {
		if !eligible[r] {
			return bad("optional-profile regime %q is not an eligible regime", r)
		}
	}

	return nil
}

func (c SelectorConfigV2) validateBlocksSchedule() error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", ErrInvalidSelectorConfigV2, fmt.Sprintf(format, args...))
	}
	max := int64(c.Bounds.MaxEpisodes)
	kinds := []string{BlockKindPilot, BlockKindMain, BlockKindExtension}
	if len(c.Blocks) != len(kinds) {
		return bad("exactly three blocks (PILOT, MAIN, EXTENSION) are required, got %d", len(c.Blocks))
	}
	next := int64(1)
	blockOf := map[string]BlockV2{}
	for i, blk := range c.Blocks {
		if blk.Kind != kinds[i] || !blockNamePattern.MatchString(blk.Name) || blk.Requires == "" {
			return bad("block %d must be a named %s block with its precondition", i, kinds[i])
		}
		if blk.FirstGeneration != next || blk.LastGeneration < blk.FirstGeneration {
			return bad("block %s must start at G%d and be non-empty", blk.Name, next)
		}
		if blk.Kind != BlockKindExtension && !blk.HumanReviewGateAfter {
			return bad("block %s must end at a human review gate", blk.Name)
		}
		if _, dup := blockOf[blk.Name]; dup {
			return bad("block name %s repeated", blk.Name)
		}
		blockOf[blk.Name] = blk
		next = blk.LastGeneration + 1
	}
	if c.Blocks[1].LastGeneration != int64(c.Bounds.TargetEpisodes) {
		return bad("the MAIN block must end at TARGET_EPISODES (G%d), not G%d", c.Bounds.TargetEpisodes, c.Blocks[1].LastGeneration)
	}
	if c.Blocks[2].LastGeneration != max {
		return bad("the EXTENSION block must end at MAX_EPISODES (G%d), not G%d", max, c.Blocks[2].LastGeneration)
	}
	if int64(len(c.Schedule)) != max {
		return bad("schedule has %d cells, MAX_EPISODES is %d", len(c.Schedule), max)
	}
	eligible, required, optional, optRegime := map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, r := range c.Regimes.Eligible {
		eligible[r] = true
	}
	for _, p := range c.Profiles.Required {
		required[p] = true
	}
	for _, p := range c.Profiles.Optional {
		optional[p] = true
	}
	for _, r := range c.Profiles.OptionalRegimes {
		optRegime[r] = true
	}
	for i, cell := range c.Schedule {
		g := int64(i + 1)
		if cell.Generation != g {
			return bad("schedule entry %d is G%d: generations must be 1..%d in order with no gap", i, cell.Generation, max)
		}
		blk, ok := blockOf[cell.Block]
		if !ok || g < blk.FirstGeneration || g > blk.LastGeneration {
			return bad("G%d is labelled block %q but lies outside it", g, cell.Block)
		}
		if !eligible[cell.Regime] {
			return bad("G%d regime %q is not an eligible regime on this cohort", g, cell.Regime)
		}
		switch {
		case required[cell.LoadProfile]:
		case optional[cell.LoadProfile]:
			if !optRegime[cell.Regime] {
				return bad("G%d: optional profile %s is not allowed in regime %s", g, cell.LoadProfile, cell.Regime)
			}
		default:
			return bad("G%d profile %q is neither required nor optional (deferred or unknown)", g, cell.LoadProfile)
		}
	}

	return nil
}

func (p ControllerPolicyV2) validate(c SelectorConfigV2) error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: controller: %s", ErrInvalidSelectorConfigV2, fmt.Sprintf(format, args...))
	}
	if p.MaxEpisodeDurationSeconds <= 0 || p.CleanupGraceSeconds <= 0 || p.PollIntervalSeconds <= 0 {
		return bad("limits must be positive")
	}
	h := p.HostFloors
	if h.InotifyMode != InotifyModeExact || h.InotifyMaxUserInstances <= 0 || h.InotifyAuthority == "" {
		return bad("inotify floor must be an EXACT authority value with its source")
	}
	if !h.NoAutomaticRemediation {
		return bad("no_automatic_remediation must be true: the controller inspects, never repairs")
	}
	if h.PreflightDiskFreeGiBMin <= 0 || h.PreflightMemAvailableGiBMin <= 0 || h.ExecuteDiskFreeGiBMin <= 0 ||
		h.ExecuteMemAvailableGiBMin <= 0 || h.PreflightDiskUsedPctMax <= 0 || h.PreflightDiskUsedPctMax > 100 ||
		h.NodesReady != len(c.Cohort.Nodes) || h.InotifyMaxUserWatchesMin <= 0 {
		return bad("host floors are incomplete or inconsistent with the cohort")
	}
	t := p.TelemetryGates
	if t.MinCoveragePctInclude != factory.MinTelemetryCoveragePct {
		return bad("min_coverage_pct_include %v must equal the DQ constant %v", t.MinCoveragePctInclude, factory.MinTelemetryCoveragePct)
	}
	if t.MaxMissing != 0 || t.MaxCollectionFailed != 0 || t.MaxFailedFetchesInWindow != 0 {
		return bad("MISSING, COLLECTION_FAILED and failed fetches must be gated at 0")
	}
	if t.MinCoveragePctImmediateReview <= 0 || t.MinCoveragePctImmediateReview >= t.MinCoveragePctInclude || t.CounterResetSignalsReviewAt < 1 {
		return bad("telemetry gate thresholds are inconsistent")
	}
	r := p.ReviewThresholds
	if r.MaxConsecutiveReview < 0 || r.MaxReviewFraction <= 0 || r.MaxExcludeFraction <= 0 || r.MaxNotTrainableFraction <= 0 ||
		r.FractionEvaluationMinExecuted < 1 || r.SameReasonCampaignLimit < 1 || len(r.ContinuableReviewReasons) == 0 {
		return bad("review thresholds are incomplete")
	}
	a := p.Acceptance
	if a.CriteriaVersion == "" || a.GreenComplete.ExecutedMin < a.GreenWithReview.ExecutedMin ||
		a.GreenWithReview.ExecutedMin != c.Bounds.MinEpisodes || a.GreenComplete.IncludeRateMin < a.GreenWithReview.IncludeRateMin {
		return bad("acceptance levels are inconsistent (GREEN_WITH_REVIEW executed_min must be MIN_EPISODES)")
	}
	e := p.Extension
	if !e.RequiresAllPrimaryClosed || !e.RunsAllOrNone || e.RequiredCellIncludeMin < 1 || len(e.InfrastructureRules) == 0 {
		return bad("extension rule is incomplete")
	}

	return nil
}

// SealedCampaignsV2 lists the embedded v2 campaign IDs.
func SealedCampaignsV2() []string { return sortedKeys(boundedConfigFiles) }

// LoadSealedConfigV2 returns the embedded v2 authority of campaignID with
// its verified novelty corpus. Only embedded configurations exist.
func LoadSealedConfigV2(campaignID string) (SealedConfigV2, error) {
	if !identifierPattern.MatchString(campaignID) {
		return SealedConfigV2{}, fmt.Errorf("%w: campaign id %q", ErrInvalidSelectorConfigV2, campaignID)
	}
	file, ok := boundedConfigFiles[campaignID]
	if !ok {
		return SealedConfigV2{}, fmt.Errorf("%w: no sealed v2 config for campaign %q", ErrInvalidSelectorConfigV2, campaignID)
	}
	raw, err := sealedV2.ReadFile("configs-bounded/" + file)
	if err != nil {
		return SealedConfigV2{}, fmt.Errorf("%w: no sealed v2 config for campaign %q", ErrInvalidSelectorConfigV2, campaignID)
	}

	return DecodeSealedConfigV2(raw, campaignID, readNovelty)
}

// DecodeSealedConfigV2 strictly decodes and validates a v2 authority and
// loads its pinned novelty corpus through read. It is exported for tests
// that prove tampered authorities are refused.
func DecodeSealedConfigV2(raw []byte, campaignID string, read func(string) ([]byte, error)) (SealedConfigV2, error) {
	var c SelectorConfigV2
	if err := strictDecode(raw, &c); err != nil {
		return SealedConfigV2{}, fmt.Errorf("%w: %v", ErrInvalidSelectorConfigV2, err)
	}
	if c.CampaignID != campaignID {
		return SealedConfigV2{}, fmt.Errorf("%w: config names campaign %q, not %q", ErrInvalidSelectorConfigV2, c.CampaignID, campaignID)
	}
	if err := c.Validate(); err != nil {
		return SealedConfigV2{}, err
	}
	sum := sha256.Sum256(raw)
	out := SealedConfigV2{Config: c, Raw: append([]byte(nil), raw...), SHA256: hex.EncodeToString(sum[:])}

	refRaw, err := pinned(read, c.Novelty.ReferenceSetFile, c.Novelty.ReferenceSetSHA256)
	if err != nil {
		return SealedConfigV2{}, err
	}
	var ref struct {
		Schema string                      `json:"schema"`
		Source *factory.ReferenceSetSource `json:"source,omitempty"`
		Worlds []factory.CorpusWorld       `json:"worlds"`
	}
	if err := strictDecode(refRaw, &ref); err != nil || ref.Schema != factory.ReferenceSetSchema || len(ref.Worlds) != c.Novelty.ReferenceSetSize {
		return SealedConfigV2{}, fmt.Errorf("%w: reference set: schema %q, %d worlds (want %d): %v", ErrInvalidSelectorConfigV2, ref.Schema, len(ref.Worlds), c.Novelty.ReferenceSetSize, err)
	}
	out.Reference = ref.Worlds

	histRaw, err := pinned(read, c.Novelty.HistoricalWorldsFile, c.Novelty.HistoricalWorldsSHA256)
	if err != nil {
		return SealedConfigV2{}, err
	}
	if err := strictDecode(histRaw, &out.Historical); err != nil || out.Historical.Schema != HistoricalWorldsSchema ||
		len(out.Historical.Worlds) != c.Novelty.HistoricalWorldsCount {
		return SealedConfigV2{}, fmt.Errorf("%w: historical worlds: %v", ErrInvalidSelectorConfigV2, err)
	}
	for _, w := range out.Historical.Worlds {
		if !dqLikeID.MatchString(w.WorldID) || !knownRegimes[w.Regime] || !gitSHA40Pattern.MatchString(w.GeneratorSHA) ||
			w.Fingerprint.Version != factory.TopologyFingerprintVersion || !sha256HexRegexp.MatchString(w.Fingerprint.NormalizedTopologyFingerprint) ||
			!sha256HexRegexp.MatchString(w.Fingerprint.ExactTopologyFingerprint) || !sha256HexRegexp.MatchString(w.SidecarSHA256) {
			return SealedConfigV2{}, fmt.Errorf("%w: historical world %q is incomplete", ErrInvalidSelectorConfigV2, w.WorldID)
		}
	}

	return out, nil
}

var dqLikeID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

func pinned(read func(string) ([]byte, error), name, sha string) ([]byte, error) {
	raw, err := read(name)
	if err != nil {
		return nil, fmt.Errorf("%w: novelty file %s: %v", ErrInvalidSelectorConfigV2, name, err)
	}
	sum := sha256.Sum256(raw)
	if got := hex.EncodeToString(sum[:]); got != sha {
		return nil, fmt.Errorf("%w: novelty file %s sha256 %s, pinned %s", ErrInvalidSelectorConfigV2, name, got, sha)
	}

	return raw, nil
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

// CellFor is the sealed cell of generation g; a generation outside the
// schedule (0, or beyond MAX_EPISODES) has none and is refused.
func (c SelectorConfigV2) CellFor(g int64) (CellV2, error) {
	if g < 1 || g > int64(len(c.Schedule)) {
		return CellV2{}, fmt.Errorf("%w: campaign %s has no generation %d (1..%d)", ErrInvalidSelectorConfigV2, c.CampaignID, g, len(c.Schedule))
	}

	return c.Schedule[g-1], nil
}

// BlockFor is the authorization block containing generation g.
func (c SelectorConfigV2) BlockFor(g int64) (BlockV2, error) {
	for _, b := range c.Blocks {
		if g >= b.FirstGeneration && g <= b.LastGeneration {
			return b, nil
		}
	}

	return BlockV2{}, fmt.Errorf("%w: generation %d is in no block", ErrInvalidSelectorConfigV2, g)
}

// BlockNamed is the block called name.
func (c SelectorConfigV2) BlockNamed(name string) (BlockV2, bool) {
	for _, b := range c.Blocks {
		if b.Name == name {
			return b, true
		}
	}

	return BlockV2{}, false
}

// IsRequiredProfile reports whether p is a required profile.
func (c SelectorConfigV2) IsRequiredProfile(p string) bool {
	for _, r := range c.Profiles.Required {
		if r == p {
			return true
		}
	}

	return false
}
