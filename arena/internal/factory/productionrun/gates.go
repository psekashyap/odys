package productionrun

import (
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/psekashyap/odys/arena/internal/dataset"
	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/campaign"
	"github.com/psekashyap/odys/arena/internal/factory/campaignrun"
	"github.com/psekashyap/odys/arena/internal/factory/canary"
	"github.com/psekashyap/odys/arena/internal/factory/experimenttruth"
	"github.com/psekashyap/odys/arena/internal/factory/production"
)

// RowMetrics are the telemetry/novelty facts kept per slot (from the
// verified sidecar).
type RowMetrics struct {
	LoadProfileQualified string   `json:"load_profile_qualified"`
	CPUState             string   `json:"cpu_state"`
	MemoryState          string   `json:"memory_state"`
	Expected             int      `json:"telemetry_expected"`
	Missing              int      `json:"telemetry_missing"`
	CollectionFailed     int      `json:"telemetry_collection_failed"`
	MinCoveragePct       *float64 `json:"min_coverage_pct"`
	NoveltyScore         *float64 `json:"novelty_score"`
}

// hostShim expresses the production authority's cohort and host floors in
// the qualified campaign controller's terms, so the unchanged
// campaignrun.EvaluateObservation (worlds, controllers, frozen datasets,
// source/binary authority, protected roots, cohort, nodes, memory, inotify,
// Prometheus, runtime image) judges every production observation. Disk is
// governed by the production floors (DiskVerdict), not by the shim.
func hostShim(a production.Authority) campaign.SelectorConfigV2 {
	c := a.Controller
	return campaign.SelectorConfigV2{
		Cohort: campaign.CohortV2{ID: a.Cohort.ID, KubeContext: a.Cohort.KubeContext, KubeSystemUID: a.Cohort.KubeSystemUID, Nodes: a.Cohort.Nodes,
			HostCPUs: a.Cohort.HostCPUs, HostMemTotalGiBMin: a.Cohort.HostMemTotalGiBMin, WorldNamespacePattern: a.Cohort.WorldNamespacePattern},
		Controller: campaign.ControllerPolicyV2{HostFloors: campaign.HostFloorsV2{
			PreflightDiskFreeGiBMin: 0, PreflightDiskUsedPctMax: 100, ExecuteDiskFreeGiBMin: 0,
			PreflightMemAvailableGiBMin: c.Memory.PreflightAvailableGiBMin, ExecuteMemAvailableGiBMin: c.Memory.ExecuteAvailableGiBMin,
			InotifyMaxUserInstances: c.InotifyMaxUserInstances, InotifyMode: campaign.InotifyModeExact,
			InotifyAuthority:         "D6-LOG-01 scripts/day6/kind-inotify-authority.sh (AUTHORITY=1024); applied only by a human",
			InotifyMaxUserWatchesMin: c.InotifyMaxUserWatchesMin, NodesReady: c.NodesReady, RuntimeImageOnEveryNode: true, NoAutomaticRemediation: true,
		}},
	}
}

// EvaluateObservation applies the qualified observation rules and maps
// them onto production rule IDs.
func EvaluateObservation(a production.Authority, auth canary.Authority, lim canary.Limits, o campaignrun.Observation, initRoots map[string]string, seq int64, floors string) []Stop {
	var out []Stop
	for _, s := range campaignrun.EvaluateObservation(hostShim(a), auth, lim, o, initRoots, seq, floors) {
		id := RuleID(s.Rule)
		if !Known(id) {
			id = "H24"
		}
		out = append(out, NewStop(id, seq, s.Phase, "%s", s.Detail))
	}

	return out
}

var stateRank = map[factory.SignalState]int{
	factory.SignalObservedValue: 0, factory.SignalObservedZero: 1, factory.SignalNotApplicable: 2,
	factory.SignalMissing: 3, factory.SignalCollectionFailed: 4,
}

// rank orders signal states; an unknown state ranks worst (A4 spec 2.2.5),
// so it is never recorded as better than MISSING.
func rank(s factory.SignalState) int {
	if r, ok := stateRank[s]; ok {
		return r
	}

	return 5
}

func worse(a, b factory.SignalState) factory.SignalState {
	if a == "" || rank(b) > rank(a) {
		return b
	}

	return a
}

// finite reports a finite float.
func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

var hex64 = regexp.MustCompile(`^[0-9a-f]{64}$`)

// DQInput is everything EvaluateDQ reads about one finished slot.
type DQInput struct {
	Sequence          int64
	Slot              production.Slot
	Sealed            production.Sealed
	Runtime           production.Runtime
	QualificationMode factory.QualificationMode
	Sidecar           factory.DQSidecar
	ManifestSHA256    string
	Disposition       string
	// RequireReferenceSet (D9, Z12): novelty must have been measured
	// against a non-empty pinned reference set.
	RequireReferenceSet bool
}

// EvaluateDQ verifies one slot's sidecar against the manifest, the sealed
// slot and the sealed telemetry gates. It never changes the verdict.
func EvaluateDQ(in DQInput) (RowMetrics, []Stop) {
	var stops []Stop
	add := func(id RuleID, format string, args ...any) {
		stops = append(stops, NewStop(id, in.Sequence, "DQ", format, args...))
	}
	s, sl, a := in.Sidecar, in.Slot, in.Sealed.Authority
	m := RowMetrics{}
	if s.Schema != factory.DQSidecarSchema || s.DatasetQualityContract != factory.DatasetQualityContract ||
		s.GenerationConfigVersion != factory.GenerationConfigVersion || s.TelemetryCompleteness == nil ||
		s.TelemetryCompleteness.Schema != factory.TelemetryCompletenessSchema || s.Provenance == nil ||
		s.Provenance.Schema != factory.ProvenanceSchema || s.TelemetrySummary == nil {
		add("H20", "sidecar %q contract %q generation %q", s.Schema, s.DatasetQualityContract, s.GenerationConfigVersion)

		return m, stops
	}
	// A4 spec 2.5.1: two missing digests never "match".
	if !hex64.MatchString(in.ManifestSHA256) || !hex64.MatchString(s.ScientificManifestSHA256) {
		add("H13", "manifest digest missing or malformed: manifest %q, sidecar %q", in.ManifestSHA256, s.ScientificManifestSHA256)
	}
	// A4 spec 6.1 (A7-F6): an absent load or topology record is a broken
	// sidecar, never a pass and never a skipped gate.
	if s.LoadProfile == nil {
		add("H20", "load_profile record absent")
	}
	if s.Topology == nil {
		add("H34", "topology record absent: novelty unverifiable")
	}
	if rs := s.TopologyReferenceSet; in.RequireReferenceSet && (rs == nil || rs.Mode == factory.ReferenceSetEmpty || rs.Size == 0) {
		add("H34", "novelty measured against an empty reference set (vacuous, Z12)")
	}
	if s.EpisodeID != sl.EpisodeID || s.ScientificManifestSHA256 != in.ManifestSHA256 {
		add("H13", "sidecar episode %s manifest %s; slot %s manifest %s", s.EpisodeID, s.ScientificManifestSHA256, sl.EpisodeID, in.ManifestSHA256)
	}
	if string(s.ScientificVerdict) != in.Disposition {
		add("H16", "sidecar verdict %s, manifest %s", s.ScientificVerdict, in.Disposition)
	}
	p := s.Provenance
	gen := int64(-1)
	if p.CampaignGeneration != nil {
		gen = *p.CampaignGeneration
	} else {
		add("H03", "provenance has no campaign generation")
	}
	if p.RuntimeCohortID != a.Cohort.ID {
		add("H21", "provenance cohort %q, sealed %q", p.RuntimeCohortID, a.Cohort.ID)
	}
	if p.Program != a.Program || p.CampaignOrigin != a.CampaignID || gen != in.Sequence || p.SelectionMode != factory.SelectionCampaignSampling ||
		p.QualificationMode != in.QualificationMode || p.GeneratorSHA != in.Runtime.GeneratorSHA ||
		p.GeneratorConfigVersion != a.Contracts.GenerationConfigVersion || p.WorldSchemaVersion != a.Contracts.WorldSchemaVersion ||
		p.CampaignAuthoritySHA256 != in.Sealed.SHA256 {
		add("H03", "provenance %+v is not P%06d of %s", *p, in.Sequence, a.CampaignID)
	}
	for _, r := range s.FitnessReasons {
		if r == factory.DQProvenanceMissing || r == factory.DQProvenanceInvalid {
			add("H03", "DQ reason %s", r)
		}
	}
	// Mode evidence: a CONTROLLED_FAULT sidecar carries the v1 record, a
	// HEALTHY one never does.
	if cf := s.ControlledFaultLoad; (cf != nil) != (sl.EpisodeMode == factory.EpisodeModeControlledFault) {
		add("F05", "controlled-fault load record present=%t for a %s slot", cf != nil, sl.EpisodeMode)
	} else if cf != nil && (cf.Version != factory.ControlledFaultLoadQualificationVersion || cf.TargetService != sl.Fault.TargetService) {
		add("F05", "controlled-fault load record %s for target %s; slot target %s", cf.Version, cf.TargetService, sl.Fault.TargetService)
	}
	// C14-COMPOUND: member B's record exists exactly on a compound slot, for
	// member B's target.
	if cb := s.CompoundFaultLoad; (cb != nil) != (sl.FaultB != nil) {
		add("F05", "compound member-B load record present=%t on a slot with member B=%t", cb != nil, sl.FaultB != nil)
	} else if cb != nil && (cb.Version != factory.ControlledFaultLoadQualificationVersion || cb.TargetService != sl.FaultB.TargetService) {
		add("F05", "compound member-B load record %s for target %s; member B %s", cb.Version, cb.TargetService, sl.FaultB.TargetService)
	}

	recount := factory.TelemetryCompletenessSummary{}
	var minCov *float64
	for _, sig := range s.TelemetryCompleteness.Signals {
		recount.Expected++
		switch sig.State {
		case factory.SignalObservedValue, factory.SignalObservedZero:
			if sig.SampleCount < 1 {
				add("H17", "%s is %s with %d samples", sig.Signal, sig.State, sig.SampleCount)
			}
			if sig.State == factory.SignalObservedValue {
				recount.ObservedValue++
			} else {
				recount.ObservedZero++
			}
		case factory.SignalMissing:
			recount.Missing++
			// The factory contract (TelemetryCompletenessReport.Validate)
			// gives a MISSING signal coverage exactly 0; any sample or other
			// coverage is a zero-fill.
			if sig.SampleCount != 0 || (sig.CoveragePct != nil && *sig.CoveragePct != 0) {
				add("H17", "%s is MISSING yet carries samples/coverage", sig.Signal)
			}
		case factory.SignalNotApplicable:
			recount.NotApplicable++
			if sig.SampleCount != 0 {
				add("H17", "%s is NOT_APPLICABLE yet carries samples", sig.Signal)
			}
		case factory.SignalCollectionFailed:
			recount.CollectionFailed++
		default:
			add("H17", "%s has unknown state %q", sig.Signal, sig.State)
		}
		// A4 spec 2.2.2 / 6.2 (A7-F7): an observed signal carries a finite
		// coverage in [0,100]; NaN would defeat every floor comparison.
		cov := sig.CoveragePct
		observed := sig.State == factory.SignalObservedValue || sig.State == factory.SignalObservedZero
		if observed && cov == nil {
			add("H17", "%s is %s without coverage", sig.Signal, sig.State)
		}
		if cov != nil && (!finite(*cov) || *cov < 0 || *cov > 100) {
			add("H17", "%s coverage %v is not a measurement in [0,100]", sig.Signal, *cov)
			cov = nil
		}
		for name, v := range map[string]*float64{"max_gap_seconds": sig.MaxGapSeconds, "ingestion_lag_seconds": sig.IngestionLagSeconds} {
			if v != nil && (!finite(*v) || *v < 0) {
				add("H17", "%s %s %v is not a measurement", sig.Signal, name, *v)
			}
		}
		if cov != nil && sig.State != factory.SignalNotApplicable && (minCov == nil || *cov < *minCov) {
			v := *cov
			minCov = &v
		}
		switch {
		case strings.HasPrefix(sig.Signal, "cpu_usage/"):
			m.CPUState = string(worse(factory.SignalState(m.CPUState), sig.State))
		case strings.HasPrefix(sig.Signal, "memory_working_set/"):
			m.MemoryState = string(worse(factory.SignalState(m.MemoryState), sig.State))
		}
	}
	sum := *s.TelemetrySummary
	if sum.Expected != recount.Expected || sum.ObservedValue != recount.ObservedValue || sum.ObservedZero != recount.ObservedZero ||
		sum.Missing != recount.Missing || sum.NotApplicable != recount.NotApplicable || sum.CollectionFailed != recount.CollectionFailed {
		add("H17", "telemetry summary %+v disagrees with the per-signal recount %+v", sum, recount)
	}
	// A4 spec 2.2.4 / 6.3 (A7-F9): the ledgered minimum is the recomputed
	// one, and the sidecar's claimed minimum must agree with it.
	switch sm := sum.MinCoveragePct; {
	case sm != nil && !finite(*sm):
		add("H17", "summary min coverage %v is not a measurement", *sm)
	case (sm == nil) != (minCov == nil) || (sm != nil && math.Abs(*sm-*minCov) > 1e-9):
		add("H17", "summary min coverage %v, recomputed %v", fmtPtr(sm), fmtPtr(minCov))
	}
	if recount.Expected == 0 {
		add("H19", "no expected telemetry signals")
	} else if minCov == nil && recount.Expected > recount.NotApplicable {
		add("H19", "no coverage measured for any applicable signal")
	}
	if r := s.ResourceUsage; r != nil {
		if len(r.Workloads) == 0 {
			add("H19", "resource record lists no workloads")
		}
		for _, w := range r.Workloads {
			for name, v := range map[string]factory.EvidenceValue{
				"cpu_mean": w.CPUMeanCores, "cpu_peak": w.CPUPeakCores, "mem_mean": w.MemoryMeanBytes, "mem_peak": w.MemoryPeakBytes,
				"cpu_request": w.CPURequestCores, "cpu_limit": w.CPULimitCores, "mem_request": w.MemoryRequestBytes, "mem_limit": w.MemoryLimitBytes,
			} {
				zeroFillAudit(&stops, in.Sequence, w.Workload+"/"+name, v)
			}
			for name, v := range map[string]factory.EvidenceValue{"cpu_request_util": w.CPURequestUtil, "cpu_limit_saturation": w.CPULimitSaturation,
				"mem_request_util": w.MemoryRequestUtil, "mem_limit_saturation": w.MemoryLimitSaturation} {
				finiteAudit(&stops, in.Sequence, w.Workload+"/"+name, v)
			}
		}
		zeroFillAudit(&stops, in.Sequence, "cpu_pressure", r.CPUPressure)
		zeroFillAudit(&stops, in.Sequence, "memory_pressure", r.MemoryPressure)
		finiteAudit(&stops, in.Sequence, "total_cpu_mean", r.TotalCPUMeanCores)
		finiteAudit(&stops, in.Sequence, "total_memory_mean", r.TotalMemoryMeanBytes)
		if r.FailedFetches > a.Controller.TelemetryGates.MaxFailedFetchesInWindow || r.CollectionError != "" {
			add("H18", "resource sampler failed fetches %d, collection error %q", r.FailedFetches, r.CollectionError)
		}
	}
	m.Expected, m.Missing, m.CollectionFailed, m.MinCoveragePct = sum.Expected, sum.Missing, sum.CollectionFailed, minCov
	g := a.Controller.TelemetryGates
	if sum.Missing > g.MaxMissing || m.CPUState == string(factory.SignalMissing) || m.MemoryState == string(factory.SignalMissing) ||
		s.ResourceUsage == nil || m.CPUState == "" || m.MemoryState == "" {
		add("H19", "missing %d, cpu %q, memory %q, resource record present %t", sum.Missing, m.CPUState, m.MemoryState, s.ResourceUsage != nil)
	}
	if sum.CollectionFailed > g.MaxCollectionFailed {
		add("H18", "%d signals COLLECTION_FAILED", sum.CollectionFailed)
	}
	if minCov != nil && *minCov < g.MinCoveragePctImmediateReview {
		add("H32", "min coverage %.2f%% below %.0f%%", *minCov, g.MinCoveragePctImmediateReview)
	}
	// A4 spec 6.4 (A7-F10): the sealed include floor is enforced, not
	// trusted to the sidecar's own fitness.
	if minCov != nil && *minCov < g.MinCoveragePctInclude {
		if s.DatasetFitness == factory.FitnessInclude {
			add("H32", "min coverage %.2f%% below the sealed include floor %.0f%% but the sidecar says INCLUDE", *minCov, g.MinCoveragePctInclude)
		}
		if !containsReason(s.FitnessReasons, factory.DQTelemetryCoverageLow) {
			add("H17", "coverage %.2f%% below %.0f%% without %s (fitness not derived from its evidence)", *minCov, g.MinCoveragePctInclude, factory.DQTelemetryCoverageLow)
		}
	}
	if s.LoadProfile != nil {
		m.LoadProfileQualified = string(s.LoadProfile.LoadProfileQualified)
	}
	if t := s.Topology; t != nil {
		if !finite(t.NoveltyScore) || t.NoveltyScore < 0 || t.NoveltyScore > 1 || !finite(t.NearDuplicateScore) || t.NearDuplicateScore < 0 || t.NearDuplicateScore > 1 {
			add("H17", "novelty %v / near-duplicate %v outside [0,1]", t.NoveltyScore, t.NearDuplicateScore)
		} else {
			nov := t.NoveltyScore
			m.NoveltyScore = &nov
		}
		if t.NearestExistingWorld == nil && t.CorpusSize > 0 {
			add("H34", "corpus of %d worlds but no nearest world", t.CorpusSize)
		}
		if sl.Fingerprint == nil || t.ExactTopologyFingerprint != sl.Fingerprint.ExactTopologyFingerprint ||
			t.NormalizedTopologyFingerprint != sl.Fingerprint.NormalizedTopologyFingerprint {
			add("H34", "sidecar topology is not the sealed slot's world")
		}
	}
	for _, r := range s.FitnessReasons {
		if r == factory.DQNearDuplicateTopology || r == factory.DQExactDuplicateNormTopology {
			add("H34", "DQ reason %s for a world the selector admitted as novel", r)
		}
	}
	// A4 spec 6.3: with any non-measurement present nothing non-finite may
	// reach the ledger.
	for _, st := range stops {
		if st.Rule == "H17" {
			return RowMetrics{Expected: m.Expected, Missing: m.Missing, CollectionFailed: m.CollectionFailed, CPUState: m.CPUState, MemoryState: m.MemoryState}, stops
		}
	}

	return m, stops
}

func containsReason(rs []factory.DQReason, r factory.DQReason) bool {
	for _, x := range rs {
		if x == r {
			return true
		}
	}

	return false
}

func fmtPtr(v *float64) string {
	if v == nil {
		return "<nil>"
	}

	return strconv.FormatFloat(*v, 'g', -1, 64)
}

// finiteAudit refuses a non-finite or negative value on any evidence field
// (A4 spec 6.2) without the stricter zero/observation table.
func finiteAudit(stops *[]Stop, seq int64, name string, v factory.EvidenceValue) {
	if v.Value != nil && (!finite(*v.Value) || *v.Value < 0) {
		*stops = append(*stops, NewStop("H17", seq, "DQ", "%s value %v is not a measurement", name, *v.Value))
	}
}

// zeroFillAudit applies the A4 normative table (GATES-ZERO-FILL-SPEC 2.1):
// an observation carries a finite value (OBSERVED_VALUE > 0, OBSERVED_ZERO
// exactly 0) and no reason; MISSING carries no value; NOT_APPLICABLE and
// COLLECTION_FAILED carry no value and a reason; anything else is H17.
func zeroFillAudit(stops *[]Stop, seq int64, name string, v factory.EvidenceValue) {
	bad := func(format string, args ...any) {
		*stops = append(*stops, NewStop("H17", seq, "DQ", "%s "+format, append([]any{name}, args...)...))
	}
	switch v.State {
	case factory.SignalObservedValue, factory.SignalObservedZero:
		switch {
		case v.Value == nil:
			bad("is %s without a value", v.State)
		case !finite(*v.Value) || *v.Value < 0:
			bad("is %s with non-finite/negative %v", v.State, *v.Value)
		case v.State == factory.SignalObservedValue && *v.Value == 0:
			bad("is OBSERVED_VALUE with 0 (a collapsed zero)")
		case v.State == factory.SignalObservedZero && *v.Value != 0:
			bad("is OBSERVED_ZERO with %v", *v.Value)
		case v.Reason != "":
			bad("is %s yet carries reason %q", v.State, v.Reason)
		}
	case factory.SignalMissing, factory.SignalNotApplicable, factory.SignalCollectionFailed:
		switch {
		case v.Value != nil:
			bad("is %s yet carries %v (zero-fill)", v.State, *v.Value)
		case v.State != factory.SignalMissing && strings.TrimSpace(v.Reason) == "":
			bad("is %s without a reason", v.State)
		}
	default:
		bad("has unknown state %q", v.State)
	}
}

// EvaluateTruth checks the evaluator-private experiment truth against the
// sealed slot: right episode, mode and plan; restoration semantics; for a
// CONTROLLED_FAULT the fault plan exactly the slot's.
func EvaluateTruth(seq int64, sl production.Slot, schedParamsSHA, campaignID string, r experimenttruth.Record) []Stop {
	return EvaluateTruthWithRemediation(seq, sl, schedParamsSHA, campaignID, "", r)
}

// EvaluateTruthWithRemediation is EvaluateTruth for a run whose
// configuration set factory_auto_remediation to mode ("" when absent): the
// record must carry exactly that mode and the restoration roles it implies
// (experimenttruth.RestorationRoles; "" is today's NO /
// EXPERIMENT_RESTORATION).
func EvaluateTruthWithRemediation(seq int64, sl production.Slot, schedParamsSHA, campaignID, mode string, r experimenttruth.Record) []Stop {
	var stops []Stop
	add := func(format string, args ...any) { stops = append(stops, NewStop("F02", seq, "TRUTH", format, args...)) }
	if r.Sequence != seq || r.EpisodeID != sl.EpisodeID || r.EpisodeMode != sl.EpisodeMode || r.CampaignID != campaignID {
		add("record %s/P%06d/%s is not slot %s/%s", r.EpisodeID, r.Sequence, r.EpisodeMode, sl.EpisodeID, sl.EpisodeMode)
	}
	brain, role := production.BrainRemediationUnderTest, production.HarnessRecoveryRole
	if mode != "" {
		var err error
		if brain, role, err = experimenttruth.RestorationRoles(mode); err != nil {
			add("factory_auto_remediation %q: %v", mode, err)
		}
	}
	if r.FactoryAutoRemediation != mode || r.BrainRemediationUnderTest != brain || r.HarnessRecoveryRole != role {
		add("restoration semantics %q/%q (factory_auto_remediation %q, configured %q)", r.BrainRemediationUnderTest, r.HarnessRecoveryRole, r.FactoryAutoRemediation, mode)
	}
	if f := sl.Fault; f != nil {
		c := r.FaultConfig
		if r.FaultFamily != f.Family || r.FaultTarget == nil || r.FaultTarget.Service != f.TargetService || r.FaultTarget.Slot != f.TargetSlot ||
			r.FaultTarget.ProviderRef != f.ProviderRef || c == nil || c.ActuatorID != f.ActuatorID || !sameParams(c.Params, f.Params) ||
			c.SealedParametersSHA256 != schedParamsSHA || r.ExpectedExperimentalCondition != f.ExpectedCondition {
			add("fault truth is not the slot's sealed fault plan")
		}
	}

	return stops
}

func sameParams(a, b map[string]int64) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}

	return true
}

// ClassifyOutcome maps one executed slot's verdict and fitness to its
// outcome class, or to the stop rules a non-continuable outcome fires.
func ClassifyOutcome(a production.Authority, seq int64, disposition, fitness string, fitnessReasons, sciReasons []string) (string, []Stop) {
	var stops []Stop
	add := func(id RuleID, format string, args ...any) {
		stops = append(stops, NewStop(id, seq, "SLOT_ACCEPT", format, args...))
	}
	// A4 spec 6.5 (A7-F8): a truth-leak reason refuses whatever the
	// disposition says.
	for _, r := range sciReasons {
		if r == string(dataset.ReasonHiddenTruthLeak) {
			add("F04", "manifest lists %s (disposition %s): evaluator truth reached the BrainView", r, disposition)

			return ClassStoppedOutcome, stops
		}
	}
	continuable := map[string]bool{}
	for _, r := range a.Controller.ReviewThresholds.ContinuableReviewReasons {
		continuable[r] = true
	}
	switch {
	case disposition == string(dataset.Trainable) && fitness == string(factory.FitnessInclude):
		return ClassInclude, nil
	case disposition == string(dataset.Trainable) && fitness == string(factory.FitnessReview):
		for _, r := range fitnessReasons {
			switch {
			case continuable[r]:
			case r == string(factory.DQTelemetrySignalMissing) || r == string(factory.DQResourceTelemetryMissing):
				add("H19", "REVIEW reason %s", r)
			case r == string(factory.DQTelemetryCollectionFailed):
				add("H18", "REVIEW reason %s", r)
			case r == string(factory.DQNearDuplicateTopology) || r == string(factory.DQExactDuplicateNormTopology):
				add("H34", "REVIEW reason %s", r)
			case r == string(factory.DQNotCampaignSample):
				add("H03", "REVIEW reason %s", r)
			default:
				add("H32", "REVIEW reason %s is not continuable", r)
			}
		}
		if len(stops) > 0 {
			return ClassStoppedOutcome, stops
		}

		return ClassReviewContinue, nil
	case disposition == string(dataset.Trainable):
		add("H33", "TRAINABLE episode with fitness %s %v", fitness, fitnessReasons)

		return ClassStoppedOutcome, stops
	case disposition == string(dataset.NotTrainable):
		for _, r := range sciReasons {
			switch r {
			case string(dataset.ReasonCleanupFailed):
				add("H08", "NOT_TRAINABLE reason %s", r)
			case string(dataset.ReasonArchiveIncomplete):
				add("H10", "NOT_TRAINABLE reason %s", r)
			case string(dataset.ReasonWorldOwnershipMismatch):
				add("H06", "NOT_TRAINABLE reason %s", r)
			case string(dataset.ReasonHiddenTruthLeak):
				add("F04", "NOT_TRAINABLE reason %s: evaluator truth reached the BrainView", r)
			}
		}
		if len(stops) > 0 {
			return ClassStoppedOutcome, stops
		}

		return ClassNotTrainableContinue, nil
	default:
		add("H16", "unknown disposition %q", disposition)

		return ClassStoppedOutcome, stops
	}
}

// EvaluatePatterns applies the sealed rolling-window stop rules to the
// executed history ending with the newest slot. They only ever stop.
func EvaluatePatterns(a production.Authority, rows []PatternRow) []Stop {
	t := a.Controller.ReviewThresholds
	if len(rows) == 0 {
		return nil
	}
	seq := rows[len(rows)-1].Sequence
	var stops []Stop
	add := func(id RuleID, format string, args ...any) {
		stops = append(stops, NewStop(id, seq, "SLOT_ACCEPT", format, args...))
	}
	consecutive := func(class string) int {
		n := 0
		for i := len(rows) - 1; i >= 0 && rows[i].Class == class; i-- {
			n++
		}

		return n
	}
	if n := consecutive(ClassReviewContinue); n > t.MaxConsecutiveReview {
		add("H32", "%d consecutive REVIEW (max %d)", n, t.MaxConsecutiveReview)
	}
	if n := consecutive(ClassNotTrainableContinue); n > t.MaxConsecutiveNotTrainable {
		add("H32", "%d consecutive NOT_TRAINABLE (max %d)", n, t.MaxConsecutiveNotTrainable)
	}
	// Per family: consecutive EFFECT_NOT_OBSERVED of the same family.
	last := rows[len(rows)-1]
	if last.Family != "" {
		n := 0
		for i := len(rows) - 1; i >= 0; i-- {
			if rows[i].Family != last.Family {
				continue
			}
			if !contains(rows[i].Reasons, string(dataset.ReasonEffectNotObserved)) {
				break
			}
			n++
		}
		if n >= t.SameFamilyEffectNotObservedConsecutive {
			add("F03", "%s: %d consecutive EFFECT_NOT_OBSERVED", last.Family, n)
		}
	}
	window := rows
	if len(window) > t.RollingWindowExecuted {
		window = window[len(window)-t.RollingWindowExecuted:]
	}
	if len(window) >= t.FractionEvaluationMinExecuted {
		review, exclude, nt := 0, 0, 0
		for _, r := range window {
			switch r.Class {
			case ClassReviewContinue:
				review++
			case ClassNotTrainableContinue:
				nt++
			}
			if r.Fitness == string(factory.FitnessExclude) {
				exclude++
			}
		}
		frac := func(n int) float64 { return float64(n) / float64(len(window)) }
		if frac(review) > t.MaxReviewFraction {
			add("H32", "REVIEW %d/%d in the rolling window > %.2f", review, len(window), t.MaxReviewFraction)
		}
		if frac(exclude) > t.MaxExcludeFraction {
			add("H32", "EXCLUDE %d/%d in the rolling window > %.2f", exclude, len(window), t.MaxExcludeFraction)
		}
		if frac(nt) > t.MaxNotTrainableFraction {
			add("H32", "NOT_TRAINABLE %d/%d in the rolling window > %.2f", nt, len(window), t.MaxNotTrainableFraction)
		}
	}
	reason := map[string]int{}
	for _, r := range window {
		seen := map[string]bool{}
		for _, x := range r.Reasons {
			if !seen[x] {
				reason[x]++
				seen[x] = true
			}
		}
	}
	keys := make([]string, 0, len(reason))
	for k := range reason {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if reason[k] > t.SameReasonWindowLimit {
			add("H32", "reason %s in %d of the rolling window (max %d)", k, reason[k], t.SameReasonWindowLimit)
		}
	}

	return stops
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}

	return false
}
