package worldgen

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/traffic"
	"github.com/psekashyap/odys/arena/internal/trafficprofile"
)

// E/A: HEALTHY_BURST derives a genuine burst plan whose base and peak are
// both inside the safe envelope, and it is exactly the arrival process the
// in-cluster driver runs for the world's traffic.json: the derived peak in
// the first 5 s of every minute, the derived base outside it -- for every
// derivation peak at which the burst is eligible.
func TestFactoryV4BurstProfileIsAGenuineBurstPlan(t *testing.T) {
	eligible := 0
	for peak := int64(1000); peak <= 150_000; peak += 61 {
		req, err := DeriveLoadProfile(LoadProfileHealthyBurst, peak)
		if errors.Is(err, ErrLoadProfileIneligible) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		eligible++
		p := min(peak, int64(traffic.MaxRequestsPerSecond)*1000)
		base, burst := p*300/1000, p*750/1000
		if req.TargetMilliRPS != base || req.TargetPeakMilliRPS != burst || burst <= base || burst > peak {
			t.Fatalf("peak %d: burst %d -> %d, want %d -> %d within the safe peak", peak, req.TargetMilliRPS, req.TargetPeakMilliRPS, base, burst)
		}
		if req.BurstMultiplier != float64(burst)/float64(base) || req.BurstExtraRequests < MinBurstExtraRequests {
			t.Fatalf("peak %d: multiplier %v extra %d", peak, req.BurstMultiplier, req.BurstExtraRequests)
		}
		plan, err := req.TrafficProfile()
		if err != nil {
			t.Fatal(err)
		}
		want := trafficprofile.Profile{Kind: trafficprofile.Burst, BaseRPS: float64(base) / 1000, PeakRPS: float64(burst) / 1000,
			BurstDuration: 5 * time.Second, BurstPeriod: 60 * time.Second}
		if plan != want || !IsHealthyLoadProfileTraffic(plan) {
			t.Fatalf("peak %d: burst plan %+v want %+v", peak, plan, want)
		}

		// The world's traffic.json is exactly the arrival plan the driver
		// runs: the exact peak in the first 5 s of every minute, the exact
		// base for the rest.
		cfg := trafficForLoadProfile(req, 0.5)
		raw, _ := json.Marshal(cfg)
		var driver traffic.Config
		if err := json.Unmarshal(raw, &driver); err != nil {
			t.Fatal(err)
		}
		if err := driver.Validate(); err != nil {
			t.Fatal(err)
		}
		got, err := driver.ArrivalPlan()
		if err != nil {
			t.Fatal(err)
		}
		reqPlan, err := req.ArrivalPlan()
		if err != nil || !reflect.DeepEqual(got, reqPlan) || len(got.Segments) != 2 ||
			int64(got.Segments[0].Rate) != burst || got.Segments[0].Duration != 5*time.Second ||
			int64(got.Segments[1].Rate) != base || got.Segments[1].Duration != 55*time.Second {
			t.Fatalf("peak %d: driver plan %+v, request plan %+v", peak, got, reqPlan)
		}
	}
	if eligible == 0 {
		t.Fatal("no eligible burst")
	}

	// The closed set holds exactly the derivable plans.
	if IsHealthyLoadProfileTraffic(trafficprofile.Profile{Kind: trafficprofile.Normal, BaseRPS: 60}) {
		t.Fatal("a NORMAL plan above any derivable target is in the closed set")
	}
	if IsHealthyLoadProfileTraffic(trafficprofile.Profile{Kind: trafficprofile.Normal, BaseRPS: 0.5004}) {
		t.Fatal("a rate that is not a whole number of thousandths is in the closed set")
	}
	if !IsHealthyLoadProfileTraffic(trafficprofile.Profile{Kind: trafficprofile.Normal, BaseRPS: 0.5}) ||
		!IsHealthyLoadProfileTraffic(trafficprofile.Profile{Kind: trafficprofile.Low, BaseRPS: 0.267}) {
		t.Fatal("derivable sub-1-rps plans are missing from the closed set")
	}
	if IsHealthyLoadProfileTraffic(trafficprofile.Profile{Kind: trafficprofile.Low, BaseRPS: 0.25}) {
		t.Fatal("LOW at 0.25 rps is unobservable (INSUFFICIENT_EVIDENCE) and must not be in the closed set")
	}
}

// F/A: every generated eligible request is admitted by construction; a
// request edited after generation -- raised above the safe peak, or
// re-based on another safe peak -- fails closed with the machine-readable
// reason, and an ineligible pair is refused as ineligible.
func TestFactoryV4CapacityAssessmentFailsClosed(t *testing.T) {
	checked := 0
	for seed := int64(41001); seed < 41041; seed++ {
		in := baseGenerationInput(seed, "small_sparse")
		in.LoadProfile = LoadProfileHealthyHigh
		b, err := Generate(in)
		if errors.Is(err, ErrWorldInfeasible) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		req := *b.World.LoadProfile
		c, err := CheckLoadProfileCapacity(b.World)
		if !req.Eligible() {
			if !errors.Is(err, ErrLoadProfileIneligible) || c.Admitted {
				t.Fatalf("seed %d: ineligible pair admitted: %v", seed, err)
			}

			continue
		}
		checked++
		if err != nil || !c.Admitted || c.RequestedPeakMilliRPS != req.TargetPeakMilliRPS || req.TargetPeakMilliRPS > c.SafePeakMilliRPS {
			t.Fatalf("seed %d: generated request not admitted: %+v %v", seed, c, err)
		}

		raised := b.World
		r := req
		r.TargetMilliRPS, r.TargetPeakMilliRPS = c.SafePeakMilliRPS+1, c.SafePeakMilliRPS+1
		raised.LoadProfile = &r
		if _, err := CheckLoadProfileCapacity(raised); !errors.Is(err, ErrLoadProfileCapacityNotAdmitted) ||
			!strings.Contains(err.Error(), LoadProfileCapacityReason) {
			t.Fatalf("seed %d: a raised target was admitted: %v", seed, err)
		}
		rebased := b.World
		r = req
		r.SafePeakMilliRPS = c.SafePeakMilliRPS * 2
		rebased.LoadProfile = &r
		if _, err := CheckLoadProfileCapacity(rebased); !errors.Is(err, ErrLoadProfileCapacityNotAdmitted) {
			t.Fatalf("seed %d: a request derived from another safe peak was admitted: %v", seed, err)
		}
		if *b.World.LoadProfile != req {
			t.Fatal("the assessment rewrote the request")
		}
	}
	if checked == 0 {
		t.Fatal("no eligible HEALTHY_HIGH world")
	}
}

// 12: the complete v4 tuple is the generation identity. The same tuple is
// the same world; any semantically meaningful change of it is a different
// one; execution-only inputs and runtime observations are not part of it.
func TestFactoryV4GenerationIdentity(t *testing.T) {
	base, _ := d6FirstGenerated(t, baseGenerationInput(41001, "small_sparse"), func(b Bundle) bool {
		return b.World.LoadProfile.SafePeakMilliRPS >= 4000
	})
	gen := func(in GenerationInput) Bundle {
		t.Helper()
		b, err := Generate(in)
		if err != nil {
			t.Fatal(err)
		}

		return b
	}
	ref := gen(base)
	if again := gen(base); again.WorldBundleSHA256 != ref.WorldBundleSHA256 {
		t.Fatal("same complete v4 tuple, different world identity")
	}

	for name, mutate := range map[string]func(*GenerationInput){
		"load profile":  func(in *GenerationInput) { in.LoadProfile = LoadProfileHealthyLow },
		"generator sha": func(in *GenerationInput) { in.GeneratorSHA = "fedcba9876543210fedcba9876543210fedcba98" },
		"world schema":  func(in *GenerationInput) { in.WorldSchemaVersion = "v1-alt" },
	} {
		in := base
		mutate(&in)
		b, err := Generate(in)
		if errors.Is(err, ErrWorldInfeasible) {
			continue
		}
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if b.WorldBundleSHA256 == ref.WorldBundleSHA256 {
			t.Fatalf("%s change kept the world identity", name)
		}
	}
	other, _ := d6FirstGenerated(t, baseGenerationInput(base.Seed+1, "small_sparse"), nil)
	if gen(other).WorldBundleSHA256 == ref.WorldBundleSHA256 {
		t.Fatal("a different seed kept the world identity")
	}

	// The trace plane is execution-only: deployable manifests differ, the
	// world record does not.
	sink := base
	sink.TraceSink = true
	if !bytes.Equal(gen(sink).Files["world.json"], ref.Files["world.json"]) {
		t.Fatal("an execution-only input changed the world record")
	}

	// Runtime observations have nowhere to go in the identity tuple.
	for _, field := range []string{"ObservedRPS", "ObservedConcurrency", "ObservedCPUPressure", "Coverage", "SafePeakRPS", "EffectiveRPS"} {
		if _, ok := reflect.TypeOf(GenerationInput{}).FieldByName(field); ok {
			t.Fatalf("GenerationInput carries runtime observation %s", field)
		}
		if _, ok := reflect.TypeOf(generationSelectionIdentity{}).FieldByName(field); ok {
			t.Fatalf("selection identity carries runtime observation %s", field)
		}
	}
}

// 11: world_schema_version stays v1. v4 adds one optional, omitempty
// record (load_profile); a reader built for the v1 WorldSpec schema without
// it decodes a v4 world.json unchanged in every field it knows, and v1-v3
// worlds decode into the current schema with no load profile.
func TestFactoryV4WorldSchemaV1IsBackwardCompatible(t *testing.T) {
	_, b := d6FirstGenerated(t, baseGenerationInput(41001, "small_sparse"), nil)
	if b.World.WorldSchemaVersion != "v1" {
		t.Fatalf("world schema %q", b.World.WorldSchemaVersion)
	}

	// A WorldSpec type without the v4 field: the v1 reader.
	current := reflect.TypeOf(WorldSpec{})
	var fields []reflect.StructField
	for i := 0; i < current.NumField(); i++ {
		if f := current.Field(i); f.Name != "LoadProfile" {
			fields = append(fields, f)
		}
	}
	legacy := reflect.New(reflect.StructOf(fields))
	if err := json.Unmarshal(b.Files["world.json"], legacy.Interface()); err != nil {
		t.Fatalf("a v1 reader cannot decode a v4 world: %v", err)
	}
	legacyRaw, err := json.Marshal(legacy.Interface())
	if err != nil {
		t.Fatal(err)
	}
	want := b.World
	want.LoadProfile = nil
	wantRaw, _ := json.Marshal(want)
	if !bytes.Equal(legacyRaw, wantRaw) {
		t.Fatal("a v1 reader reads a v4 world differently in a field it knows")
	}

	for _, name := range []string{"world-950180-v2.json", "world-270831-v3.json"} {
		if loadD6RootCauseWorld(t, name).LoadProfile != nil {
			t.Fatalf("%s decoded with a load profile", name)
		}
	}
}

// N: historical evidence is never mutated: every historical fixture keeps
// its exact sealed bytes (v2 fixtures as at base 0605bf0, the v3 fixture as
// the live episode sealed it).
func TestFactoryV4HistoricalFixturesAreByteIdentical(t *testing.T) {
	for name, want := range map[string]string{
		"world-950180-v2.json": "9502f624e9ade62fc0aa8c2746a7e7301c179f26f8bc4341170e0d550e9642f0",
		"world-335556-v2.json": "e89a67390a88e18169b79e7b62b4cb3317b45f58e373caa1d60a972cb32bd652",
		"world-270831-v3.json": "85edf5b4eb54a5326d9fe8da382bec0d6e33918d929e5fe2234ef013d8204f51",
	} {
		raw, err := os.ReadFile(filepath.Join("testdata", "d6_rootcause", name))
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(raw)
		if got := hex.EncodeToString(sum[:]); got != want {
			t.Fatalf("%s sha256 %s, sealed %s: historical evidence was mutated", name, got, want)
		}
	}
}
