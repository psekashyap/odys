package trafficprofile

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestValidProfiles(t *testing.T) {
	for _, p := range []Profile{
		{Kind: Low, BaseRPS: 2},
		{Kind: Normal, BaseRPS: 10},
		{Kind: HighSafe, BaseRPS: 60},
		{Kind: Burst, BaseRPS: 10, PeakRPS: 80, BurstDuration: 5 * time.Second, BurstPeriod: 30 * time.Second},
		{Kind: Ramp, BaseRPS: 5, PeakRPS: 70, RampDuration: time.Minute},
	} {
		if err := p.Validate(); err != nil {
			t.Errorf("%s: %v", p.Kind, err)
		}
	}
}

func TestInvalidProfiles(t *testing.T) {
	for name, p := range map[string]Profile{
		"unknown kind":        {Kind: "SPIKY", BaseRPS: 1},
		"zero rate":           {Kind: Normal},
		"over ceiling":        {Kind: HighSafe, BaseRPS: MaxRequestsPerSecond + 1},
		"constant with shape": {Kind: Low, BaseRPS: 1, PeakRPS: 5},
		"burst no peak":       {Kind: Burst, BaseRPS: 5, BurstDuration: time.Second, BurstPeriod: 2 * time.Second},
		"burst duration>=per": {Kind: Burst, BaseRPS: 5, PeakRPS: 9, BurstDuration: 2 * time.Second, BurstPeriod: 2 * time.Second},
		"ramp descending":     {Kind: Ramp, BaseRPS: 9, PeakRPS: 5, RampDuration: time.Second},
		"ramp no duration":    {Kind: Ramp, BaseRPS: 1, PeakRPS: 5},
	} {
		if err := p.Validate(); !errors.Is(err, ErrInvalidProfile) {
			t.Errorf("%s: err=%v want ErrInvalidProfile", name, err)
		}
	}
}

// Traffic profiles carry arrival-rate/shape semantics only: no field may
// name a latency percentile or any measured outcome.
func TestProfileHasArrivalRateAndShapeSemanticsOnly(t *testing.T) {
	want := map[string]bool{
		"Kind": true, "BaseRPS": true, "PeakRPS": true,
		"BurstDuration": true, "BurstPeriod": true, "RampDuration": true,
	}

	rt := reflect.TypeOf(Profile{})
	for i := 0; i < rt.NumField(); i++ {
		f := rt.Field(i)
		if !want[f.Name] {
			t.Errorf("unexpected Profile field %q", f.Name)
		}
		lower := strings.ToLower(f.Name + f.Tag.Get("json"))
		for _, banned := range []string{"p50", "p90", "p95", "p99", "latency", "percentile", "quantile"} {
			if strings.Contains(lower, banned) {
				t.Errorf("field %q expresses measured outcome %q", f.Name, banned)
			}
		}
	}
	if rt.NumField() != len(want) {
		t.Errorf("Profile has %d fields, want %d", rt.NumField(), len(want))
	}
}

func TestLatencyPercentileCannotBeSuppliedAsInput(t *testing.T) {
	dec := json.NewDecoder(strings.NewReader(`{"kind":"NORMAL","base_rps":5,"p95_ms":200}`))
	dec.DisallowUnknownFields()

	var p Profile
	if err := dec.Decode(&p); err == nil {
		t.Fatalf("p95 accepted as profile input")
	}
}
