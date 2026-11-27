package traffic

import (
	"reflect"
	"testing"
	"time"
)

func validConfig() Config {
	return Config{
		Profile:                   "steady",
		BaselineUtilizationTarget: 0.35,
		EntryServices:             []string{"svc-004", "svc-019"},
		RequestsPerSecond:         20,
		BurstMultiplier:           2,
	}
}

func TestConfigAcceptsFrozenProfiles(t *testing.T) {
	for _, profile := range []string{
		"steady",
		"ramp",
		"bursty",
		"diurnal-like",
	} {
		cfg := validConfig()
		cfg.Profile = profile

		if err := cfg.Validate(); err != nil {
			t.Fatalf(
				"profile %q rejected: %v",
				profile,
				err,
			)
		}
	}
}

func TestConfigRejectsUnsafeInputs(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Config)
	}{
		{
			name: "unknown profile",
			mutate: func(cfg *Config) {
				cfg.Profile = "random"
			},
		},
		{
			name: "no entry services",
			mutate: func(cfg *Config) {
				cfg.EntryServices = nil
			},
		},
		{
			name: "duplicate entry service",
			mutate: func(cfg *Config) {
				cfg.EntryServices = []string{
					"svc-004",
					"svc-004",
				}
			},
		},
		{
			name: "invalid service identity",
			mutate: func(cfg *Config) {
				cfg.EntryServices = []string{
					"http://svc-004:8080",
				}
			},
		},
		{
			name: "zero requests per second",
			mutate: func(cfg *Config) {
				cfg.RequestsPerSecond = 0
			},
		},
		{
			name: "excessive requests per second",
			mutate: func(cfg *Config) {
				cfg.RequestsPerSecond = MaxRequestsPerSecond + 1
			},
		},
		{
			name: "burst multiplier below one",
			mutate: func(cfg *Config) {
				cfg.BurstMultiplier = 0.5
			},
		},
		{
			name: "burst exceeds hard cap",
			mutate: func(cfg *Config) {
				cfg.RequestsPerSecond = MaxRequestsPerSecond
				cfg.BurstMultiplier = 2
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := validConfig()
			tc.mutate(&cfg)

			if err := cfg.Validate(); err == nil {
				t.Fatal("hostile traffic config unexpectedly accepted")
			}
		})
	}
}

func TestRateAtIsDeterministicAndBounded(t *testing.T) {
	profiles := []string{
		"steady",
		"ramp",
		"bursty",
		"diurnal-like",
	}

	for _, profile := range profiles {
		cfg := validConfig()
		cfg.Profile = profile

		for second := 0; second < 180; second++ {
			elapsed := time.Duration(second) * time.Second

			first := cfg.RateAt(elapsed)
			secondRate := cfg.RateAt(elapsed)

			if first != secondRate {
				t.Fatalf(
					"profile=%s elapsed=%s nondeterministic rate %d vs %d",
					profile,
					elapsed,
					first,
					secondRate,
				)
			}

			if first < 1 {
				t.Fatalf(
					"profile=%s elapsed=%s rate=%d want >=1",
					profile,
					elapsed,
					first,
				)
			}

			if first > MaxRequestsPerSecond {
				t.Fatalf(
					"profile=%s elapsed=%s rate=%d exceeds hard cap=%d",
					profile,
					elapsed,
					first,
					MaxRequestsPerSecond,
				)
			}
		}
	}
}

func TestSteadyProfileIsActuallySteady(t *testing.T) {
	cfg := validConfig()
	cfg.Profile = "steady"

	for _, elapsed := range []time.Duration{
		0,
		7 * time.Second,
		31 * time.Second,
		59 * time.Second,
		121 * time.Second,
	} {
		if got := cfg.RateAt(elapsed); got != cfg.RequestsPerSecond {
			t.Fatalf(
				"elapsed=%s steady rate=%d want=%d",
				elapsed,
				got,
				cfg.RequestsPerSecond,
			)
		}
	}
}

func TestRampProfileChangesAcrossCycle(t *testing.T) {
	cfg := validConfig()
	cfg.Profile = "ramp"

	got := []int{
		cfg.RateAt(0),
		cfg.RateAt(15 * time.Second),
		cfg.RateAt(30 * time.Second),
		cfg.RateAt(45 * time.Second),
	}

	if !(got[0] < got[1] &&
		got[1] < got[2] &&
		got[2] < got[3]) {
		t.Fatalf(
			"ramp rates are not strictly increasing: %v",
			got,
		)
	}
}

func TestBurstyProfileContainsBoundedBurst(t *testing.T) {
	cfg := validConfig()
	cfg.Profile = "bursty"

	base := cfg.RateAt(30 * time.Second)
	burst := cfg.RateAt(2 * time.Second)

	if base != cfg.RequestsPerSecond {
		t.Fatalf(
			"base rate=%d want=%d",
			base,
			cfg.RequestsPerSecond,
		)
	}

	if burst <= base {
		t.Fatalf(
			"burst rate=%d want > base=%d",
			burst,
			base,
		)
	}

	if burst > MaxRequestsPerSecond {
		t.Fatalf(
			"burst rate=%d exceeds cap=%d",
			burst,
			MaxRequestsPerSecond,
		)
	}
}

func TestDiurnalLikeProfileRepeatsDeterministically(t *testing.T) {
	cfg := validConfig()
	cfg.Profile = "diurnal-like"

	firstCycle := []int{
		cfg.RateAt(0),
		cfg.RateAt(15 * time.Second),
		cfg.RateAt(30 * time.Second),
		cfg.RateAt(45 * time.Second),
	}

	secondCycle := []int{
		cfg.RateAt(60 * time.Second),
		cfg.RateAt(75 * time.Second),
		cfg.RateAt(90 * time.Second),
		cfg.RateAt(105 * time.Second),
	}

	if !reflect.DeepEqual(firstCycle, secondCycle) {
		t.Fatalf(
			"diurnal-like cycle not reproducible: first=%v second=%v",
			firstCycle,
			secondCycle,
		)
	}

	allSame := true
	for i := 1; i < len(firstCycle); i++ {
		if firstCycle[i] != firstCycle[0] {
			allSame = false
			break
		}
	}

	if allSame {
		t.Fatalf(
			"diurnal-like profile unexpectedly flat: %v",
			firstCycle,
		)
	}
}

func TestTargetURLsUseOnlyEntryServiceIdentities(t *testing.T) {
	cfg := validConfig()

	got := cfg.TargetURLs()

	want := []string{
		"http://svc-004:8080/work",
		"http://svc-019:8080/work",
	}

	if !reflect.DeepEqual(got, want) {
		t.Fatalf(
			"targets=%v want=%v",
			got,
			want,
		)
	}
}

func TestRoundRobinTargetSelectionIsDeterministic(t *testing.T) {
	cfg := validConfig()
	targets := cfg.TargetURLs()

	got := make([]string, 6)
	for i := range got {
		got[i] = SelectTarget(targets, uint64(i))
	}

	want := []string{
		targets[0],
		targets[1],
		targets[0],
		targets[1],
		targets[0],
		targets[1],
	}

	if !reflect.DeepEqual(got, want) {
		t.Fatalf(
			"selection=%v want=%v",
			got,
			want,
		)
	}
}
