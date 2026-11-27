package campaignrun

import (
	"sort"
	"strings"

	"github.com/psekashyap/odys/arena/internal/dataset"
	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/campaign"
)

// Outcome classes of a closed generation.
const (
	ClassInclude              = "INCLUDE"
	ClassReviewContinue       = "REVIEW_CONTINUE"
	ClassNotTrainableContinue = "NOT_TRAINABLE_CONTINUE"
	ClassStopped              = "STOPPED"
	ClassSkipped              = "SKIPPED"
)

// RowMetrics are the telemetry/novelty facts the scorecard keeps for one
// generation, copied from the verified sidecar (never typed by hand).
type RowMetrics struct {
	LoadProfileQualified  string   `json:"load_profile_qualified"`
	CPUState              string   `json:"cpu_state"`
	MemoryState           string   `json:"memory_state"`
	Expected              int      `json:"telemetry_expected"`
	Missing               int      `json:"telemetry_missing"`
	CollectionFailed      int      `json:"telemetry_collection_failed"`
	ObservedZero          int      `json:"telemetry_observed_zero"`
	MemoryObservedZero    int      `json:"memory_observed_zero"`
	MinCoveragePct        *float64 `json:"min_coverage_pct"`
	FailedFetches         int      `json:"resource_failed_fetches_in_window"`
	CounterResetSignals   int      `json:"counter_reset_signals"`
	CounterResetsTotal    int      `json:"counter_resets_total"`
	NoveltyScore          *float64 `json:"novelty_score"`
	NearestDuplicate      *float64 `json:"nearest_duplicate_score"`
	NearestWorld          string   `json:"nearest_world"`
	NormalizedFingerprint string   `json:"normalized_topology_fingerprint"`
}

// DQInput is everything EvaluateDQ reads about one finished generation.
type DQInput struct {
	Generation     int64
	Sidecar        factory.DQSidecar
	ManifestSHA256 string // pinned at ADMISSION
	Disposition    string // the manifest's decision
	Freeze         campaign.FreezeV2
}

var stateRank = map[factory.SignalState]int{
	factory.SignalObservedValue: 0, factory.SignalObservedZero: 1, factory.SignalNotApplicable: 2,
	factory.SignalMissing: 3, factory.SignalCollectionFailed: 4,
}

func worse(a, b factory.SignalState) factory.SignalState {
	if a == "" || stateRank[b] > stateRank[a] {
		return b
	}

	return a
}

// EvaluateDQ verifies one generation's sidecar against the manifest, the
// freeze and the sealed gates. It never reads or changes the verdict
// except to compare it.
func EvaluateDQ(c campaign.SelectorConfigV2, in DQInput) (RowMetrics, []Stop) {
	var stops []Stop
	add := func(id RuleID, format string, args ...any) {
		stops = append(stops, NewStop(id, in.Generation, "DQ", format, args...))
	}
	s, f := in.Sidecar, in.Freeze
	m := RowMetrics{}
	// H20: schema and contracts are pinned.
	if s.Schema != factory.DQSidecarSchema || s.DatasetQualityContract != factory.DatasetQualityContract ||
		s.GenerationConfigVersion != factory.GenerationConfigVersion || s.TelemetryCompleteness == nil ||
		s.TelemetryCompleteness.Schema != factory.TelemetryCompletenessSchema || s.Provenance == nil ||
		s.Provenance.Schema != factory.ProvenanceSchema || s.TelemetrySummary == nil {
		add(H20, "sidecar %q contract %q generation %q telemetry/provenance/summary present=%t/%t/%t",
			s.Schema, s.DatasetQualityContract, s.GenerationConfigVersion, s.TelemetryCompleteness != nil, s.Provenance != nil, s.TelemetrySummary != nil)

		return m, stops
	}
	// H13 / H16: the sidecar is bound to the pinned manifest and never
	// rewrites its verdict.
	if s.EpisodeID != f.Selected.EpisodeID || s.ScientificManifestSHA256 != in.ManifestSHA256 {
		add(H13, "sidecar episode %s manifest %s; selection %s manifest %s", s.EpisodeID, s.ScientificManifestSHA256, f.Selected.EpisodeID, in.ManifestSHA256)
	}
	if string(s.ScientificVerdict) != in.Disposition {
		add(H16, "sidecar verdict %s, manifest %s", s.ScientificVerdict, in.Disposition)
	}
	// H03 / H21: the ten provenance fields.
	p := s.Provenance
	gen := int64(-1)
	if p.CampaignGeneration != nil {
		gen = *p.CampaignGeneration
	}
	if p.RuntimeCohortID != f.RuntimeCohortID || p.RuntimeCohortID != c.Cohort.ID {
		add(H21, "provenance cohort %q, freeze %q, sealed %q", p.RuntimeCohortID, f.RuntimeCohortID, c.Cohort.ID)
	}
	if p.Program != f.Program || p.CampaignOrigin != f.CampaignID || gen != f.CampaignGeneration ||
		p.SelectionMode != factory.SelectionCampaignSampling || p.QualificationMode != factory.QualificationNone ||
		p.GeneratorSHA != f.Runtime.GeneratorSHA || p.GeneratorConfigVersion != f.GenerationConfigVersion ||
		p.WorldSchemaVersion != f.WorldSchemaVersion || p.CampaignAuthoritySHA256 != f.SelectorConfigSHA256 {
		add(H03, "provenance %+v does not match freeze G%d %s", *p, f.CampaignGeneration, f.CampaignID)
	}
	for _, r := range s.FitnessReasons {
		if r == factory.DQNotCampaignSample || r == factory.DQProvenanceMissing || r == factory.DQProvenanceInvalid {
			add(H03, "DQ reason %s", r)
		}
	}

	// H17: independent zero-fill audit of every telemetry and resource value.
	recount := factory.TelemetryCompletenessSummary{}
	var minCov *float64
	for _, sig := range s.TelemetryCompleteness.Signals {
		recount.Expected++
		switch sig.State {
		case factory.SignalObservedValue, factory.SignalObservedZero:
			if sig.SampleCount < 1 {
				add(H17, "%s is %s with %d samples", sig.Signal, sig.State, sig.SampleCount)
			}
			if sig.State == factory.SignalObservedValue {
				recount.ObservedValue++
			} else {
				recount.ObservedZero++
			}
		case factory.SignalMissing:
			recount.Missing++
			if sig.SampleCount != 0 || sig.CoveragePct != nil {
				add(H17, "%s is MISSING yet carries samples/coverage", sig.Signal)
			}
		case factory.SignalNotApplicable:
			recount.NotApplicable++
			if sig.SampleCount != 0 {
				add(H17, "%s is NOT_APPLICABLE yet carries samples", sig.Signal)
			}
		case factory.SignalCollectionFailed:
			recount.CollectionFailed++
		default:
			add(H17, "%s has unknown state %q", sig.Signal, sig.State)
		}
		if sig.IngestionLagSeconds != nil {
			add(H17, "%s carries an ingestion lag no collector measures", sig.Signal)
		}
		if sig.CoveragePct != nil && (minCov == nil || *sig.CoveragePct < *minCov) {
			v := *sig.CoveragePct
			minCov = &v
		}
		if sig.CounterResetCount != nil && *sig.CounterResetCount > 0 {
			m.CounterResetSignals++
			m.CounterResetsTotal += *sig.CounterResetCount
		}
		switch {
		case strings.HasPrefix(sig.Signal, "cpu_usage/"):
			m.CPUState = string(worse(factory.SignalState(m.CPUState), sig.State))
		case strings.HasPrefix(sig.Signal, "memory_working_set/"):
			m.MemoryState = string(worse(factory.SignalState(m.MemoryState), sig.State))
			if sig.State == factory.SignalObservedZero {
				m.MemoryObservedZero++
			}
		}
	}
	sum := *s.TelemetrySummary
	if sum.Expected != recount.Expected || sum.ObservedValue != recount.ObservedValue || sum.ObservedZero != recount.ObservedZero ||
		sum.Missing != recount.Missing || sum.NotApplicable != recount.NotApplicable || sum.CollectionFailed != recount.CollectionFailed {
		add(H17, "telemetry summary %+v disagrees with the per-signal recount %+v", sum, recount)
	}
	if (sum.MinCoveragePct == nil) != (minCov == nil) || (minCov != nil && *sum.MinCoveragePct != *minCov) {
		add(H17, "summary min coverage %v disagrees with the per-signal minimum %v", sum.MinCoveragePct, minCov)
	}
	if r := s.ResourceUsage; r != nil {
		for _, w := range r.Workloads {
			for name, v := range map[string]factory.EvidenceValue{
				"cpu_mean": w.CPUMeanCores, "cpu_peak": w.CPUPeakCores, "mem_mean": w.MemoryMeanBytes, "mem_peak": w.MemoryPeakBytes,
				"cpu_request": w.CPURequestCores, "cpu_limit": w.CPULimitCores, "mem_request": w.MemoryRequestBytes,
				"mem_limit": w.MemoryLimitBytes, "cpu_request_util": w.CPURequestUtil, "cpu_limit_sat": w.CPULimitSaturation,
				"mem_request_util": w.MemoryRequestUtil, "mem_limit_sat": w.MemoryLimitSaturation,
			} {
				zeroFillAudit(&stops, in.Generation, w.Workload+"/"+name, v)
			}
		}
		for name, v := range map[string]factory.EvidenceValue{
			"total_cpu": r.TotalCPUMeanCores, "total_mem": r.TotalMemoryMeanBytes, "cpu_pressure": r.CPUPressure, "memory_pressure": r.MemoryPressure,
		} {
			zeroFillAudit(&stops, in.Generation, name, v)
		}
		m.FailedFetches = r.FailedFetches
		if r.FailedFetches > c.Controller.TelemetryGates.MaxFailedFetchesInWindow || r.CollectionError != "" {
			add(H18, "resource sampler failed fetches %d, collection error %q", r.FailedFetches, r.CollectionError)
		}
	}
	m.Expected, m.Missing, m.CollectionFailed, m.ObservedZero, m.MinCoveragePct = sum.Expected, sum.Missing, sum.CollectionFailed, sum.ObservedZero, sum.MinCoveragePct

	// H19 / H18: required telemetry.
	gates := c.Controller.TelemetryGates
	if sum.Missing > gates.MaxMissing || m.CPUState == string(factory.SignalMissing) || m.MemoryState == string(factory.SignalMissing) ||
		s.ResourceUsage == nil || m.CPUState == "" || m.MemoryState == "" {
		add(H19, "missing %d, cpu %q, memory %q, resource record present %t", sum.Missing, m.CPUState, m.MemoryState, s.ResourceUsage != nil)
	}
	if sum.CollectionFailed > gates.MaxCollectionFailed {
		add(H18, "%d signals COLLECTION_FAILED", sum.CollectionFailed)
	}
	// H32: the immediate-review telemetry patterns.
	if minCov != nil && *minCov < gates.MinCoveragePctImmediateReview {
		add(H32, "min coverage %.2f%% below %.0f%%", *minCov, gates.MinCoveragePctImmediateReview)
	}
	if gates.MemoryObservedZeroReview && m.MemoryObservedZero > 0 {
		add(H32, "%d memory working-set signals observed exactly zero (kept as zero; needs review)", m.MemoryObservedZero)
	}
	if m.CounterResetSignals >= gates.CounterResetSignalsReviewAt {
		add(H32, "%d signals had counter resets", m.CounterResetSignals)
	}
	if s.LoadProfile != nil {
		m.LoadProfileQualified = string(s.LoadProfile.LoadProfileQualified)
	}
	// H34: the sidecar's topology must be the selector's novel world.
	if t := s.Topology; t != nil {
		nov, near := t.NoveltyScore, t.NearDuplicateScore
		m.NoveltyScore, m.NearestDuplicate, m.NormalizedFingerprint = &nov, &near, t.NormalizedTopologyFingerprint
		if t.NearestExistingWorld != nil {
			m.NearestWorld = *t.NearestExistingWorld
		}
		if t.NormalizedTopologyFingerprint != f.Selected.Fingerprint.NormalizedTopologyFingerprint ||
			t.ExactTopologyFingerprint != f.Selected.Fingerprint.ExactTopologyFingerprint {
			add(H34, "sidecar topology %s is not the selected world's %s", t.NormalizedTopologyFingerprint, f.Selected.Fingerprint.NormalizedTopologyFingerprint)
		}
	}
	for _, r := range s.FitnessReasons {
		if r == factory.DQNearDuplicateTopology || r == factory.DQExactDuplicateNormTopology {
			add(H34, "DQ reason %s for a world the selector admitted as novel", r)
		}
	}

	return m, stops
}

func zeroFillAudit(stops *[]Stop, g int64, name string, v factory.EvidenceValue) {
	observed := v.State == factory.SignalObservedValue || v.State == factory.SignalObservedZero
	switch {
	case observed && v.Value == nil:
		*stops = append(*stops, NewStop(H17, g, "DQ", "%s is %s without a value", name, v.State))
	case !observed && v.Value != nil:
		*stops = append(*stops, NewStop(H17, g, "DQ", "%s is %s yet carries %v (zero-fill)", name, v.State, *v.Value))
	case v.State == factory.SignalObservedZero && *v.Value != 0:
		*stops = append(*stops, NewStop(H17, g, "DQ", "%s is OBSERVED_ZERO with %v", name, *v.Value))
	}
}

// ClassifyOutcome maps one generation's verdict and fitness to its outcome
// class, or to the stop rules that a non-continuable outcome fires.
func ClassifyOutcome(c campaign.SelectorConfigV2, g int64, profile, disposition, fitness string, fitnessReasons, scientificReasons []string) (string, []Stop) {
	var stops []Stop
	add := func(id RuleID, format string, args ...any) {
		stops = append(stops, NewStop(id, g, "GENERATION_ACCEPT", format, args...))
	}
	optional := !c.IsRequiredProfile(profile)
	continuable := map[string]bool{}
	for _, r := range c.Controller.ReviewThresholds.ContinuableReviewReasons {
		continuable[r] = true
	}
	switch {
	case disposition == string(dataset.Trainable) && fitness == string(factory.FitnessInclude):
		return ClassInclude, nil
	case disposition == string(dataset.Trainable) && fitness == string(factory.FitnessReview):
		for _, r := range fitnessReasons {
			switch {
			case optional && r == string(factory.DQLoadProfileNotQualified):
				add(H32, "optional profile %s not load-qualified: the HIGH class decision is needed", profile)
			case continuable[r]:
			case r == string(factory.DQTelemetrySignalMissing) || r == string(factory.DQResourceTelemetryMissing):
				add(H19, "REVIEW reason %s", r)
			case r == string(factory.DQTelemetryCollectionFailed):
				add(H18, "REVIEW reason %s", r)
			case r == string(factory.DQNearDuplicateTopology) || r == string(factory.DQExactDuplicateNormTopology):
				add(H34, "REVIEW reason %s", r)
			case r == string(factory.DQNotCampaignSample):
				add(H03, "REVIEW reason %s", r)
			default:
				add(H32, "REVIEW reason %s is not continuable", r)
			}
		}
		if len(stops) > 0 {
			return ClassStopped, stops
		}

		return ClassReviewContinue, nil
	case disposition == string(dataset.Trainable):
		add(H33, "TRAINABLE episode with fitness %s %v", fitness, fitnessReasons)

		return ClassStopped, stops
	case disposition == string(dataset.NotTrainable):
		for _, r := range scientificReasons {
			switch r {
			case string(dataset.ReasonCleanupFailed):
				add(H08, "NOT_TRAINABLE reason %s", r)
			case string(dataset.ReasonArchiveIncomplete):
				add(H10, "NOT_TRAINABLE reason %s", r)
			case string(dataset.ReasonWorldOwnershipMismatch):
				add(H06, "NOT_TRAINABLE reason %s", r)
			case string(dataset.ReasonHiddenTruthLeak):
				add(H32, "NOT_TRAINABLE reason %s (truth integrity)", r)
			}
		}
		if len(stops) > 0 {
			return ClassStopped, stops
		}

		return ClassNotTrainableContinue, nil
	default:
		add(H16, "unknown disposition %q", disposition)

		return ClassStopped, stops
	}
}

// PatternRow is the minimum a pattern evaluation reads per executed
// generation (in generation order).
type PatternRow struct {
	Generation int64
	Cell       string
	Class      string // INCLUDE / REVIEW_CONTINUE / NOT_TRAINABLE_CONTINUE
	Fitness    string
	Reasons    []string // fitness reasons plus scientific reasons
}

// EvaluatePatterns applies the sealed REVIEW/EXCLUDE/NOT_TRAINABLE
// thresholds to the executed history ending with the newest generation.
func EvaluatePatterns(c campaign.SelectorConfigV2, rows []PatternRow) []Stop {
	t := c.Controller.ReviewThresholds
	if len(rows) == 0 {
		return nil
	}
	g := rows[len(rows)-1].Generation
	var stops []Stop
	add := func(format string, args ...any) {
		stops = append(stops, NewStop(H32, g, "GENERATION_ACCEPT", format, args...))
	}
	consecutive := func(class string) int {
		n := 0
		for i := len(rows) - 1; i >= 0 && rows[i].Class == class; i-- {
			n++
		}

		return n
	}
	if n := consecutive(ClassReviewContinue); n > t.MaxConsecutiveReview {
		add("%d consecutive REVIEW (max %d)", n, t.MaxConsecutiveReview)
	}
	if n := consecutive(ClassNotTrainableContinue); n > t.MaxConsecutiveNotTrainable {
		add("%d consecutive NOT_TRAINABLE (max %d)", n, t.MaxConsecutiveNotTrainable)
	}
	executed := len(rows)
	review, exclude, nt := 0, 0, 0
	reason := map[string]int{}
	cellNT := map[string]int{}
	cellReviewReason := map[string]int{}
	for _, r := range rows {
		switch r.Class {
		case ClassReviewContinue:
			review++
			for _, x := range r.Reasons {
				cellReviewReason[r.Cell+"|"+x]++
			}
		case ClassNotTrainableContinue:
			nt++
			cellNT[r.Cell]++
		}
		if r.Fitness == string(factory.FitnessExclude) {
			exclude++
		}
		seen := map[string]bool{}
		for _, x := range r.Reasons {
			if !seen[x] {
				reason[x]++
				seen[x] = true
			}
		}
	}
	if executed >= t.FractionEvaluationMinExecuted {
		frac := func(n int) float64 { return float64(n) / float64(executed) }
		if frac(review) > t.MaxReviewFraction {
			add("REVIEW fraction %d/%d > %.2f", review, executed, t.MaxReviewFraction)
		}
		if frac(exclude) > t.MaxExcludeFraction {
			add("EXCLUDE fraction %d/%d > %.2f", exclude, executed, t.MaxExcludeFraction)
		}
		if frac(nt) > t.MaxNotTrainableFraction {
			add("NOT_TRAINABLE fraction %d/%d > %.2f", nt, executed, t.MaxNotTrainableFraction)
		}
	}
	keys := make([]string, 0, len(reason))
	for k := range reason {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if reason[k] > t.SameReasonCampaignLimit {
			add("reason %s in %d episodes (max %d)", k, reason[k], t.SameReasonCampaignLimit)
		}
	}
	for cell, n := range cellNT {
		if n > t.SameCellNotTrainableLimit {
			add("cell %s has %d NOT_TRAINABLE (max %d)", cell, n, t.SameCellNotTrainableLimit)
		}
	}
	for k, n := range cellReviewReason {
		if n > t.SameCellReviewSameReasonLimit {
			add("cell/reason %s REVIEW %d times (max %d)", k, n, t.SameCellReviewSameReasonLimit)
		}
	}
	sort.Slice(stops, func(i, j int) bool { return stops[i].Detail < stops[j].Detail })

	return stops
}
