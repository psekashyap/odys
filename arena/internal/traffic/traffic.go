package traffic

import (
	"fmt"
	"math"
	"regexp"
	"time"

	"github.com/psekashyap/odys/arena/internal/arrival"
)

const (
	// Hard safety ceiling for the local Day 4 Reliability Arena.
	// Validation applies this to both baseline and burst traffic.
	MaxRequestsPerSecond = 100

	profileCycle = 60 * time.Second
)

var serviceIdentityPattern = regexp.MustCompile(
	`^svc-[0-9]{3}$`,
)

type Config struct {
	Profile                   string   `json:"profile"`
	BaselineUtilizationTarget float64  `json:"baseline_utilization_target"`
	EntryServices             []string `json:"entry_services"`
	RequestsPerSecond         int      `json:"requests_per_second"`
	BurstMultiplier           float64  `json:"burst_multiplier"`

	// RequestsPerSecondMilli, when set, is the exact fractional base rate
	// in thousandths of a request per second (arrival.MilliRPS), and the
	// configuration is in FRACTIONAL mode: RequestsPerSecond must then be
	// zero, so a rate has exactly one representation and is never rounded
	// into the integer field. Only the steady and bursty shapes have a
	// fractional mode. BurstPeakRequestsPerSecondMilli is a bursty shape's
	// exact peak, and BurstMultiplier must then be exactly peak / base.
	// Unset, the configuration is the unchanged integer DAY4_FINAL one.
	RequestsPerSecondMilli          int64 `json:"requests_per_second_milli,omitempty"`
	BurstPeakRequestsPerSecondMilli int64 `json:"burst_peak_requests_per_second_milli,omitempty"`

	// TargetedStreams (V2 world overrides, worldgen.WorldOverrides) are
	// bounded constant-rate streams sent directly to a named service's
	// /work endpoint in addition to the entry traffic. Absent, the
	// configuration and the generator are unchanged.
	TargetedStreams []TargetedStream `json:"targeted_streams,omitempty"`
}

// TargetedStream is one constant-rate stream to one service, in exact
// thousandths of a request per second.
type TargetedStream struct {
	Service  string `json:"service"`
	MilliRPS int64  `json:"milli_rps"`
}

// Targeted-stream bounds (the world-side bounds in worldgen are the same or
// stricter).
const (
	MaxTargetedStreams        = 2
	MaxTargetedStreamMilliRPS = 3000
)

// TargetedURL is the stream's request URL.
func (t TargetedStream) TargetedURL() string { return fmt.Sprintf("http://%s:8080/work", t.Service) }

// ArrivalPlan is the stream's steady arrival plan.
func (t TargetedStream) ArrivalPlan() arrival.Plan {
	return arrival.Steady(arrival.MilliRPS(t.MilliRPS))
}

func (c Config) validateTargetedStreams() error {
	if len(c.TargetedStreams) > MaxTargetedStreams {
		return fmt.Errorf("at most %d targeted streams", MaxTargetedStreams)
	}
	seen := map[string]bool{}
	var sum int64
	for _, t := range c.TargetedStreams {
		if !serviceIdentityPattern.MatchString(t.Service) || seen[t.Service] {
			return fmt.Errorf("invalid or duplicate targeted stream service %q", t.Service)
		}
		seen[t.Service] = true
		if t.MilliRPS < 1 || t.MilliRPS > MaxTargetedStreamMilliRPS {
			return fmt.Errorf("targeted stream %s milli_rps %d outside [1,%d]", t.Service, t.MilliRPS, MaxTargetedStreamMilliRPS)
		}
		if err := arrival.MilliRPS(t.MilliRPS).Validate(); err != nil {
			return fmt.Errorf("targeted stream %s: %w", t.Service, err)
		}
		sum += t.MilliRPS
	}
	if sum > MaxTargetedStreamMilliRPS {
		return fmt.Errorf("targeted streams sum %d milli-rps above %d", sum, MaxTargetedStreamMilliRPS)
	}

	return nil
}

// Fractional reports whether the configuration is in fractional mode.
func (c Config) Fractional() bool {
	return c.RequestsPerSecondMilli != 0 || c.BurstPeakRequestsPerSecondMilli != 0
}

// burstWindow and burstPeriod are the "bursty" shape: the first five
// seconds of every minute.
const (
	burstWindow = 5 * time.Second
	burstPeriod = profileCycle
)

// FractionalBurstMultiplier is the exact multiplier a fractional bursty
// configuration records for its peak and base.
func FractionalBurstMultiplier(base, peak int64) float64 {
	return float64(peak) / float64(base)
}

// ArrivalPlan is a fractional configuration's exact arrival plan: steady at
// the base rate, or bursty at the peak for the first five seconds of every
// minute and at the base for the rest.
func (c Config) ArrivalPlan() (arrival.Plan, error) {
	if err := c.validateFractional(); err != nil {
		return arrival.Plan{}, err
	}
	base := arrival.MilliRPS(c.RequestsPerSecondMilli)
	if c.Profile == "bursty" {
		return arrival.Bursty(base, arrival.MilliRPS(c.BurstPeakRequestsPerSecondMilli), burstWindow, burstPeriod), nil
	}

	return arrival.Steady(base), nil
}

func (c Config) validateFractional() error {
	if !c.Fractional() {
		return fmt.Errorf("traffic configuration is not fractional")
	}
	if c.RequestsPerSecond != 0 {
		return fmt.Errorf("a fractional configuration carries its rate in requests_per_second_milli only; requests_per_second must be 0")
	}
	base := arrival.MilliRPS(c.RequestsPerSecondMilli)
	if err := base.Validate(); err != nil {
		return fmt.Errorf("requests_per_second_milli: %w", err)
	}
	switch c.Profile {
	case "steady":
		if c.BurstPeakRequestsPerSecondMilli != 0 || c.BurstMultiplier != 1 {
			return fmt.Errorf("a fractional steady configuration has no burst peak and burst_multiplier 1")
		}
	case "bursty":
		peak := arrival.MilliRPS(c.BurstPeakRequestsPerSecondMilli)
		if err := peak.Validate(); err != nil {
			return fmt.Errorf("burst_peak_requests_per_second_milli: %w", err)
		}
		if peak <= base {
			return fmt.Errorf("a fractional bursty configuration needs a peak above its base")
		}
		if c.BurstMultiplier != FractionalBurstMultiplier(c.RequestsPerSecondMilli, c.BurstPeakRequestsPerSecondMilli) {
			return fmt.Errorf("burst_multiplier %v is not the exact peak/base ratio", c.BurstMultiplier)
		}
	default:
		return fmt.Errorf("traffic profile %q has no fractional mode", c.Profile)
	}

	return nil
}

func (c Config) Validate() error {
	switch c.Profile {
	case "steady",
		"ramp",
		"bursty",
		"diurnal-like":
	default:
		return fmt.Errorf(
			"unsupported traffic profile %q",
			c.Profile,
		)
	}

	if c.BaselineUtilizationTarget <= 0 ||
		c.BaselineUtilizationTarget > 1 {
		return fmt.Errorf(
			"baseline_utilization_target must be in (0,1]",
		)
	}

	if len(c.EntryServices) == 0 {
		return fmt.Errorf(
			"at least one entry service is required",
		)
	}

	seen := make(map[string]struct{}, len(c.EntryServices))

	for _, service := range c.EntryServices {
		if !serviceIdentityPattern.MatchString(service) {
			return fmt.Errorf(
				"invalid entry service identity %q",
				service,
			)
		}

		if _, exists := seen[service]; exists {
			return fmt.Errorf(
				"duplicate entry service %q",
				service,
			)
		}

		seen[service] = struct{}{}
	}

	if err := c.validateTargetedStreams(); err != nil {
		return err
	}

	if c.Fractional() {
		return c.validateFractional()
	}

	if c.RequestsPerSecond < 1 ||
		c.RequestsPerSecond > MaxRequestsPerSecond {
		return fmt.Errorf(
			"requests_per_second must be in [1,%d]",
			MaxRequestsPerSecond,
		)
	}

	if c.BurstMultiplier < 1 {
		return fmt.Errorf(
			"burst_multiplier must be >= 1",
		)
	}

	maxBurst := int(math.Ceil(
		float64(c.RequestsPerSecond) *
			c.BurstMultiplier,
	))

	if maxBurst > MaxRequestsPerSecond {
		return fmt.Errorf(
			"burst traffic %d exceeds hard cap %d",
			maxBurst,
			MaxRequestsPerSecond,
		)
	}

	return nil
}

func (c Config) RateAt(
	elapsed time.Duration,
) int {
	if elapsed < 0 {
		elapsed = 0
	}

	switch c.Profile {
	case "steady":
		return clampRate(
			c.RequestsPerSecond,
		)

	case "ramp":
		phase := elapsed % profileCycle

		// Deterministic 60-second linear ramp from 25% to 100%.
		fraction := float64(phase) /
			float64(profileCycle-time.Second)

		if fraction > 1 {
			fraction = 1
		}

		factor := 0.25 + (0.75 * fraction)

		return scaledRate(
			c.RequestsPerSecond,
			factor,
		)

	case "bursty":
		phase := elapsed % profileCycle

		// First five seconds of each minute are the burst window.
		// The rest of the minute stays at baseline.
		if phase < 5*time.Second {
			return scaledRate(
				c.RequestsPerSecond,
				c.BurstMultiplier,
			)
		}

		return clampRate(
			c.RequestsPerSecond,
		)

	case "diurnal-like":
		phase := elapsed % profileCycle

		// Compressed four-phase daily shape. It intentionally repeats
		// every minute so local qualification is fast and reproducible.
		switch {
		case phase < 15*time.Second:
			return scaledRate(
				c.RequestsPerSecond,
				0.60,
			)

		case phase < 30*time.Second:
			return scaledRate(
				c.RequestsPerSecond,
				0.90,
			)

		case phase < 45*time.Second:
			return scaledRate(
				c.RequestsPerSecond,
				1.20,
			)

		default:
			return scaledRate(
				c.RequestsPerSecond,
				0.80,
			)
		}

	default:
		// Invalid profiles are rejected by Validate. Keep this bounded
		// even if RateAt is called before validation.
		return clampRate(
			c.RequestsPerSecond,
		)
	}
}

func (c Config) TargetURLs() []string {
	targets := make(
		[]string,
		0,
		len(c.EntryServices),
	)

	for _, service := range c.EntryServices {
		targets = append(
			targets,
			fmt.Sprintf(
				"http://%s:8080/work",
				service,
			),
		)
	}

	return targets
}

func SelectTarget(
	targets []string,
	sequence uint64,
) string {
	if len(targets) == 0 {
		return ""
	}

	return targets[sequence%uint64(len(targets))]
}

func scaledRate(
	base int,
	factor float64,
) int {
	rate := int(math.Round(
		float64(base) * factor,
	))

	return clampRate(rate)
}

func clampRate(rate int) int {
	if rate < 1 {
		return 1
	}

	if rate > MaxRequestsPerSecond {
		return MaxRequestsPerSecond
	}

	return rate
}
