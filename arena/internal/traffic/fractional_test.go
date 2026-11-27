package traffic

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/arrival"
)

func fractional(profile string, base, peak int64) Config {
	c := Config{
		Profile:                   profile,
		BaselineUtilizationTarget: 0.5,
		EntryServices:             []string{"svc-000"},
		BurstMultiplier:           1,
		RequestsPerSecondMilli:    base,
	}
	if peak > 0 {
		c.BurstPeakRequestsPerSecondMilli = peak
		c.BurstMultiplier = FractionalBurstMultiplier(base, peak)
	}

	return c
}

func TestFractionalConfigIsExact(t *testing.T) {
	steady := fractional("steady", 267, 0)
	if err := steady.Validate(); err != nil || !steady.Fractional() {
		t.Fatalf("0.267 rps steady: %v", err)
	}
	plan, err := steady.ArrivalPlan()
	if err != nil || plan.MeanRPS() != 0.267 || len(plan.Segments) != 1 {
		t.Fatalf("steady plan %+v %v", plan, err)
	}

	bursty := fractional("bursty", 300, 750)
	if err := bursty.Validate(); err != nil {
		t.Fatalf("fractional bursty: %v", err)
	}
	plan, err = bursty.ArrivalPlan()
	if err != nil {
		t.Fatal(err)
	}
	want := arrival.Bursty(300, 750, 5*time.Second, time.Minute)
	if len(plan.Segments) != 2 || plan.Segments[0] != want.Segments[0] || plan.Segments[1] != want.Segments[1] {
		t.Fatalf("bursty plan %+v, want the driver's first-5-s-of-every-minute burst %+v", plan, want)
	}

	// The fractional fields round-trip, and an integer configuration does
	// not grow them.
	raw, _ := json.Marshal(bursty)
	var back Config
	if err := json.Unmarshal(raw, &back); err != nil || back.RequestsPerSecondMilli != 300 || back.BurstPeakRequestsPerSecondMilli != 750 {
		t.Fatalf("round trip %s -> %+v %v", raw, back, err)
	}
	integer, _ := json.Marshal(Config{Profile: "steady", BaselineUtilizationTarget: 0.5, EntryServices: []string{"svc-000"}, RequestsPerSecond: 1, BurstMultiplier: 1})
	if string(integer) != `{"profile":"steady","baseline_utilization_target":0.5,"entry_services":["svc-000"],"requests_per_second":1,"burst_multiplier":1}` {
		t.Fatalf("integer configuration bytes changed: %s", integer)
	}
}

func TestFractionalConfigRefusals(t *testing.T) {
	for name, c := range map[string]Config{
		"double representation":  func() Config { c := fractional("steady", 500, 0); c.RequestsPerSecond = 1; return c }(),
		"zero base with peak":    fractional("bursty", 0, 750),
		"above ceiling":          fractional("steady", 100_001, 0),
		"negative":               fractional("steady", -1, 0),
		"steady with multiplier": func() Config { c := fractional("steady", 500, 0); c.BurstMultiplier = 2; return c }(),
		"steady with peak":       func() Config { c := fractional("steady", 500, 0); c.BurstPeakRequestsPerSecondMilli = 900; return c }(),
		"bursty peak not above":  fractional("bursty", 750, 750),
		"bursty no peak":         func() Config { c := fractional("bursty", 300, 0); c.BurstMultiplier = 2.5; return c }(),
		"bursty inexact multiplier": func() Config {
			c := fractional("bursty", 300, 750)
			c.BurstMultiplier = 2.5000001
			return c
		}(),
		"ramp has no fractional mode":    fractional("ramp", 500, 0),
		"diurnal has no fractional mode": fractional("diurnal-like", 500, 0),
	} {
		if err := c.Validate(); err == nil {
			t.Fatalf("%s: accepted %+v", name, c)
		}
	}
}
