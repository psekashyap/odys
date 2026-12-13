package factory

import (
	"errors"
	"fmt"
	"math"
	"sort"

	"github.com/psekashyap/odys/arena/internal/dataset"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// ErrInvalidLoadRecord reports malformed load-qualification input: a world
// with no v4 load profile, a request that is not its own derivation, or an
// observation outside its domain. It is an input error, never a
// qualification outcome.
var ErrInvalidLoadRecord = errors.New("factory: invalid load profile record")

// LoadQualified is the explicit LOAD_PROFILE_QUALIFIED outcome.
type LoadQualified string

const (
	LoadQualifiedYes LoadQualified = "YES"
	LoadQualifiedNo  LoadQualified = "NO"
)

// LoadQualificationReason names one unmet criterion.
type LoadQualificationReason string

const (
	LoadReasonTargetExceedsSafePeak   LoadQualificationReason = worldgen.LoadProfileCapacityReason
	LoadReasonEffectiveLoadMissing    LoadQualificationReason = "EFFECTIVE_LOAD_MISSING"
	LoadReasonShapeNotRealized        LoadQualificationReason = "SHAPE_NOT_REALIZED"
	LoadReasonEffectiveRateBelow      LoadQualificationReason = "EFFECTIVE_RATE_BELOW_TARGET"
	LoadReasonEffectiveBurstBelow     LoadQualificationReason = "EFFECTIVE_BURST_BELOW_TARGET"
	LoadReasonObservedRPSMissing      LoadQualificationReason = "OBSERVED_RPS_MISSING"
	LoadReasonObservedRPSBelow        LoadQualificationReason = "OBSERVED_RPS_BELOW_TARGET"
	LoadReasonObservedRPSAbove        LoadQualificationReason = "OBSERVED_RPS_ABOVE_PROFILE"
	LoadReasonConcurrencyMissing      LoadQualificationReason = "OBSERVED_CONCURRENCY_MISSING"
	LoadReasonConcurrencyAbove        LoadQualificationReason = "OBSERVED_CONCURRENCY_ABOVE_TARGET"
	LoadReasonErrorRatioMissing       LoadQualificationReason = "OBSERVED_INGRESS_ERROR_RATIO_MISSING"
	LoadReasonNotHealthyErrors        LoadQualificationReason = "INGRESS_ERRORS_NOT_HEALTHY"
	LoadReasonNotHealthyCPU           LoadQualificationReason = "CPU_PRESSURE_NOT_HEALTHY"
	LoadReasonNotHealthyMemory        LoadQualificationReason = "MEMORY_PRESSURE_NOT_HEALTHY"
	LoadReasonBurstMissing            LoadQualificationReason = "OBSERVED_BURST_SHAPE_MISSING"
	LoadReasonBurstNotRealized        LoadQualificationReason = "BURST_SHAPE_NOT_REALIZED"
	LoadReasonQueuePressureMissing    LoadQualificationReason = "OBSERVED_QUEUE_PRESSURE_MISSING"
	LoadReasonQueuePressureBelow      LoadQualificationReason = "QUEUE_PRESSURE_BELOW_PROFILE"
	LoadReasonQueuePressureNotHealthy LoadQualificationReason = "QUEUE_PRESSURE_NOT_HEALTHY"
	LoadReasonDBPressureMissing       LoadQualificationReason = "OBSERVED_DB_PRESSURE_MISSING"
	LoadReasonDBPressureBelow         LoadQualificationReason = "DB_PRESSURE_BELOW_PROFILE"
	LoadReasonDBPressureNotHealthy    LoadQualificationReason = "DB_PRESSURE_NOT_HEALTHY"
)

// Dataset quality contract v1 load criteria. The evidence a profile needs
// is profile-specific; telemetry that is unavailable and unrelated to the
// profile's claim (CPU and memory pressure, which no collector captures)
// is recorded MISSING and never makes a profile unqualifiable -- but when
// it IS observed and unhealthy it fails the profile.
//
//	every profile   observed rps within [0.8, 1.10] x the expected mean;
//	                observed concurrency <= target concurrency;
//	                observed ingress error ratio <= MaxHealthyIngressErrorRatio
//	HEALTHY_BURST   + observed burst excess >= MinBurstExcessFraction x
//	                the requested (peak - base) / base
//	QUEUE_PRESSURE  + observed queue pressure >= MinQueuePressureFraction x
//	                the model-predicted pressure, <= MaxHealthyPressure
//	DB_PRESSURE     + observed datastore pressure >= MinDBPressure,
//	                <= MaxHealthyPressure
const (
	// LoadRealizationMinFraction is the admission load-realization floor
	// (dataset.MinRealizedLoadFraction): the observed rate must reach this
	// fraction of the profile's expected mean rate.
	LoadRealizationMinFraction = dataset.MinRealizedLoadFraction
	// LoadRealizationMaxFraction bounds the observed rate from above: a
	// LOW episode that actually ran at the NORMAL rate is not LOW. The
	// driver never offers more than its exact schedule
	// (arrival.Plan.ArrivalsBy) and the ingress receives no other request,
	// so the only excess is counter quantization -- at most 2/N with N >=
	// worldgen.MinObservationWindowRequests, i.e. <= 2.5% -- plus catch-up
	// after a stall. 1.10 covers both and keeps the tier bands disjoint:
	// LOW [0.200, 0.275] P, NORMAL [0.40, 0.55] P, HIGH [0.60, 0.825] P.
	// (1.25 let NORMAL's band [0.40, 0.625] P overlap HIGH's from 0.60 P.)
	LoadRealizationMaxFraction = 1.10
	// MaxHealthyPressure is the most CPU, memory, queue or datastore
	// pressure (a [0,1] utilization) a healthy profile may show.
	MaxHealthyPressure = 0.90
	// MaxHealthyIngressErrorRatio is the largest share of non-2xx/3xx
	// responses at the world's ingress a healthy execution may show.
	MaxHealthyIngressErrorRatio = 0.01
	// MinBurstExcessFraction: a burst split evenly across two metric steps
	// shows half its excess, so the observed excess must reach 0.4 of the
	// requested one.
	MinBurstExcessFraction = 0.4
	// MinQueuePressureFraction: the observed queue pressure must reach half
	// the capacity model's prediction at the target rate.
	MinQueuePressureFraction = 0.5
	// MinDBPressure is the least contention-row occupancy (N/(1+N)) a
	// datastore-pressure profile must show. Provisional until calibrated by
	// a live canary.
	MinDBPressure = 0.05
)

// LoadCapacityAssessment is the static, deterministic capacity verdict on
// the requested rate, from the same request amplification model the
// generator and the runtime traffic policy use.
type LoadCapacityAssessment struct {
	SafePeakMilliRPS      int64  `json:"safe_peak_milli_rps"`
	RequestedPeakMilliRPS int64  `json:"requested_peak_milli_rps"`
	LimitingCause         string `json:"limiting_cause"`
	CapacityAdmitsTarget  bool   `json:"capacity_admits_target"`
}

// EffectiveLoad is the arrival process the deployed traffic driver was
// actually configured with after the runtime capacity policy (liveworld
// EpisodeTraffic / qualification traffic decision).
//
// Rates are exact thousandths of a request per second.
type EffectiveLoad struct {
	EffectiveMilliRPS        int64   `json:"effective_milli_rps"`
	EffectivePeakMilliRPS    int64   `json:"effective_peak_milli_rps"`
	EffectiveShape           string  `json:"effective_shape"`
	EffectiveBurstMultiplier float64 `json:"effective_burst_multiplier"`
}

// ObservedLoad is the achieved runtime load. Every field is a pointer: nil
// is MISSING or NOT_APPLICABLE (serialized as null), never zero. Queue and
// datastore pressure and the error ratio are fractions in [0,1].
type ObservedLoad struct {
	ObservedRPS         *float64 `json:"observed_rps"`
	ObservedConcurrency *float64 `json:"observed_concurrency"`
	// ObservedCPUPressure / ObservedMemoryPressure are the worst world
	// workload's limit saturation (peak CPU rate / CPU limit, peak working
	// set / memory limit): >= 0, and above 1 when a workload was measured
	// beyond its limit -- never clamped. Null when no world workload
	// declares that limit, or when it is unknown.
	ObservedCPUPressure    *float64 `json:"observed_cpu_pressure"`
	ObservedMemoryPressure *float64 `json:"observed_memory_pressure"`
	ObservedQueuePressure  *float64 `json:"observed_queue_pressure"`
	ObservedDBPressure     *float64 `json:"observed_db_pressure"`
	// ObservedIngressErrorRatio is the share of the ingress responses that
	// were not 2xx/3xx: the healthy-execution evidence.
	ObservedIngressErrorRatio *float64 `json:"observed_ingress_error_ratio"`
	// ObservedBurstExcess estimates (peak - base) / base of the arrival
	// process from the ingress counter's per-step rates; burst-shaped
	// profiles only.
	ObservedBurstExcess *float64 `json:"observed_burst_excess"`
}

// LoadProfileRecord is requested, effective and achieved load, kept apart,
// and the explicit qualification outcome. A requested profile is never
// evidence of itself: LoadProfileQualified is YES only when every criterion
// of the profile is met by effective configuration and observation.
type LoadProfileRecord struct {
	Contract             string                      `json:"dataset_quality_contract"`
	Requested            worldgen.LoadProfileRequest `json:"requested"`
	Capacity             LoadCapacityAssessment      `json:"capacity"`
	Effective            *EffectiveLoad              `json:"effective"`
	Observed             ObservedLoad                `json:"observed"`
	LoadProfileQualified LoadQualified               `json:"load_profile_qualified"`
	Reasons              []LoadQualificationReason   `json:"reasons"`
}

// AssessLoadCapacity statically assesses a v4 world's requested load. It
// is worldgen.AssessLoadProfileCapacity: the live capacity preflight and
// this qualification read one assessment and can never disagree.
func AssessLoadCapacity(world worldgen.WorldSpec) (LoadCapacityAssessment, error) {
	c, err := worldgen.AssessLoadProfileCapacity(world)
	if err != nil {
		return LoadCapacityAssessment{}, fmt.Errorf("%w: %v", ErrInvalidLoadRecord, err)
	}

	return LoadCapacityAssessment{
		SafePeakMilliRPS:      c.SafePeakMilliRPS,
		RequestedPeakMilliRPS: c.RequestedPeakMilliRPS,
		LimitingCause:         c.LimitingCause,
		CapacityAdmitsTarget:  c.Admitted,
	}, nil
}

// ExpectedMeanRPS is the exact long-run mean arrival rate of the request's
// arrival plan (0 for a request with no plan).
func ExpectedMeanRPS(r worldgen.LoadProfileRequest) float64 {
	plan, err := r.ArrivalPlan()
	if err != nil {
		return 0
	}

	return plan.MeanRPS()
}

// RequestedBurstExcess is the request's (peak - base) / base; 0 for a
// steady request.
func RequestedBurstExcess(r worldgen.LoadProfileRequest) float64 {
	if r.TargetMilliRPS < 1 || r.TargetPeakMilliRPS <= r.TargetMilliRPS {
		return 0
	}

	return float64(r.TargetPeakMilliRPS-r.TargetMilliRPS) / float64(r.TargetMilliRPS)
}

// QualifyLoadProfile decides LOAD_PROFILE_QUALIFIED for one episode of a v4
// world. effective may be nil (the driver configuration is unknown); a nil
// observation is MISSING. Missing evidence the profile needs never
// qualifies; missing evidence it does not need is recorded and ignored.
func QualifyLoadProfile(world worldgen.WorldSpec, effective *EffectiveLoad, observed ObservedLoad) (LoadProfileRecord, error) {
	if world.LoadProfile == nil {
		return LoadProfileRecord{}, fmt.Errorf("%w: world carries no v4 load profile", ErrInvalidLoadRecord)
	}
	req := *world.LoadProfile
	if err := req.Validate(); err != nil {
		return LoadProfileRecord{}, fmt.Errorf("%w: %v", ErrInvalidLoadRecord, err)
	}
	// An ineligible pair has no target: there is nothing to qualify, and it
	// never ran as a Factory-v4 profile.
	if !req.Eligible() {
		return LoadProfileRecord{}, fmt.Errorf("%w: %s is %s (%s)", ErrInvalidLoadRecord, req.Profile, req.Eligibility, req.IneligibleReason)
	}
	capacity, err := AssessLoadCapacity(world)
	if err != nil {
		return LoadProfileRecord{}, err
	}
	if err := observed.validate(); err != nil {
		return LoadProfileRecord{}, err
	}

	reasons := map[LoadQualificationReason]bool{}
	add := func(r LoadQualificationReason) { reasons[r] = true }

	if !capacity.CapacityAdmitsTarget {
		add(LoadReasonTargetExceedsSafePeak)
	}

	if effective == nil {
		add(LoadReasonEffectiveLoadMissing)
	} else {
		if effective.EffectiveShape != req.Shape {
			add(LoadReasonShapeNotRealized)
		}
		if effective.EffectiveMilliRPS < req.TargetMilliRPS {
			add(LoadReasonEffectiveRateBelow)
		}
		if effective.EffectivePeakMilliRPS < req.TargetPeakMilliRPS {
			add(LoadReasonEffectiveBurstBelow)
		}
	}

	// Base evidence: every profile.
	mean := ExpectedMeanRPS(req)
	switch o := observed.ObservedRPS; {
	case o == nil:
		add(LoadReasonObservedRPSMissing)
	case *o < LoadRealizationMinFraction*mean:
		add(LoadReasonObservedRPSBelow)
	case *o > LoadRealizationMaxFraction*mean:
		add(LoadReasonObservedRPSAbove)
	}
	switch o := observed.ObservedConcurrency; {
	case o == nil:
		add(LoadReasonConcurrencyMissing)
	case *o > float64(req.TargetConcurrency):
		add(LoadReasonConcurrencyAbove)
	}
	switch o := observed.ObservedIngressErrorRatio; {
	case o == nil:
		add(LoadReasonErrorRatioMissing)
	case *o > MaxHealthyIngressErrorRatio:
		add(LoadReasonNotHealthyErrors)
	}
	// Resource pressure is a guard when observed, never a requirement.
	if v := observed.ObservedCPUPressure; v != nil && *v > MaxHealthyPressure {
		add(LoadReasonNotHealthyCPU)
	}
	if v := observed.ObservedMemoryPressure; v != nil && *v > MaxHealthyPressure {
		add(LoadReasonNotHealthyMemory)
	}

	// Profile-specific evidence.
	if excess := RequestedBurstExcess(req); excess > 0 {
		switch o := observed.ObservedBurstExcess; {
		case o == nil:
			add(LoadReasonBurstMissing)
		case *o < MinBurstExcessFraction*excess:
			add(LoadReasonBurstNotRealized)
		}
	}
	switch v := observed.ObservedQueuePressure; {
	case req.RequiresAsyncQueues && v == nil:
		add(LoadReasonQueuePressureMissing)
	case req.RequiresAsyncQueues && *v < MinQueuePressureFraction*req.PredictedQueuePressure:
		add(LoadReasonQueuePressureBelow)
	case v != nil && *v > MaxHealthyPressure:
		add(LoadReasonQueuePressureNotHealthy)
	}
	switch v := observed.ObservedDBPressure; {
	case req.RequiresReachablePostgres && v == nil:
		add(LoadReasonDBPressureMissing)
	case req.RequiresReachablePostgres && *v < MinDBPressure:
		add(LoadReasonDBPressureBelow)
	case v != nil && *v > MaxHealthyPressure:
		add(LoadReasonDBPressureNotHealthy)
	}

	rec := LoadProfileRecord{
		Contract:             DatasetQualityContract,
		Requested:            req,
		Capacity:             capacity,
		Observed:             observed.clone(),
		LoadProfileQualified: LoadQualifiedYes,
		Reasons:              []LoadQualificationReason{},
	}
	if effective != nil {
		e := *effective
		rec.Effective = &e
	}
	for r := range reasons {
		rec.Reasons = append(rec.Reasons, r)
	}
	sort.Slice(rec.Reasons, func(i, j int) bool { return rec.Reasons[i] < rec.Reasons[j] })
	if len(rec.Reasons) > 0 {
		rec.LoadProfileQualified = LoadQualifiedNo
	}

	return rec, nil
}

// Validate checks a record's internal consistency: YES exactly when no
// criterion failed, and never without the base evidence.
func (r LoadProfileRecord) Validate() error {
	if r.Contract != DatasetQualityContract {
		return fmt.Errorf("%w: dataset_quality_contract %q", ErrInvalidLoadRecord, r.Contract)
	}
	switch r.LoadProfileQualified {
	case LoadQualifiedYes:
		if len(r.Reasons) != 0 {
			return fmt.Errorf("%w: LOAD_PROFILE_QUALIFIED=YES with failed criteria %v", ErrInvalidLoadRecord, r.Reasons)
		}
		o := r.Observed
		if r.Effective == nil || o.ObservedRPS == nil || o.ObservedConcurrency == nil || o.ObservedIngressErrorRatio == nil {
			return fmt.Errorf("%w: LOAD_PROFILE_QUALIFIED=YES without effective load and base evidence", ErrInvalidLoadRecord)
		}
	case LoadQualifiedNo:
		if len(r.Reasons) == 0 {
			return fmt.Errorf("%w: LOAD_PROFILE_QUALIFIED=NO without a reason", ErrInvalidLoadRecord)
		}
	default:
		return fmt.Errorf("%w: load_profile_qualified %q", ErrInvalidLoadRecord, r.LoadProfileQualified)
	}
	if err := r.Requested.Validate(); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidLoadRecord, err)
	}

	return r.Observed.validate()
}

func (o ObservedLoad) validate() error {
	check := func(name string, v *float64, upper float64) error {
		if v == nil {
			return nil
		}
		if math.IsNaN(*v) || math.IsInf(*v, 0) || *v < 0 || *v > upper {
			return fmt.Errorf("%w: %s %v outside [0,%v]", ErrInvalidLoadRecord, name, *v, upper)
		}

		return nil
	}
	for _, c := range []struct {
		name  string
		v     *float64
		upper float64
	}{
		{"observed_rps", o.ObservedRPS, math.MaxFloat64},
		{"observed_concurrency", o.ObservedConcurrency, math.MaxFloat64},
		{"observed_cpu_pressure", o.ObservedCPUPressure, math.MaxFloat64},
		{"observed_memory_pressure", o.ObservedMemoryPressure, math.MaxFloat64},
		{"observed_queue_pressure", o.ObservedQueuePressure, 1},
		{"observed_db_pressure", o.ObservedDBPressure, 1},
		{"observed_ingress_error_ratio", o.ObservedIngressErrorRatio, 1},
		{"observed_burst_excess", o.ObservedBurstExcess, math.MaxFloat64},
	} {
		if err := check(c.name, c.v, c.upper); err != nil {
			return err
		}
	}

	return nil
}

func (o ObservedLoad) clone() ObservedLoad {
	cp := func(v *float64) *float64 {
		if v == nil {
			return nil
		}
		x := *v

		return &x
	}

	return ObservedLoad{
		ObservedRPS:               cp(o.ObservedRPS),
		ObservedConcurrency:       cp(o.ObservedConcurrency),
		ObservedCPUPressure:       cp(o.ObservedCPUPressure),
		ObservedMemoryPressure:    cp(o.ObservedMemoryPressure),
		ObservedQueuePressure:     cp(o.ObservedQueuePressure),
		ObservedDBPressure:        cp(o.ObservedDBPressure),
		ObservedIngressErrorRatio: cp(o.ObservedIngressErrorRatio),
		ObservedBurstExcess:       cp(o.ObservedBurstExcess),
	}
}
