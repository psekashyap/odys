package factory

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// eligible accepts a generated world whose requested profile is eligible
// at a safe peak of at least minPeak.
func eligible(minPeak int) func(worldgen.Bundle) bool {
	return func(b worldgen.Bundle) bool {
		r := b.World.LoadProfile

		return r != nil && r.Eligible() && r.SafePeakMilliRPS >= int64(minPeak)*1000
	}
}

// achieved is the base evidence of an episode that carried its request:
// the expected mean rate, in-flight well under the ceiling, no ingress
// errors -- and no CPU or memory evidence at all, as live.
func achieved(r worldgen.LoadProfileRequest) ObservedLoad {
	return ObservedLoad{
		ObservedRPS:               f64(ExpectedMeanRPS(r)),
		ObservedConcurrency:       f64(float64(r.TargetConcurrency) / 4),
		ObservedIngressErrorRatio: f64(0),
	}
}

func effectiveOf(r worldgen.LoadProfileRequest) *EffectiveLoad {
	return &EffectiveLoad{EffectiveMilliRPS: r.TargetMilliRPS, EffectivePeakMilliRPS: r.TargetPeakMilliRPS, EffectiveShape: r.Shape, EffectiveBurstMultiplier: r.BurstMultiplier}
}

func hasReason(rec LoadProfileRecord, r LoadQualificationReason) bool {
	for _, x := range rec.Reasons {
		if x == r {
			return true
		}
	}

	return false
}

// B: a valid NORMAL episode qualifies on its base evidence alone; CPU and
// memory pressure, which nothing collects, stay MISSING (null) and are not
// required.
func TestValidNormalEpisodeQualifiesWithoutResourcePressure(t *testing.T) {
	w := generateWorld(t, 41001, "small_sparse", worldgen.LoadProfileHealthyNormal, eligible(4)).World
	req := *w.LoadProfile
	rec, err := QualifyLoadProfile(w, effectiveOf(req), achieved(req))
	if err != nil {
		t.Fatal(err)
	}
	if rec.LoadProfileQualified != LoadQualifiedYes || len(rec.Reasons) != 0 || rec.Validate() != nil {
		t.Fatalf("a valid NORMAL episode without CPU/memory evidence: %+v", rec)
	}
	if rec.Observed.ObservedCPUPressure != nil || rec.Observed.ObservedMemoryPressure != nil {
		t.Fatal("missing CPU/memory pressure became a value")
	}
	raw, _ := json.Marshal(rec)
	for _, want := range []string{`"observed_cpu_pressure":null`, `"observed_memory_pressure":null`} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("record lacks %s: %s", want, raw)
		}
	}

	// Observed and unhealthy, resource pressure still fails the profile.
	hot := achieved(req)
	hot.ObservedCPUPressure = f64(0.95)
	rec, _ = QualifyLoadProfile(w, effectiveOf(req), hot)
	if rec.LoadProfileQualified != LoadQualifiedNo || !hasReason(rec, LoadReasonNotHealthyCPU) {
		t.Fatalf("observed unhealthy CPU: %+v", rec)
	}
	// An observed zero is a measurement, not missing.
	cold := achieved(req)
	cold.ObservedCPUPressure, cold.ObservedMemoryPressure = f64(0), f64(0)
	rec, _ = QualifyLoadProfile(w, effectiveOf(req), cold)
	if rec.LoadProfileQualified != LoadQualifiedYes || *rec.Observed.ObservedCPUPressure != 0 {
		t.Fatalf("observed zero CPU: %+v", rec)
	}
}

// The base evidence every profile needs, and the profile-specific evidence
// the burst and pressure profiles need, each fail qualification when
// missing or not realized.
func TestLoadQualificationRequiresProfileSpecificEvidence(t *testing.T) {
	normal := generateWorld(t, 41001, "small_sparse", worldgen.LoadProfileHealthyNormal, eligible(4)).World
	burst := generateWorld(t, 41001, "small_sparse", worldgen.LoadProfileHealthyBurst, eligible(10)).World
	queue := generateWorld(t, 41001, "small_sparse", worldgen.LoadProfileHealthyQueuePressure, eligible(5)).World
	db := generateWorld(t, 41001, "small_sparse", worldgen.LoadProfileHealthyDBPressure, eligible(5)).World
	nr, br, qr := *normal.LoadProfile, *burst.LoadProfile, *queue.LoadProfile

	with := func(r worldgen.LoadProfileRequest, mutate func(*ObservedLoad)) ObservedLoad {
		o := achieved(r)
		mutate(&o)

		return o
	}
	burstOK := func(o *ObservedLoad) { o.ObservedBurstExcess = f64(RequestedBurstExcess(br)) }
	queueOK := func(o *ObservedLoad) { o.ObservedQueuePressure = f64(qr.PredictedQueuePressure) }
	dbOK := func(o *ObservedLoad) { o.ObservedDBPressure = f64(0.2) }

	for _, tc := range []struct {
		name  string
		world worldgen.WorldSpec
		obs   ObservedLoad
		want  LoadQualificationReason
	}{
		{"no observed rps", normal, with(nr, func(o *ObservedLoad) { o.ObservedRPS = nil }), LoadReasonObservedRPSMissing},
		{"no observed concurrency", normal, with(nr, func(o *ObservedLoad) { o.ObservedConcurrency = nil }), LoadReasonConcurrencyMissing},
		{"no ingress error ratio", normal, with(nr, func(o *ObservedLoad) { o.ObservedIngressErrorRatio = nil }), LoadReasonErrorRatioMissing},
		{"ingress errors", normal, with(nr, func(o *ObservedLoad) { o.ObservedIngressErrorRatio = f64(0.05) }), LoadReasonNotHealthyErrors},
		{"under-realized rate", normal, with(nr, func(o *ObservedLoad) { o.ObservedRPS = f64(0.5 * (float64(nr.TargetMilliRPS) / 1000)) }), LoadReasonObservedRPSBelow},
		{"over-realized rate", normal, with(nr, func(o *ObservedLoad) { o.ObservedRPS = f64(2 * (float64(nr.TargetMilliRPS) / 1000)) }), LoadReasonObservedRPSAbove},
		{"concurrency pile-up", normal, with(nr, func(o *ObservedLoad) { o.ObservedConcurrency = f64(float64(nr.TargetConcurrency) + 1) }), LoadReasonConcurrencyAbove},
		{"burst evidence missing", burst, with(br, func(*ObservedLoad) {}), LoadReasonBurstMissing},
		{"flat traffic for a burst", burst, with(br, func(o *ObservedLoad) { o.ObservedBurstExcess = f64(0) }), LoadReasonBurstNotRealized},
		{"queue evidence missing", queue, with(qr, func(*ObservedLoad) {}), LoadReasonQueuePressureMissing},
		{"queue pressure too low", queue, with(qr, func(o *ObservedLoad) { o.ObservedQueuePressure = f64(0.1 * qr.PredictedQueuePressure) }), LoadReasonQueuePressureBelow},
		{"queue pressure unhealthy", queue, with(qr, func(o *ObservedLoad) { o.ObservedQueuePressure = f64(0.95) }), LoadReasonQueuePressureNotHealthy},
		{"db evidence missing", db, with(*db.LoadProfile, func(*ObservedLoad) {}), LoadReasonDBPressureMissing},
		{"db pressure too low", db, with(*db.LoadProfile, func(o *ObservedLoad) { o.ObservedDBPressure = f64(0.01) }), LoadReasonDBPressureBelow},
		{"db pressure unhealthy", db, with(*db.LoadProfile, func(o *ObservedLoad) { o.ObservedDBPressure = f64(0.95) }), LoadReasonDBPressureNotHealthy},
	} {
		rec, err := QualifyLoadProfile(tc.world, effectiveOf(*tc.world.LoadProfile), tc.obs)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if rec.LoadProfileQualified != LoadQualifiedNo || !hasReason(rec, tc.want) || rec.Validate() != nil {
			t.Fatalf("%s: qualified=%s reasons=%v want NO with %s", tc.name, rec.LoadProfileQualified, rec.Reasons, tc.want)
		}
	}

	// With their evidence, each qualifies -- still without CPU/memory.
	for _, tc := range []struct {
		name  string
		world worldgen.WorldSpec
		obs   ObservedLoad
	}{
		{"burst", burst, with(br, burstOK)},
		{"queue pressure", queue, with(qr, queueOK)},
		{"db pressure", db, with(*db.LoadProfile, dbOK)},
	} {
		rec, err := QualifyLoadProfile(tc.world, effectiveOf(*tc.world.LoadProfile), tc.obs)
		if err != nil || rec.LoadProfileQualified != LoadQualifiedYes {
			t.Fatalf("%s with its evidence: %+v %v", tc.name, rec, err)
		}
	}
}

// A requested profile the deployed generator did not run, or a world whose
// capacity no longer admits the recorded request, is never labelled
// achieved; a rewritten request is refused as input.
func TestUnsatisfiedLoadIsNotQualified(t *testing.T) {
	w := generateWorld(t, 41001, "small_sparse", worldgen.LoadProfileHealthyHigh, eligible(4)).World
	req := *w.LoadProfile

	clamped := effectiveOf(req)
	clamped.EffectiveMilliRPS = req.TargetMilliRPS - 1
	rec, err := QualifyLoadProfile(w, clamped, achieved(req))
	if err != nil {
		t.Fatal(err)
	}
	if rec.LoadProfileQualified != LoadQualifiedNo || !hasReason(rec, LoadReasonEffectiveRateBelow) {
		t.Fatalf("clamped HEALTHY_HIGH: %+v", rec)
	}
	if rec.Requested != req {
		t.Fatal("the requested load was not recorded as derived")
	}

	// The world's capacity drifted below the recorded derivation.
	drifted := w
	drifted.Traffic.BaselineUtilizationTarget = w.Traffic.BaselineUtilizationTarget / 10
	rec, err = QualifyLoadProfile(drifted, effectiveOf(req), achieved(req))
	if err != nil {
		t.Fatal(err)
	}
	if rec.LoadProfileQualified != LoadQualifiedNo || !hasReason(rec, LoadReasonTargetExceedsSafePeak) {
		t.Fatalf("drifted capacity: %+v", rec)
	}

	raised := w
	r := req
	r.TargetMilliRPS++
	raised.LoadProfile = &r
	if _, err := QualifyLoadProfile(raised, effectiveOf(r), achieved(r)); !errors.Is(err, ErrInvalidLoadRecord) {
		t.Fatalf("a rewritten request was qualified: %v", err)
	}

	burst := generateWorld(t, 41001, "small_sparse", worldgen.LoadProfileHealthyBurst, eligible(10)).World
	br := *burst.LoadProfile
	steady := &EffectiveLoad{EffectiveMilliRPS: br.TargetMilliRPS, EffectivePeakMilliRPS: br.TargetMilliRPS, EffectiveShape: "steady", EffectiveBurstMultiplier: 1}
	o := achieved(br)
	o.ObservedBurstExcess = f64(RequestedBurstExcess(br))
	rec, _ = QualifyLoadProfile(burst, steady, o)
	if !hasReason(rec, LoadReasonShapeNotRealized) || !hasReason(rec, LoadReasonEffectiveBurstBelow) {
		t.Fatalf("a burst world driven steady: %+v", rec)
	}
}

func TestRequestedEffectiveAndObservedLoadAreRecordedSeparately(t *testing.T) {
	w := generateWorld(t, 41001, "small_sparse", worldgen.LoadProfileHealthyNormal, eligible(4)).World
	req := *w.LoadProfile
	obs := ObservedLoad{ObservedRPS: f64(9.5), ObservedCPUPressure: f64(0)}
	rec, err := QualifyLoadProfile(w, effectiveOf(req), obs)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(rec)
	s := string(raw)
	for _, want := range []string{
		`"requested":{"load_profile":"HEALTHY_NORMAL"`, `"derivation_rule":"arena.factory.load-target.v2"`, `"evidence_rule":"arena.factory.load-evidence.v1"`,
		fmt.Sprintf(`"safe_peak_milli_rps":%d`, req.SafePeakMilliRPS), fmt.Sprintf(`"target_milli_rps":%d`, req.TargetMilliRPS),
		fmt.Sprintf(`"target_concurrency":%d`, req.TargetConcurrency),
		fmt.Sprintf(`"effective":{"effective_milli_rps":%d`, req.TargetMilliRPS), `"observed_rps":9.5`,
		`"observed_cpu_pressure":0`, `"observed_memory_pressure":null`, `"observed_concurrency":null`,
		`"observed_queue_pressure":null`, `"observed_db_pressure":null`, `"observed_ingress_error_ratio":null`,
		`"load_profile_qualified":"NO"`,
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("record lacks %s:\n%s", want, s)
		}
	}
	*obs.ObservedRPS = 99
	if *rec.Observed.ObservedRPS != 9.5 {
		t.Fatal("record aliases the caller's observation")
	}
	if !reflect.DeepEqual(rec.Requested, *w.LoadProfile) {
		t.Fatal("requested load differs from the world's request")
	}
}

func TestLoadRecordValidationRefusesLies(t *testing.T) {
	w := generateWorld(t, 41001, "small_sparse", worldgen.LoadProfileHealthyNormal, eligible(4)).World
	req := *w.LoadProfile
	yes, err := QualifyLoadProfile(w, effectiveOf(req), achieved(req))
	if err != nil || yes.LoadProfileQualified != LoadQualifiedYes {
		t.Fatalf("setup: %v %+v", err, yes)
	}
	for name, mutate := range map[string]func(*LoadProfileRecord){
		"YES with failed criterion": func(r *LoadProfileRecord) { r.Reasons = []LoadQualificationReason{LoadReasonObservedRPSBelow} },
		"YES without rps":           func(r *LoadProfileRecord) { r.Observed.ObservedRPS = nil },
		"YES without concurrency":   func(r *LoadProfileRecord) { r.Observed.ObservedConcurrency = nil },
		"YES without error ratio":   func(r *LoadProfileRecord) { r.Observed.ObservedIngressErrorRatio = nil },
		"NO without reason":         func(r *LoadProfileRecord) { r.LoadProfileQualified = LoadQualifiedNo },
		"unknown outcome":           func(r *LoadProfileRecord) { r.LoadProfileQualified = "MAYBE" },
		"rewritten request":         func(r *LoadProfileRecord) { r.Requested.TargetMilliRPS++ },
	} {
		lie := yes
		lie.Observed = yes.Observed.clone()
		mutate(&lie)
		if err := lie.Validate(); !errors.Is(err, ErrInvalidLoadRecord) {
			t.Errorf("%s validated: %v", name, err)
		}
	}
}

func TestLoadQualificationRefusesMalformedInput(t *testing.T) {
	if _, err := QualifyLoadProfile(historicalV3World(t), &EffectiveLoad{EffectiveMilliRPS: 1000, EffectivePeakMilliRPS: 1000}, ObservedLoad{}); !errors.Is(err, ErrInvalidLoadRecord) {
		t.Fatalf("historical v3 world qualified a v4 load profile: %v", err)
	}
	// From the executable minimum up NORMAL is always eligible; LOW on a
	// world just above it is INSUFFICIENT_EVIDENCE.
	ineligible := generateWorld(t, 41001, "small_dense", worldgen.LoadProfileHealthyLow, func(b worldgen.Bundle) bool {
		return !b.World.LoadProfile.Eligible()
	}).World
	if _, err := QualifyLoadProfile(ineligible, &EffectiveLoad{EffectiveMilliRPS: 1000, EffectivePeakMilliRPS: 1000}, ObservedLoad{}); !errors.Is(err, ErrInvalidLoadRecord) {
		t.Fatalf("an ineligible pair was qualified: %v", err)
	}
	w := generateWorld(t, 41001, "small_sparse", worldgen.LoadProfileHealthyNormal, eligible(4)).World
	for name, o := range map[string]ObservedLoad{
		"nan rps":      {ObservedRPS: f64(math.NaN())},
		"negative rps": {ObservedRPS: f64(-1)},
		"pressure>1":   {ObservedRPS: f64(3), ObservedQueuePressure: f64(1.5)},
		"inf pressure": {ObservedRPS: f64(3), ObservedDBPressure: f64(math.Inf(1))},
		"error ratio":  {ObservedRPS: f64(3), ObservedIngressErrorRatio: f64(1.2)},
	} {
		if _, err := QualifyLoadProfile(w, effectiveOf(*w.LoadProfile), o); !errors.Is(err, ErrInvalidLoadRecord) {
			t.Errorf("%s: err=%v", name, err)
		}
	}
	// A CPU/memory limit saturation above 1 is a real measurement (a
	// workload beyond its limit), never clamped and never an input error:
	// it fails the healthy profile.
	over := achieved(*w.LoadProfile)
	over.ObservedCPUPressure, over.ObservedMemoryPressure = f64(1.5), f64(1.2)
	rec, err := QualifyLoadProfile(w, effectiveOf(*w.LoadProfile), over)
	if err != nil || rec.LoadProfileQualified != LoadQualifiedNo || *rec.Observed.ObservedCPUPressure != 1.5 {
		t.Fatalf("saturation above 1: %v %+v", err, rec)
	}
	for _, r := range []LoadQualificationReason{LoadReasonNotHealthyCPU, LoadReasonNotHealthyMemory} {
		found := false
		for _, x := range rec.Reasons {
			found = found || x == r
		}
		if !found {
			t.Fatalf("saturation above 1 lacks %s: %v", r, rec.Reasons)
		}
	}
}

func TestExpectedMeanRPSAndBurstExcess(t *testing.T) {
	burst, err := worldgen.DeriveLoadProfile(worldgen.LoadProfileHealthyBurst, 40_000)
	if err != nil {
		t.Fatal(err)
	}
	// base 12, peak 30: mean 12 + 18 x 5/60 = 13.5, excess 1.5.
	if got := ExpectedMeanRPS(burst); math.Abs(got-13.5) > 1e-9 {
		t.Fatalf("burst mean %v", got)
	}
	if got := RequestedBurstExcess(burst); math.Abs(got-1.5) > 1e-9 {
		t.Fatalf("burst excess %v", got)
	}
	normal, _ := worldgen.DeriveLoadProfile(worldgen.LoadProfileHealthyNormal, 40_000)
	if ExpectedMeanRPS(normal) != 20 || RequestedBurstExcess(normal) != 0 {
		t.Fatal("steady mean/excess")
	}

	// Fractional: at a 2.345 rps safe peak the burst is 0.703 -> 1.758
	// rps; its exact mean is (1.758 x 5 + 0.703 x 55) / 60 rps.
	fb, err := worldgen.DeriveLoadProfile(worldgen.LoadProfileHealthyBurst, 2345)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := ExpectedMeanRPS(fb), (1.758*5+0.703*55)/60; math.Abs(got-want) > 1e-12 {
		t.Fatalf("fractional burst mean %v want %v", got, want)
	}
	if got, want := RequestedBurstExcess(fb), 1055.0/703.0; math.Abs(got-want) > 1e-12 {
		t.Fatalf("fractional burst excess %v want %v", got, want)
	}
	low, _ := worldgen.DeriveLoadProfile(worldgen.LoadProfileHealthyLow, 1500)
	if ExpectedMeanRPS(low) != 0.375 {
		t.Fatalf("0.375 rps LOW mean %v", ExpectedMeanRPS(low))
	}
}
