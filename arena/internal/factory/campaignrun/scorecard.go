package campaignrun

import (
	"fmt"
	"math"
	"sort"

	"github.com/psekashyap/odys/arena/internal/factory/campaign"
)

// ScorecardSchema is the implemented scorecard: the design's
// arena.factory.campaign-scorecard.v1 plus one per-row field,
// rejected_candidate_reasons (the selector's rejected-candidate verdict
// counts), hence v1.1. Nothing else differs.
const (
	ScorecardSchema = "arena.factory.campaign-scorecard.v1.1"
	CriteriaVersion = "arena.factory.campaign-acceptance.v1"
)

// Row is one closed generation's scorecard row, derived from the ledger.
type Row struct {
	CampaignGeneration        int64          `json:"campaign_generation"`
	GenerationState           string         `json:"generation_state"`
	Cell                      string         `json:"cell"`
	CandidateID               *string        `json:"candidate_id"`
	EpisodeID                 *string        `json:"episode_id"`
	Seed                      *int64         `json:"seed"`
	Regime                    string         `json:"regime"`
	Profile                   string         `json:"profile"`
	CandidateCount            *int           `json:"candidate_count"`
	EligibleCount             *int           `json:"eligible_count"`
	NovelEligibleCount        *int           `json:"novel_eligible_count"`
	RejectedCandidateReasons  map[string]int `json:"rejected_candidate_reasons"`
	FreezeSHA256              *string        `json:"freeze_sha256"`
	DrawRankOfSelected        *int           `json:"draw_rank_of_selected"`
	ScientificVerdict         *string        `json:"scientific_verdict"`
	ScientificReasons         []string       `json:"scientific_reasons"`
	LoadProfileQualified      *string        `json:"load_profile_qualified"`
	CPUState                  *string        `json:"cpu_state"`
	MemoryState               *string        `json:"memory_state"`
	TelemetryExpected         *int           `json:"telemetry_expected"`
	TelemetryMissing          *int           `json:"telemetry_missing"`
	TelemetryCollectionFailed *int           `json:"telemetry_collection_failed"`
	TelemetryObservedZero     *int           `json:"telemetry_observed_zero"`
	MinCoveragePct            *float64       `json:"min_coverage_pct"`
	ResourceFailedFetches     *int           `json:"resource_failed_fetches_in_window"`
	CounterResetsTotal        *int           `json:"counter_resets_total"`
	NoveltyScore              *float64       `json:"novelty_score"`
	NearestDuplicateScore     *float64       `json:"nearest_duplicate_score"`
	NearestWorld              *string        `json:"nearest_world"`
	NearestWorldSource        *string        `json:"nearest_world_source"`
	NormalizedFingerprint     *string        `json:"normalized_topology_fingerprint"`
	DatasetFitness            *string        `json:"dataset_fitness"`
	FitnessReasons            []string       `json:"fitness_reasons"`
	ArchiveResult             string         `json:"archive_result"`
	ArchiveSHA256             *string        `json:"archive_sha256"`
	CleanupResult             string         `json:"cleanup_result"`
	StartedAt                 *string        `json:"started_at"`
	ReturnedAt                *string        `json:"returned_at"`
	ClosedAt                  string         `json:"closed_at"`
	DurationSeconds           *float64       `json:"duration_seconds"`
	OutcomeClass              string         `json:"outcome_class"`
	StopRule                  *string        `json:"stop_rule"`
	StopClass                 *string        `json:"stop_class"`
	StopDetail                *string        `json:"stop_detail"`
	ManifestSHA256            *string        `json:"manifest_sha256"`
	SidecarSHA256             *string        `json:"sidecar_sha256"`
	GenerationSumsSHA256      *string        `json:"generation_sha256sums_sha256"`
}

// CountRate is a count and its rate over executed generations.
type CountRate struct {
	Count int      `json:"count"`
	Rate  *float64 `json:"rate"`
}

// Distribution counters for one regime/profile/cell.
type Distribution struct {
	Selected     int `json:"selected"`
	Executed     int `json:"executed"`
	Include      int `json:"include"`
	Review       int `json:"review"`
	Exclude      int `json:"exclude"`
	NotTrainable int `json:"not_trainable"`
}

// Totals are the campaign totals.
type Totals struct {
	ScheduledGenerations       int                      `json:"scheduled_generations"`
	ExecutedGenerations        int                      `json:"executed_generations"`
	ClosedAccepted             int                      `json:"closed_accepted"`
	ClosedStopped              int                      `json:"closed_stopped"`
	Include                    CountRate                `json:"include"`
	Review                     CountRate                `json:"review"`
	Exclude                    CountRate                `json:"exclude"`
	NotTrainable               CountRate                `json:"not_trainable"`
	TrainableExclude           CountRate                `json:"trainable_exclude"`
	RegimeDistribution         map[string]*Distribution `json:"regime_distribution"`
	ProfileDistribution        map[string]*Distribution `json:"profile_distribution"`
	CellDistribution           map[string]*Distribution `json:"cell_distribution"`
	MaxRegimeShare             *float64                 `json:"max_regime_share"`
	MaxProfileShare            *float64                 `json:"max_profile_share"`
	NoveltyDistribution        map[string]any           `json:"novelty_distribution"`
	TelemetryFailureCount      int                      `json:"telemetry_failure_count"`
	CleanupFailureCount        int                      `json:"cleanup_failure_count"`
	ArchiveFailureCount        int                      `json:"archive_failure_count"`
	SelectorFailureCount       int                      `json:"selector_failure_count"`
	ProvenanceFailureCount     int                      `json:"provenance_failure_count"`
	InfrastructureFailureCount int                      `json:"infrastructure_failure_count"`
	ScientificVerdictRewrites  int                      `json:"scientific_verdict_rewrite_count"`
	BlindZeroFillCount         int                      `json:"blind_zero_fill_count"`
	ExactDuplicateCount        int                      `json:"exact_duplicate_count"`
	NearDuplicateCount         int                      `json:"near_duplicate_count"`
	MaxConsecutiveReview       int                      `json:"max_consecutive_review"`
	MaxConsecutiveNotTrainable int                      `json:"max_consecutive_not_trainable"`
	PauseCount                 int                      `json:"pause_count"`
	ReviewStopCount            int                      `json:"review_stop_count"`
	AbortCount                 int                      `json:"abort_count"`
	TotalLiveSeconds           float64                  `json:"total_live_seconds"`
}

// Acceptance is the campaign acceptance verdict.
type Acceptance struct {
	Evaluated       bool     `json:"evaluated"`
	Verdict         string   `json:"verdict"`
	FailedCriteria  []string `json:"failed_criteria"`
	CriteriaVersion string   `json:"criteria_version"`
}

// Scorecard is the cumulative scorecard.
type Scorecard struct {
	Schema                    string     `json:"schema"`
	CampaignID                string     `json:"campaign_id"`
	CampaignAuthoritySHA256   string     `json:"campaign_authority_sha256"`
	SelectorVersion           string     `json:"selector_version"`
	RuntimeCohortID           string     `json:"runtime_cohort_id"`
	DatasetQualityContract    string     `json:"dataset_quality_contract"`
	GeneratedFromLedgerSeq    int64      `json:"generated_from_ledger_seq"`
	GeneratedFromLedgerSHA256 string     `json:"generated_from_ledger_sha256"`
	Generations               []Row      `json:"generations"`
	Totals                    Totals     `json:"totals"`
	Acceptance                Acceptance `json:"acceptance"`
}

func sp(s string) *string { return &s }
func ip(i int) *int       { return &i }

// BuildScorecard derives the cumulative scorecard from the ledger alone.
// It is a pure function of the entries, so it is reproducible.
func BuildScorecard(s campaign.SealedConfigV2, entries []Entry, headSHA256 string, final bool) (Scorecard, error) {
	c := s.Config
	st, err := DeriveState(c, entries)
	if err != nil {
		return Scorecard{}, err
	}
	sc := Scorecard{Schema: ScorecardSchema, CampaignID: c.CampaignID, CampaignAuthoritySHA256: s.SHA256, SelectorVersion: campaign.SelectorVersionV2,
		RuntimeCohortID: c.Cohort.ID, DatasetQualityContract: c.DatasetQualityContract, GeneratedFromLedgerSeq: int64(len(entries)) - 1,
		GeneratedFromLedgerSHA256: headSHA256, Generations: []Row{}}
	started, returned, closedAt := map[int64]string{}, map[int64]string{}, map[int64]string{}
	startedT := map[int64]float64{}
	var closedTs = map[int64]float64{}
	stopOf := map[int64]Stop{}
	for _, e := range entries {
		ts := e.At.UTC().Format("2006-01-02T15:04:05.000Z")
		switch e.Kind {
		case KindStart:
			started[e.Generation], startedT[e.Generation] = ts, float64(e.At.UnixNano())/1e9
		case KindEpisodeReturned:
			returned[e.Generation] = ts
		case KindClosed, KindSkipped:
			closedAt[e.Generation], closedTs[e.Generation] = ts, float64(e.At.UnixNano())/1e9
		case KindStop:
			var r Stop
			_ = e.Decode(&r)
			if _, ok := stopOf[r.Generation]; !ok {
				stopOf[r.Generation] = r
			}
			if _, ok := closedAt[r.Generation]; !ok {
				closedAt[r.Generation], closedTs[r.Generation] = ts, float64(e.At.UnixNano())/1e9
			}
		}
	}
	gens := make([]int64, 0, len(st.Gens))
	for g, gs := range st.Gens {
		if gs.Closed {
			gens = append(gens, g)
		}
	}
	sort.Slice(gens, func(i, j int) bool { return gens[i] < gens[j] })
	t := Totals{ScheduledGenerations: c.Bounds.TargetEpisodes, RegimeDistribution: map[string]*Distribution{},
		ProfileDistribution: map[string]*Distribution{}, CellDistribution: map[string]*Distribution{}}
	dist := func(m map[string]*Distribution, k string) *Distribution {
		if m[k] == nil {
			m[k] = &Distribution{}
		}

		return m[k]
	}
	var novelties []float64
	consecR, consecNT := 0, 0
	for _, g := range gens {
		gs := st.Gens[g]
		cell, _ := c.CellFor(g)
		row := Row{CampaignGeneration: g, Cell: cell.Regime + "/" + cell.LoadProfile, Regime: cell.Regime, Profile: cell.LoadProfile,
			RejectedCandidateReasons: map[string]int{}, ScientificReasons: []string{}, FitnessReasons: []string{},
			ArchiveResult: "NOT_REACHED", CleanupResult: "NOT_REACHED", ClosedAt: closedAt[g]}
		row.GenerationState = "CLOSED_ACCEPTED"
		if gs.Outcome != OutcomeAccepted {
			row.GenerationState = "CLOSED_STOPPED"
		}
		if r := gs.Selected; r != nil {
			row.CandidateID, row.EpisodeID, row.Seed = sp(r.CandidateID), sp(r.EpisodeID), &r.Seed
			row.CandidateCount, row.EligibleCount, row.NovelEligibleCount = ip(r.CandidateCount), ip(r.EligibleCount), ip(r.NovelEligibleCount)
			row.FreezeSHA256, row.DrawRankOfSelected = sp(r.FreezeSHA256), ip(r.DrawRank)
			for k, v := range r.RejectedReasons {
				row.RejectedCandidateReasons[k] = v
			}
			src := r.NearestWorldSource
			row.NearestWorldSource = &src
			dist(t.RegimeDistribution, cell.Regime).Selected++
			dist(t.ProfileDistribution, cell.LoadProfile).Selected++
			dist(t.CellDistribution, row.Cell).Selected++
		}
		if v, ok := started[g]; ok {
			row.StartedAt = sp(v)
			t.ExecutedGenerations++
			dist(t.RegimeDistribution, cell.Regime).Executed++
			dist(t.ProfileDistribution, cell.LoadProfile).Executed++
			dist(t.CellDistribution, row.Cell).Executed++
			if ct, ok := closedTs[g]; ok {
				d := math.Round((ct-startedT[g])*1000) / 1000
				row.DurationSeconds = &d
				t.TotalLiveSeconds += d
			}
		}
		if v, ok := returned[g]; ok {
			row.ReturnedAt = sp(v)
		}
		if a := gs.Archive; a != nil {
			row.ArchiveResult, row.ArchiveSHA256 = "VERIFIED", sp(a.ArchiveSHA256)
		}
		if phaseOrder[PhaseCleanup] <= maxPhaseReached(entries, g) {
			row.CleanupResult = "COMPLETE"
		}
		if a := gs.Admission; a != nil {
			row.ScientificVerdict, row.ManifestSHA256 = sp(a.Disposition), sp(a.ManifestSHA256)
			row.ScientificReasons = append(row.ScientificReasons, a.Reasons...)
		}
		if d := gs.DQ; d != nil {
			m := d.Telemetry
			row.SidecarSHA256, row.DatasetFitness = sp(d.SidecarSHA256), sp(d.Fitness)
			row.FitnessReasons = append(row.FitnessReasons, d.Reasons...)
			row.LoadProfileQualified, row.CPUState, row.MemoryState = sp(m.LoadProfileQualified), sp(m.CPUState), sp(m.MemoryState)
			row.TelemetryExpected, row.TelemetryMissing, row.TelemetryCollectionFailed = ip(m.Expected), ip(m.Missing), ip(m.CollectionFailed)
			row.TelemetryObservedZero, row.MinCoveragePct, row.ResourceFailedFetches = ip(m.ObservedZero), m.MinCoveragePct, ip(m.FailedFetches)
			row.CounterResetsTotal, row.NoveltyScore, row.NearestDuplicateScore = ip(m.CounterResetsTotal), m.NoveltyScore, m.NearestDuplicate
			row.NearestWorld, row.NormalizedFingerprint = sp(m.NearestWorld), sp(m.NormalizedFingerprint)
			if m.NoveltyScore != nil {
				novelties = append(novelties, *m.NoveltyScore)
			}
			if m.Missing > 0 || m.CollectionFailed > 0 || m.FailedFetches > 0 || (m.MinCoveragePct != nil && *m.MinCoveragePct < c.Controller.TelemetryGates.MinCoveragePctInclude) {
				t.TelemetryFailureCount++
			}
		}
		row.OutcomeClass = ClassStopped
		if gs.ClosedRec != nil {
			row.OutcomeClass = gs.ClosedRec.OutcomeClass
			if gs.ClosedRec.GenerationSumsSHA256 != "" {
				row.GenerationSumsSHA256 = sp(gs.ClosedRec.GenerationSumsSHA256)
			}
		}
		if stp, ok := stopOf[g]; ok {
			row.StopRule, row.StopClass, row.StopDetail = sp(string(stp.Rule)), sp(string(stp.Class)), sp(stp.Detail)
		}
		// Outcome counts are over executed generations with an admission.
		if gs.Admission != nil && gs.DQ != nil {
			dr, dp, dc := dist(t.RegimeDistribution, cell.Regime), dist(t.ProfileDistribution, cell.LoadProfile), dist(t.CellDistribution, row.Cell)
			bump := func(f func(*Distribution)) { f(dr); f(dp); f(dc) }
			switch {
			case gs.Admission.Disposition == "NOT_TRAINABLE":
				t.NotTrainable.Count++
				t.Exclude.Count++
				bump(func(d *Distribution) { d.NotTrainable++; d.Exclude++ })
			case gs.DQ.Fitness == "INCLUDE":
				t.Include.Count++
				bump(func(d *Distribution) { d.Include++ })
			case gs.DQ.Fitness == "REVIEW":
				t.Review.Count++
				bump(func(d *Distribution) { d.Review++ })
			case gs.DQ.Fitness == "EXCLUDE":
				t.Exclude.Count++
				t.TrainableExclude.Count++
				bump(func(d *Distribution) { d.Exclude++ })
			}
			switch row.OutcomeClass {
			case ClassReviewContinue:
				consecR++
				consecNT = 0
			case ClassNotTrainableContinue:
				consecNT++
				consecR = 0
			default:
				consecR, consecNT = 0, 0
			}
			t.MaxConsecutiveReview = max(t.MaxConsecutiveReview, consecR)
			t.MaxConsecutiveNotTrainable = max(t.MaxConsecutiveNotTrainable, consecNT)
		}
		if gs.Outcome == OutcomeAccepted || gs.Outcome == OutcomeSkipped {
			t.ClosedAccepted++
		} else {
			t.ClosedStopped++
		}
		sc.Generations = append(sc.Generations, row)
	}
	for _, stp := range st.Stops {
		switch stp.Class {
		case ClassAbort:
			t.AbortCount++
		case ClassPause:
			t.PauseCount++
		case ClassReview:
			t.ReviewStopCount++
		}
		switch stp.Rule {
		case H08, H09:
			t.CleanupFailureCount++
		case H10, H11, H12:
			t.ArchiveFailureCount++
		case H01, H02, H04, H05:
			t.SelectorFailureCount++
		case H03:
			t.ProvenanceFailureCount++
		case H24, H25, H27:
			t.InfrastructureFailureCount++
		case H16:
			t.ScientificVerdictRewrites++
		case H17:
			t.BlindZeroFillCount++
		case H34:
			t.NearDuplicateCount++
		case H18, H19:
			t.TelemetryFailureCount++
		}
	}
	rate := func(n int) *float64 {
		if t.ExecutedGenerations == 0 {
			return nil
		}
		v := float64(n) / float64(t.ExecutedGenerations)

		return &v
	}
	for _, cr := range []*CountRate{&t.Include, &t.Review, &t.Exclude, &t.NotTrainable, &t.TrainableExclude} {
		cr.Rate = rate(cr.Count)
	}
	share := func(m map[string]*Distribution) *float64 {
		if t.Include.Count == 0 {
			return nil
		}
		best := 0
		for _, d := range m {
			best = max(best, d.Include)
		}
		v := float64(best) / float64(t.Include.Count)

		return &v
	}
	t.MaxRegimeShare, t.MaxProfileShare = share(t.RegimeDistribution), share(t.ProfileDistribution)
	t.NoveltyDistribution = noveltyDistribution(novelties)
	sc.Totals = t
	sc.Acceptance = EvaluateAcceptance(c, sc, st, final)

	return sc, nil
}

func maxPhaseReached(entries []Entry, g int64) int {
	best := 0
	for _, e := range entries {
		if e.Generation == g {
			if p, ok := kindPhase[e.Kind]; ok && phaseOrder[p] > best {
				best = phaseOrder[p]
			}
		}
	}

	return best
}

func noveltyDistribution(v []float64) map[string]any {
	out := map[string]any{"n": len(v)}
	if len(v) == 0 {
		return out
	}
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	q := func(p float64) float64 { return s[int(math.Round(p*float64(len(s)-1)))] }
	out["min"], out["p10"], out["p50"], out["p90"], out["max"] = s[0], q(0.1), q(0.5), q(0.9), s[len(s)-1]
	buckets := []struct {
		name   string
		lo, hi float64
	}{{"[0,0.02)", 0, 0.02}, {"[0.02,0.1)", 0.02, 0.1}, {"[0.1,0.2)", 0.1, 0.2}, {"[0.2,0.4)", 0.2, 0.4}, {"[0.4,1]", 0.4, 1.0000001}}
	h := map[string]int{}
	for _, x := range s {
		for _, b := range buckets {
			if x >= b.lo && x < b.hi {
				h[b.name]++
			}
		}
	}
	out["histogram"] = h

	return out
}

// Acceptance verdicts.
const (
	VerdictGreenComplete   = "GREEN_COMPLETE"
	VerdictGreenWithReview = "GREEN_WITH_REVIEW"
	VerdictRedAborted      = "RED_ABORTED"
	VerdictInProgress      = "IN_PROGRESS"
)

// EvaluateAcceptance applies the sealed acceptance levels. Before final
// closure it reports IN_PROGRESS (or RED_ABORTED once an abort exists).
func EvaluateAcceptance(c campaign.SelectorConfigV2, sc Scorecard, st *State, final bool) Acceptance {
	a := Acceptance{Evaluated: final, CriteriaVersion: CriteriaVersion, FailedCriteria: []string{}}
	t := sc.Totals
	integrity := t.AbortCount + t.ScientificVerdictRewrites + t.BlindZeroFillCount + t.ProvenanceFailureCount + t.ExactDuplicateCount + t.NearDuplicateCount
	if st.Aborted || integrity > 0 {
		a.Verdict, a.FailedCriteria = VerdictRedAborted, []string{fmt.Sprintf("integrity counters %d (aborts %d)", integrity, t.AbortCount)}

		return a
	}
	if !final {
		a.Verdict = VerdictInProgress

		return a
	}
	check := func(l campaign.AcceptanceLevelV2) []string {
		var f []string
		fail := func(format string, args ...any) { f = append(f, fmt.Sprintf(format, args...)) }
		rate := func(cr CountRate) float64 {
			if cr.Rate == nil {
				return 0
			}

			return *cr.Rate
		}
		if l.AllPrimaryClosed && st.LastClosed() < int64(c.Bounds.TargetEpisodes) {
			fail("primary schedule closed through G%d of G%d", st.LastClosed(), c.Bounds.TargetEpisodes)
		}
		if t.ExecutedGenerations < l.ExecutedMin {
			fail("executed %d < %d", t.ExecutedGenerations, l.ExecutedMin)
		}
		if rate(t.Include) < l.IncludeRateMin {
			fail("INCLUDE rate %.3f < %.2f", rate(t.Include), l.IncludeRateMin)
		}
		if rate(t.Review) > l.ReviewRateMax {
			fail("REVIEW rate %.3f > %.2f", rate(t.Review), l.ReviewRateMax)
		}
		if rate(t.NotTrainable) > l.NotTrainableRateMax {
			fail("NOT_TRAINABLE rate %.3f > %.2f", rate(t.NotTrainable), l.NotTrainableRateMax)
		}
		if t.TrainableExclude.Count > l.TrainableExcludeMax {
			fail("TRAINABLE+EXCLUDE %d > %d", t.TrainableExclude.Count, l.TrainableExcludeMax)
		}
		for _, r := range c.Regimes.Eligible {
			if d := t.RegimeDistribution[r]; d == nil || d.Include < l.IncludePerRegimeMin {
				fail("regime %s INCLUDE below %d", r, l.IncludePerRegimeMin)
			}
		}
		for p, min := range l.IncludePerProfileMin {
			if d := t.ProfileDistribution[p]; d == nil || d.Include < min {
				fail("profile %s INCLUDE below %d", p, min)
			}
		}
		if l.IncludePerRequiredCellMin > 0 {
			for _, cell := range c.Schedule[:c.Bounds.TargetEpisodes] {
				if !c.IsRequiredProfile(cell.LoadProfile) {
					continue
				}
				k := cell.Regime + "/" + cell.LoadProfile
				if d := t.CellDistribution[k]; d == nil || d.Include < l.IncludePerRequiredCellMin {
					fail("required cell %s INCLUDE below %d", k, l.IncludePerRequiredCellMin)
				}
			}
		}
		if t.MaxRegimeShare != nil && *t.MaxRegimeShare > l.MaxRegimeShareOfInclude {
			fail("max regime share %.3f > %.2f", *t.MaxRegimeShare, l.MaxRegimeShareOfInclude)
		}
		if t.MaxProfileShare != nil && *t.MaxProfileShare > l.MaxProfileShareOfInclude {
			fail("max profile share %.3f > %.2f", *t.MaxProfileShare, l.MaxProfileShareOfInclude)
		}
		if t.CleanupFailureCount > l.CleanupFailureMax || t.ArchiveFailureCount > l.ArchiveFailureMax ||
			t.TelemetryFailureCount > l.TelemetryFailureMax || t.InfrastructureFailureCount > l.InfrastructureFailureMax {
			fail("failures cleanup %d archive %d telemetry %d infrastructure %d exceed %d/%d/%d/%d", t.CleanupFailureCount, t.ArchiveFailureCount,
				t.TelemetryFailureCount, t.InfrastructureFailureCount, l.CleanupFailureMax, l.ArchiveFailureMax, l.TelemetryFailureMax, l.InfrastructureFailureMax)
		}
		if st.Unresolved != nil && l.UnresolvedStopsMax == 0 {
			fail("unresolved stop %s", st.Unresolved.Rule)
		}
		sort.Strings(f)

		return f
	}
	if f := check(c.Controller.Acceptance.GreenComplete); len(f) == 0 {
		a.Verdict = VerdictGreenComplete

		return a
	}
	if f := check(c.Controller.Acceptance.GreenWithReview); len(f) == 0 {
		a.Verdict = VerdictGreenWithReview

		return a
	}
	a.Verdict, a.FailedCriteria = VerdictRedAborted, check(c.Controller.Acceptance.GreenWithReview)

	return a
}
