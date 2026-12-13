package production

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/psekashyap/odys/arena/internal/factory"
)

// D9_MULTISEED_PILOT_V1 is a separate sealed authority (schema d9.v1). It
// reuses the D7 production selector algorithm unchanged, under its own
// selector domain string, campaign, seed domain and corpus, with a fixed
// six-slot single-epoch template and per-slot world-bound Gate-A (E2): the
// schedule seals worlds and targets; fault parameters are bound per slot by
// a fresh Gate-A on that world and target, never by a global sealed file.
const (
	PilotAuthoritySchema = "arena.factory.production-authority.d9.v1"
	PilotSelectorVersion = "arena.factory.production-selector.d9.v1"
	PilotCampaignID      = "D9_MULTISEED_PILOT_V1"
	PilotMaxSlots        = 6
	PilotMaxEpochs       = 1
	// PilotAuthorityRevision 2 moved the numeric time budget into an
	// explicitly unset SlotBudget (pending human pre-registration).
	PilotAuthorityRevision = 2
	// PilotAuthorityRevisionCasePartitioned 3 (B-AUTH-1) adds an explicit
	// case partition: the seed rule carries the case and draws from the
	// case's disjoint sub-domain, under PilotCaseSelectorVersion, so
	// independent case roots of one campaign never re-derive one seed. It
	// also binds the cohort strictly (UUID cluster, exact distinct node
	// names matching nodes_ready). Revision 2 is accepted unchanged.
	PilotAuthorityRevisionCasePartitioned = 3
	// PilotCaseSelectorVersion is the revision-3 selector domain string.
	PilotCaseSelectorVersion = PilotSelectorVersion + "-case-v1"
	// PilotMaxCases bounds a revision-3 case partition.
	PilotMaxCases = 64
	// PilotMinCaseSubDomain is the smallest case sub-domain (seeds): a
	// six-slot epoch draws at most 6*8*64 counters, far below it.
	PilotMinCaseSubDomain = 1000000
	// PilotQualification is every pilot family's qualification requirement.
	PilotQualification = "FRESH_WORLD_BOUND_GATE_A"
	// PilotTargetRung is the rung the static target rule is evaluated at.
	PilotTargetRung = "MOST_SEVERE_PREDECLARED_RUNG"
)

// PilotActuators are the nine authoritative actuators and their families
// (lineage map section 4, arena/internal/fault/actuator).
var PilotActuators = map[string]string{
	"F-POD-CRASH":                "POD_CRASH_RESTART",
	"F-SERVICE-LATENCY":          "LATENCY_DEGRADATION",
	"F-ERROR-RATE":               "SERVICE_ERROR",
	"F-PG-LOCK-CONTENTION":       "DB_LOCK_CONTENTION",
	"F-REDIS-LATENCY":            "REDIS_SLOW",
	"F-BAD-DEPLOY":               "BAD_DEPLOY",
	"F-KAFKA-CONSUMER-SLOWDOWN":  "KAFKA_CONSUMER_SLOWDOWN",
	"F-RABBIT-CONSUMER-SLOWDOWN": "RABBIT_CONSUMER_SLOWDOWN",
	"F-MINIO-LATENCY":            "MINIO_LATENCY",
}

// pilotAdmitted are the pilot-schedulable families (forensics section F):
// those with a static target rule in TargetFacts. A revision-2 authority
// admits exactly these; revision 3 admits by validated binding (nine-family admission,
// family_admission.go).
var pilotAdmitted = map[string]bool{"LATENCY_DEGRADATION": true, "REDIS_SLOW": true, "SERVICE_ERROR": true}

// PilotRequiredForbidden are the historical seed domains every D9 authority
// must forbid (each is checked for full coverage by the union of the
// authority's forbidden ranges).
var PilotRequiredForbidden = []SeedRange{
	{0, 100000, "Day 6 exclusion-registry seeds below the Day 6 domain"},
	{100000, 1000000, "D6_CONTINUOUS_CAMPAIGN_V1 domain"},
	{900000, 900100, "Factory-v4 five-regime qualification seeds"},
	{1000000, 7000000, "Day 6 exclusion-registry seeds and Factory-v4 canary seeds"},
	{2000000, 2000200, "Factory-v4 canary seeds (Repair1-4)"},
	{7000000, 8000000, "D7F4_QUALIFICATION_CAMPAIGN_V1 domain"},
	{8000000, 9000000, "D7F4_BOUNDED_16VCPU_CAMPAIGN_V1 domain (G1-G36)"},
	{91000000, 91002000, "Day 8 prohibited range (worlds 91000001/91000085/91000128/91001084 and diagnostics)"},
	{100000000, 1100000000, "D7F4_CONTINUOUS_PRODUCTION_V1 domain (E0001)"},
	{1900000000, 1900010000, "Day 8 R4 research domain"},
}

// PilotSlotSpec is one fixed slot of the pilot template.
type PilotSlotSpec struct {
	SlotIndex   int                 `json:"slot_index"`
	EpisodeMode factory.EpisodeMode `json:"episode_mode"`
	Regime      string              `json:"regime"`
	LoadProfile string              `json:"load_profile"`
	FaultFamily string              `json:"fault_family,omitempty"`
	// CompoundFamily (compound, revision 4 only) is member B's family
	// on the one compound CONTROLLED_FAULT slot; FaultFamily is member A's.
	CompoundFamily string `json:"compound_family,omitempty"`
}

// PilotEpoch is the fixed pilot template.
type PilotEpoch struct {
	MaxEpochs              int             `json:"max_epochs"`
	Size                   int             `json:"size"`
	HealthySlots           int             `json:"healthy_slots"`
	ControlledFaultSlots   int             `json:"controlled_fault_slots"`
	SeedsPerSlot           int             `json:"seeds_per_slot"`
	AllocationBasis        string          `json:"allocation_basis"`
	Slots                  []PilotSlotSpec `json:"slots"`
	GateALoadProfile       string          `json:"gate_a_load_profile"`
	TargetEligibilityRung  string          `json:"target_eligibility_rung"`
	TrainingStratification string          `json:"training_stratification"`
}

// ActuatorFamily maps one of the nine actuators to its family and its
// qualification requirement. Admitted families carry their schedule binding.
type ActuatorFamily struct {
	ActuatorID               string       `json:"actuator_id"`
	Family                   string       `json:"family"`
	Day8Status               string       `json:"day8_source_status"`
	PilotAdmitted            bool         `json:"pilot_admitted"`
	QualificationRequirement string       `json:"qualification_requirement"`
	QualificationBinding     []string     `json:"qualification_binding"`
	NotAdmittedReason        string       `json:"not_admitted_reason,omitempty"`
	Schedule                 *FaultFamily `json:"schedule_binding,omitempty"`
}

// CorpusFilePin pins one novelty corpus file.
type CorpusFilePin struct {
	File   string `json:"file"`
	SHA256 string `json:"sha256"`
	Schema string `json:"schema"`
	Source string `json:"source"`
	Count  int    `json:"count"`
}

// PilotNovelty is the pilot's extended novelty corpus.
type PilotNovelty struct {
	NearDuplicateThreshold float64         `json:"near_duplicate_threshold"`
	Corpus                 []CorpusFilePin `json:"corpus_files"`
	WorldBundleRule        bool            `json:"world_bundle_duplicate_rule"`
}

// HistoricalSeedSet pins one historical seed population by its extent; the
// authority proves [Min, Max] lies inside the forbidden ranges.
type HistoricalSeedSet struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
	Count  int    `json:"count"`
	Min    int64  `json:"min"`
	Max    int64  `json:"max"`
	Label  string `json:"label"`
}

// PilotRefusals pins the authorities and campaigns this one never runs under.
type PilotRefusals struct {
	CampaignIDs      []string `json:"campaign_ids"`
	AuthoritySHA256s []string `json:"authority_sha256s"`
}

// PilotBounds are the pilot's non-numeric run policy (enforced by the slot
// budget and the production controller).
// The numeric time budget lives in SlotBudget and is set only by a human
// pre-registration.
type PilotBounds struct {
	DiskFloorFreeGiB                float64 `json:"disk_floor_free_gib"`
	StopOnFirstGateANotQualified    bool    `json:"stop_on_first_gate_a_not_qualified"`
	SubstituteWorldOnRefusal        bool    `json:"substitute_world_on_refusal"`
	OffVMBackupVerifiedPrecondition bool    `json:"off_vm_backup_verified_precondition"`
}

// Slot-budget statuses. This package never chooses the numbers: an authority either
// leaves every value unset (null) pending the human pre-registration, or
// carries all four with the digest of that human pre-registration record.
const (
	SlotBudgetUnset         = "UNSET_PENDING_HUMAN_PREREGISTRATION"
	SlotBudgetPreregistered = "HUMAN_PREREGISTERED"
)

// SlotBudget mirrors slotbudget.Budget (GateAMax, SlotMax, InterSlotMax,
// EpochMax), in seconds. Nil means unset; a zero is never "unset".
type SlotBudget struct {
	Status                string `json:"status"`
	GateAMaxSeconds       *int64 `json:"gate_a_max_seconds"`
	SlotMaxSeconds        *int64 `json:"slot_max_seconds"`
	InterSlotMaxSeconds   *int64 `json:"inter_slot_max_seconds"`
	EpochMaxSeconds       *int64 `json:"epoch_max_seconds"`
	PreregistrationSHA256 string `json:"human_preregistration_sha256,omitempty"`
	PendingDecision       string `json:"pending_decision,omitempty"`
}

// Set reports whether the budget carries human pre-registered values.
func (b SlotBudget) Set() bool { return b.Status == SlotBudgetPreregistered }

func (b SlotBudget) validate() error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: d9 pilot: slot budget: %s", ErrInvalidAuthority, fmt.Sprintf(format, args...))
	}
	vals := []*int64{b.GateAMaxSeconds, b.SlotMaxSeconds, b.InterSlotMaxSeconds, b.EpochMaxSeconds}
	switch b.Status {
	case SlotBudgetUnset:
		for _, v := range vals {
			if v != nil {
				return bad("status %s carries a value; values are set only by the human pre-registration", b.Status)
			}
		}
		if b.PreregistrationSHA256 != "" || strings.TrimSpace(b.PendingDecision) == "" {
			return bad("an unset budget names its pending decision and no pre-registration digest")
		}
	case SlotBudgetPreregistered:
		for _, v := range vals {
			if v == nil || *v < 1 {
				return bad("a pre-registered budget sets all four values > 0")
			}
		}
		if !sha256Pattern.MatchString(b.PreregistrationSHA256) {
			return bad("a pre-registered budget pins its human pre-registration record sha256")
		}
		// Structural consistency only (no threshold is chosen here).
		if *b.SlotMaxSeconds < *b.GateAMaxSeconds || *b.EpochMaxSeconds < *b.SlotMaxSeconds {
			return bad("slot max must cover gate-A max and epoch max must cover slot max")
		}
	default:
		return bad("status %q", b.Status)
	}

	return nil
}

// CasePartition is a revision-3 pilot authority's case: case CaseIndex of
// CaseCount cases of one campaign, named CaseID (a lowercase slug). The
// campaign seed domain is split into CaseCount equal contiguous
// sub-domains; this case draws from sub-domain CaseIndex only.
type CasePartition struct {
	CaseID    string `json:"case_id"`
	CaseIndex int    `json:"case_index"`
	CaseCount int    `json:"case_count"`
}

// SubDomain is the case's sub-domain of d: [d.start + index*q, d.start +
// (index+1)*q) with q = d.size / count. An invalid partition has size 0.
func (p CasePartition) SubDomain(d SeedDomain) SeedDomain {
	if p.CaseCount < 1 || p.CaseIndex < 0 || p.CaseIndex >= p.CaseCount || d.Size < int64(p.CaseCount) {
		return SeedDomain{Start: d.Start, Size: 0, Basis: "invalid case partition"}
	}
	q := d.Size / int64(p.CaseCount)

	return SeedDomain{Start: d.Start + int64(p.CaseIndex)*q, Size: q,
		Basis: fmt.Sprintf("case %s: sub-domain %d of %d of [%d,%d)", p.CaseID, p.CaseIndex, p.CaseCount, d.Start, d.Start+d.Size)}
}

var (
	caseIDPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	uuidPattern   = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	nodePattern   = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?(\.[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?)*$`)
)

// PilotAuthority is the sealed D9 pilot authority.
type PilotAuthority struct {
	Schema              string              `json:"schema"`
	SelectorVersion     string              `json:"selector_version"`
	Program             string              `json:"program"`
	CampaignID          string              `json:"campaign_id"`
	AuthorityRevision   int                 `json:"authority_revision"`
	Classification      string              `json:"classification"`
	DistributionClaim   string              `json:"distribution_claim"`
	Contracts           Contracts           `json:"contracts"`
	Cohort              Cohort              `json:"cohort"`
	Deployment          Deployment          `json:"deployment"`
	SeedDomain          SeedDomain          `json:"seed_domain"`
	ForbiddenSeedRanges []SeedRange         `json:"forbidden_seed_ranges"`
	ExcludedSeeds       []int64             `json:"excluded_seeds"`
	HistoricalSeedSets  []HistoricalSeedSet `json:"historical_seed_sets"`
	Execution           Execution           `json:"execution"`
	Epoch               PilotEpoch          `json:"epoch"`
	Actuators           []ActuatorFamily    `json:"actuator_families"`
	Novelty             PilotNovelty        `json:"novelty"`
	Refusals            PilotRefusals       `json:"historical_authority_refusals"`
	InheritsGateA       bool                `json:"inherits_gate_a_qualifications"`
	Bounds              PilotBounds         `json:"pilot_bounds"`
	SlotBudget          SlotBudget          `json:"slot_budget"`
	Supersedes          []string            `json:"supersedes_proposal_sha256s"`
	Controller          ControllerPolicy    `json:"controller"`
	// CasePartition is required by revision 3 and absent in revision 2.
	CasePartition *CasePartition `json:"case_partition,omitempty"`
	// Compound is required by revision 4 (compound) and absent below it.
	Compound *CompoundContract `json:"compound,omitempty"`
}

// PilotSealed is the decoded pilot authority, its bytes, SHA-256 and corpus.
type PilotSealed struct {
	Authority PilotAuthority
	Raw       []byte
	SHA256    string
	Base      []CorpusMember
}

// PilotConfigFile is the embedded pilot authority file name.
const PilotConfigFile = "configs/multiseed-pilot.json"

// LoadPilot returns the embedded sealed pilot authority.
func LoadPilot() (PilotSealed, error) {
	raw, err := sealedFS.ReadFile(PilotConfigFile)
	if err != nil {
		return PilotSealed{}, fmt.Errorf("%w: %v", ErrInvalidAuthority, err)
	}

	return DecodePilot(raw, EmbeddedNovelty)
}

// DecodePilot strictly decodes and validates a pilot authority and loads its
// pinned corpus through read.
func DecodePilot(raw []byte, read func(string) ([]byte, error)) (PilotSealed, error) {
	var a PilotAuthority
	if err := strictDecode(raw, &a); err != nil {
		return PilotSealed{}, fmt.Errorf("%w: %v", ErrInvalidAuthority, err)
	}
	if err := a.Validate(); err != nil {
		return PilotSealed{}, err
	}
	var base []CorpusMember
	for _, p := range a.Novelty.Corpus {
		b, err := pinned(read, p.File, p.SHA256)
		if err != nil {
			return PilotSealed{}, err
		}
		var ms []CorpusMember
		if p.Schema == factory.ReferenceSetSchema {
			ms, err = decodeReferenceSet(b, p.Count)
		} else {
			ms, err = decodeWorldsFile(b, p.File, p.Schema, p.Source, p.Count)
		}
		if err != nil {
			return PilotSealed{}, err
		}
		base = append(base, ms...)
	}
	base, err := finishCorpus(base)
	if err != nil {
		return PilotSealed{}, err
	}

	return PilotSealed{Authority: a, Raw: append([]byte(nil), raw...), SHA256: sha256Hex(raw), Base: base}, nil
}

// Family returns the admitted schedule binding of family f.
func (a PilotAuthority) Family(f string) (FaultFamily, bool) {
	for _, x := range a.Actuators {
		if x.PilotAdmitted && x.Schedule != nil && x.Family == f {
			return *x.Schedule, true
		}
	}

	return FaultFamily{}, false
}

// JudgeAuthority is the D7-shaped view WorldJudge and EpisodeSpec read
// (contracts and deployment only).
func (a PilotAuthority) JudgeAuthority() Authority {
	return Authority{Contracts: a.Contracts, Deployment: a.Deployment, Cohort: a.Cohort, CampaignID: a.CampaignID, Program: a.Program}
}

func (a PilotAuthority) keys() selectorKeys {
	if a.AuthorityRevision >= PilotAuthorityRevisionCasePartitioned {
		var p *CasePartition
		if a.CasePartition != nil {
			x := *a.CasePartition
			p = &x
		}

		return selectorKeys{version: PilotCaseSelectorVersion, campaign: a.CampaignID, domain: a.SeedDomain, part: p}
	}

	return selectorKeys{version: PilotSelectorVersion, campaign: a.CampaignID, domain: a.SeedDomain}
}

// Selector is the selector version the authority's seeds, draw keys,
// targets and episode identities are derived under (PilotSelectorVersion
// for revision 2, PilotCaseSelectorVersion for revision 3).
func (a PilotAuthority) Selector() string { return a.keys().version }

// CaseSeedDomain is the domain every seed of this authority falls in: the
// whole seed domain (revision 2) or the case's sub-domain (revision 3).
func (a PilotAuthority) CaseSeedDomain() SeedDomain {
	if k := a.keys(); k.part != nil {
		return k.part.SubDomain(a.SeedDomain)
	}

	return a.SeedDomain
}

// coveredBy reports whether [start, end) is inside the union of ranges.
func coveredBy(start, end int64, ranges []SeedRange) bool {
	rs := append([]SeedRange(nil), ranges...)
	sort.Slice(rs, func(i, j int) bool { return rs[i].Start < rs[j].Start })
	cur := start
	for _, r := range rs {
		if r.Start > cur {
			break
		}
		if r.End > cur {
			cur = r.End
		}
		if cur >= end {
			return true
		}
	}

	return cur >= end
}

// Validate checks every invariant of the pilot authority.
func (a PilotAuthority) Validate() error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: d9 pilot: %s", ErrInvalidAuthority, fmt.Sprintf(format, args...))
	}
	rev2 := a.AuthorityRevision == PilotAuthorityRevision && a.SelectorVersion == PilotSelectorVersion && a.CasePartition == nil && a.Compound == nil
	rev3 := a.AuthorityRevision == PilotAuthorityRevisionCasePartitioned && a.SelectorVersion == PilotCaseSelectorVersion && a.CasePartition != nil && a.Compound == nil
	// Compound: revision 4 is revision 3 (same selector, case
	// partition) plus its compound block.
	rev4 := a.AuthorityRevision == PilotAuthorityRevisionCompound && a.SelectorVersion == PilotCaseSelectorVersion && a.CasePartition != nil && a.Compound != nil
	// V2 WP1: revision 5 is revision 3 plus an E3 independent compound block.
	rev5 := a.AuthorityRevision == PilotAuthorityRevisionIndependentCompound && a.SelectorVersion == PilotCaseSelectorVersion && a.CasePartition != nil && a.Compound != nil
	if a.Schema != PilotAuthoritySchema || a.CampaignID != PilotCampaignID || (!rev2 && !rev3 && !rev4 && !rev5) {
		return bad("schema %q / selector %q / campaign %q / revision %d / case partition %t / compound %t", a.Schema, a.SelectorVersion, a.CampaignID, a.AuthorityRevision, a.CasePartition != nil, a.Compound != nil)
	}
	for _, f := range []struct{ name, v string }{{"program", a.Program}, {"classification", a.Classification}, {"distribution_claim", a.DistributionClaim},
		{"cohort", a.Cohort.ID}, {"kube_context", a.Cohort.KubeContext}, {"profile_name", a.Deployment.ProfileName}} {
		if !identifierPattern.MatchString(f.v) {
			return bad("%s %q", f.name, f.v)
		}
	}
	// Contracts, cohort, deployment, execution and controller are the D7
	// production's, validated by the same rules.
	d7 := Authority{Contracts: a.Contracts, Cohort: a.Cohort, Deployment: a.Deployment, Execution: a.Execution, Controller: a.Controller}
	if err := d7.validateContracts(); err != nil {
		return err
	}
	e := a.Execution
	if e.MaxConcurrentWorlds != 1 || e.AutomaticRetry || e.BoundedByGenerationCount {
		return bad("execution must be one world, no automatic retry, not bounded by a generation count")
	}
	if err := d7.validateController(); err != nil {
		return err
	}
	if err := a.validateSeeds(); err != nil {
		return err
	}
	if rev3 || rev4 || rev5 {
		if err := a.validateRevision3(); err != nil {
			return err
		}
	}
	if err := a.validateEpoch(); err != nil {
		return err
	}
	if err := a.validateActuators(); err != nil {
		return err
	}
	if rev4 {
		if err := a.validateCompound(); err != nil {
			return err
		}
	}
	if rev5 {
		if err := a.validateIndependentCompound(); err != nil {
			return err
		}
	}
	n := a.Novelty
	if n.NearDuplicateThreshold != factory.NearDuplicateThreshold || !n.WorldBundleRule {
		return bad("novelty threshold %v (must be %v) / world bundle rule %t", n.NearDuplicateThreshold, factory.NearDuplicateThreshold, n.WorldBundleRule)
	}
	sources := map[string]bool{}
	for _, p := range n.Corpus {
		if p.File == "" || !sha256Pattern.MatchString(p.SHA256) || p.Count < 1 || p.Schema == "" || p.Source == "" {
			return bad("corpus pin %+v", p)
		}
		sources[p.Source] = true
	}
	for _, need := range []string{SourceReference, SourceHistorical, SourceCorpus, SourceD7E0001, SourceDay8} {
		if !sources[need] {
			return bad("novelty corpus lacks %s", need)
		}
	}
	need := map[string]bool{CampaignID: true, "D7F4_BOUNDED_16VCPU_CAMPAIGN_V1": true, "D7F4_QUALIFICATION_CAMPAIGN_V1": true, "D6_CONTINUOUS_CAMPAIGN_V1": true}
	for _, id := range a.Refusals.CampaignIDs {
		if id == PilotCampaignID {
			return bad("the pilot refuses itself")
		}
		delete(need, id)
	}
	if len(need) != 0 || len(a.Refusals.AuthoritySHA256s) == 0 {
		return bad("historical refusals must name every earlier campaign (missing %v) and authority", need)
	}
	for _, h := range a.Refusals.AuthoritySHA256s {
		if !sha256Pattern.MatchString(h) {
			return bad("refused authority %q", h)
		}
	}
	if a.InheritsGateA {
		return bad("the pilot never inherits a Gate-A qualification")
	}
	b := a.Bounds
	if b.DiskFloorFreeGiB < a.Controller.Disk.PauseAtBoundaryFreeGiB || !b.StopOnFirstGateANotQualified || b.SubstituteWorldOnRefusal || !b.OffVMBackupVerifiedPrecondition {
		return bad("pilot bounds %+v", b)
	}
	if err := a.SlotBudget.validate(); err != nil {
		return err
	}
	for _, h := range a.Supersedes {
		if !sha256Pattern.MatchString(h) {
			return bad("superseded proposal %q", h)
		}
	}
	if a.AuthorityRevision > 1 && len(a.Supersedes) == 0 {
		return bad("revision %d must name the proposals it supersedes", a.AuthorityRevision)
	}

	return nil
}

func (a PilotAuthority) validateSeeds() error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: d9 pilot: %s", ErrInvalidAuthority, fmt.Sprintf(format, args...))
	}
	d := a.SeedDomain
	if d.Start < 1 || d.Size < 1 || d.Start+d.Size > 1<<31-1 || d.Basis == "" {
		return bad("seed domain must be a positive range below 2^31-1 with its basis")
	}
	for _, r := range a.ForbiddenSeedRanges {
		if r.End <= r.Start || r.Start < 0 || r.Basis == "" {
			return bad("forbidden range [%d,%d) needs extent and basis", r.Start, r.End)
		}
		if r.Start < d.Start+d.Size && d.Start < r.End {
			return bad("seed domain overlaps forbidden range [%d,%d) (%s)", r.Start, r.End, r.Basis)
		}
	}
	for _, r := range PilotRequiredForbidden {
		if !coveredBy(r.Start, r.End, a.ForbiddenSeedRanges) {
			return bad("historical domain [%d,%d) (%s) is not forbidden", r.Start, r.End, r.Basis)
		}
	}
	if a.ExcludedSeeds == nil || !sort.SliceIsSorted(a.ExcludedSeeds, func(i, j int) bool { return a.ExcludedSeeds[i] < a.ExcludedSeeds[j] }) {
		return bad("excluded_seeds must be an explicit sorted list")
	}
	if len(a.HistoricalSeedSets) == 0 {
		return bad("historical seed sets must be pinned")
	}
	for _, h := range a.HistoricalSeedSets {
		if h.Name == "" || !sha256Pattern.MatchString(h.SHA256) || h.Count < 1 || h.Max < h.Min || h.Label == "" {
			return bad("historical seed set %q incomplete", h.Name)
		}
		if !coveredBy(h.Min, h.Max+1, a.ForbiddenSeedRanges) {
			return bad("historical seed set %s extent [%d,%d] is not forbidden", h.Name, h.Min, h.Max)
		}
	}

	return nil
}

// validateRevision3 checks the case partition and the strict cohort
// binding of a revision-3 authority.
func (a PilotAuthority) validateRevision3() error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: d9 pilot revision 3: %s", ErrInvalidAuthority, fmt.Sprintf(format, args...))
	}
	p := *a.CasePartition
	if !caseIDPattern.MatchString(p.CaseID) {
		return bad("case_id %q is not a lowercase slug", p.CaseID)
	}
	if p.CaseCount < 1 || p.CaseCount > PilotMaxCases || p.CaseIndex < 0 || p.CaseIndex >= p.CaseCount {
		return bad("case %d of %d (1 <= case_count <= %d, 0 <= case_index < case_count)", p.CaseIndex, p.CaseCount, PilotMaxCases)
	}
	if a.SeedDomain.Size%int64(p.CaseCount) != 0 || a.SeedDomain.Size/int64(p.CaseCount) < PilotMinCaseSubDomain {
		return bad("seed domain size %d is not split into %d equal sub-domains of at least %d seeds", a.SeedDomain.Size, p.CaseCount, PilotMinCaseSubDomain)
	}
	c := a.Cohort
	if !uuidPattern.MatchString(c.KubeSystemUID) {
		return bad("cohort kube_system_uid %q is not a lowercase UUID", c.KubeSystemUID)
	}
	if len(c.Nodes) != a.Controller.NodesReady {
		return bad("cohort names %d nodes, controller nodes_ready is %d", len(c.Nodes), a.Controller.NodesReady)
	}
	kind := strings.TrimPrefix(c.KubeContext, "kind-")
	seen := map[string]bool{}
	for _, n := range c.Nodes {
		if len(n) > 253 || !nodePattern.MatchString(n) || seen[n] {
			return bad("cohort node %q (exact, distinct DNS-1123 names)", n)
		}
		// A kind context kind-<cluster> names nodes <cluster>-*: a half
		// re-bound cohort (new context, old nodes) is refused.
		if kind != c.KubeContext && !strings.HasPrefix(n, kind+"-") {
			return bad("cohort node %q is not a node of kind cluster %q (kube_context %s)", n, kind, c.KubeContext)
		}
		seen[n] = true
	}

	return nil
}

func (a PilotAuthority) validateEpoch() error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: d9 pilot: %s", ErrInvalidAuthority, fmt.Sprintf(format, args...))
	}
	p := a.Epoch
	if p.MaxEpochs != PilotMaxEpochs || p.Size < 1 || p.Size > PilotMaxSlots || p.Size != len(p.Slots) || p.HealthySlots+p.ControlledFaultSlots != p.Size {
		return bad("epoch: %d epochs, size %d, %d slots, %d+%d", p.MaxEpochs, p.Size, len(p.Slots), p.HealthySlots, p.ControlledFaultSlots)
	}
	if p.SeedsPerSlot < 1 || p.SeedsPerSlot > 64 || p.AllocationBasis == "" || p.TrainingStratification != TrainingStratification {
		return bad("seeds per slot %d / allocation basis / training stratification", p.SeedsPerSlot)
	}
	if p.GateALoadProfile != "HEALTHY_NORMAL" || p.TargetEligibilityRung != PilotTargetRung {
		return bad("gate-A load profile %q / target rung %q", p.GateALoadProfile, p.TargetEligibilityRung)
	}
	h, f := 0, 0
	fams := map[string]bool{}
	for i, s := range p.Slots {
		// compound_family exists only on revision 4's compound slot
		// (validateCompound pins it there).
		if s.CompoundFamily != "" && ((a.AuthorityRevision != PilotAuthorityRevisionCompound && a.AuthorityRevision != PilotAuthorityRevisionIndependentCompound) ||
			s.EpisodeMode != factory.EpisodeModeControlledFault) {
			return bad("slot %d names compound_family %q outside a revision-4/5 compound slot", i, s.CompoundFamily)
		}
		if s.SlotIndex != i || (s.Regime != "small_sparse" && s.Regime != "small_dense") || !healthyProfiles[s.LoadProfile] {
			return bad("slot %d %+v (pilot regimes are small_sparse/small_dense)", i, s)
		}
		switch s.EpisodeMode {
		case factory.EpisodeModeHealthy:
			if s.FaultFamily != "" {
				return bad("healthy slot %d names family %q", i, s.FaultFamily)
			}
			h++
		case factory.EpisodeModeControlledFault:
			if _, ok := a.Family(s.FaultFamily); !ok || fams[s.FaultFamily] {
				return bad("fault slot %d family %q is not a distinct admitted family", i, s.FaultFamily)
			}
			fams[s.FaultFamily] = true
			f++
		default:
			return bad("slot %d mode %q", i, s.EpisodeMode)
		}
	}
	if h != p.HealthySlots || f != p.ControlledFaultSlots {
		return bad("template holds %d healthy / %d fault slots", h, f)
	}

	return nil
}

func (a PilotAuthority) validateActuators() error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: d9 pilot: %s", ErrInvalidAuthority, fmt.Sprintf(format, args...))
	}
	if len(a.Actuators) != len(PilotActuators) {
		return bad("%d actuator families; the authoritative set has %d", len(a.Actuators), len(PilotActuators))
	}
	// Revision 4 (compound) admits by validated binding as revision 3;
	// validateCompound then pins exactly its two members.
	rev3 := (a.AuthorityRevision == PilotAuthorityRevisionCasePartitioned || a.AuthorityRevision == PilotAuthorityRevisionCompound ||
		a.AuthorityRevision == PilotAuthorityRevisionIndependentCompound) &&
		a.SelectorVersion == PilotCaseSelectorVersion && a.CasePartition != nil
	admitted := 0
	seen := map[string]bool{}
	for _, x := range a.Actuators {
		fam, ok := PilotActuators[x.ActuatorID]
		if !ok || fam != x.Family || seen[x.ActuatorID] {
			return bad("actuator %q family %q", x.ActuatorID, x.Family)
		}
		seen[x.ActuatorID] = true
		if x.QualificationRequirement != PilotQualification || x.Day8Status == "" {
			return bad("actuator %s qualification %q", x.ActuatorID, x.QualificationRequirement)
		}
		for _, k := range []string{"build_sha256", "revision", "vcs_modified_false", "kube_context", "cluster_uid", "world_bundle_sha256", "actuator_id", "family", "target", "params"} {
			found := false
			for _, b := range x.QualificationBinding {
				found = found || b == k
			}
			if !found {
				return bad("actuator %s qualification binding lacks %s", x.ActuatorID, k)
			}
		}
		// Revision 2 admits exactly pilotAdmitted. Revision 3 (nine-family admission) may
		// admit any family whose binding validates below; the admission
		// itself is the signed authority's.
		if !rev3 && x.PilotAdmitted != pilotAdmitted[x.Family] {
			return bad("actuator %s admitted=%t; the pilot admits exactly %v", x.ActuatorID, x.PilotAdmitted, keysOf(pilotAdmitted))
		}
		if !x.PilotAdmitted {
			if x.Schedule != nil || strings.TrimSpace(x.NotAdmittedReason) == "" {
				return bad("non-admitted actuator %s carries a schedule binding or no reason", x.ActuatorID)
			}

			continue
		}
		admitted++
		s := x.Schedule
		if nf, isNF := wave1NF[x.Family]; rev3 && isNF {
			if s == nil || s.Family != x.Family || s.ActuatorID != x.ActuatorID || s.Wave != 1 {
				return bad("admitted actuator %s schedule binding", x.ActuatorID)
			}
			if err := validateNFBinding(*s, nf); err != nil {
				return err
			}

			continue
		}
		w, ok := wave1[x.Family]
		if s == nil || !ok || s.Family != x.Family || s.ActuatorID != x.ActuatorID || s.Wave != 1 {
			return bad("admitted actuator %s schedule binding", x.ActuatorID)
		}
		if err := validateFamilyBinding(*s, w.actuator, w.kind, a.Contracts.FaultActiveSeconds); err != nil {
			return err
		}
	}
	if rev3 && admitted == 0 {
		return bad("revision 3 admits no actuator family")
	}

	return nil
}

func keysOf(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)

	return out
}

// Novelty corpus sources added by the pilot.
const (
	SourceD7E0001 = "D7_PRODUCTION_E0001_SCHEDULE"
	SourceDay8    = "DAY8_PACKAGE_WORLDS"
)

// EmbeddedNovelty reads the embedded novelty corpus file a sealed authority
// names (see noveltyFiles; also for decoding a pilot authority file from a
// path with DecodePilot).
func EmbeddedNovelty(name string) ([]byte, error) {
	file, ok := noveltyFiles[name]
	if !ok {
		return nil, fmt.Errorf("production: no embedded novelty file %q", name)
	}

	return sealedFS.ReadFile("novelty/" + file)
}
