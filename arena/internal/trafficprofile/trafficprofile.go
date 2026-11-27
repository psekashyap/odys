// Package trafficprofile defines Day 5 episode traffic profiles.
//
// A profile controls request arrival rate and traffic shape ONLY. Latency
// percentiles (p95, p99, ...) are measured outcomes and are never plan
// inputs, so no field of Profile may express one.
package trafficprofile

import (
	"errors"
	"fmt"
	"time"
)

type Kind string

const (
	Low      Kind = "LOW"
	Normal   Kind = "NORMAL"
	HighSafe Kind = "HIGH_SAFE"
	Burst    Kind = "BURST"
	Ramp     Kind = "RAMP"
)

// MaxRequestsPerSecond is the local-arena safety ceiling for any arrival
// rate a plan may request.
const MaxRequestsPerSecond = 100

var ErrInvalidProfile = errors.New("invalid traffic profile")

var knownKinds = map[Kind]bool{
	Low: true, Normal: true, HighSafe: true, Burst: true, Ramp: true,
}

func (k Kind) Valid() bool { return knownKinds[k] }

// Profile is arrival-rate and shape data only.
//
//	LOW/NORMAL/HIGH_SAFE: constant BaseRPS.
//	BURST: BaseRPS with periodic PeakRPS windows of BurstDuration every BurstPeriod.
//	RAMP:  linear BaseRPS -> PeakRPS over RampDuration.
type Profile struct {
	Kind          Kind          `json:"kind"`
	BaseRPS       float64       `json:"base_rps"`
	PeakRPS       float64       `json:"peak_rps,omitempty"`
	BurstDuration time.Duration `json:"burst_duration,omitempty"`
	BurstPeriod   time.Duration `json:"burst_period,omitempty"`
	RampDuration  time.Duration `json:"ramp_duration,omitempty"`
}

func (p Profile) Validate() error {
	if !p.Kind.Valid() {
		return fmt.Errorf("%w: unknown kind %q", ErrInvalidProfile, p.Kind)
	}
	if !rateOK(p.BaseRPS) {
		return fmt.Errorf("%w: base_rps %v outside (0,%d]", ErrInvalidProfile, p.BaseRPS, MaxRequestsPerSecond)
	}

	switch p.Kind {
	case Low, Normal, HighSafe:
		if p.PeakRPS != 0 || p.BurstDuration != 0 || p.BurstPeriod != 0 || p.RampDuration != 0 {
			return fmt.Errorf("%w: %s is constant-rate and takes no shape parameters", ErrInvalidProfile, p.Kind)
		}
	case Burst:
		if !rateOK(p.PeakRPS) || p.PeakRPS <= p.BaseRPS {
			return fmt.Errorf("%w: BURST peak_rps must exceed base_rps within ceiling", ErrInvalidProfile)
		}
		if p.BurstDuration <= 0 || p.BurstPeriod <= p.BurstDuration || p.RampDuration != 0 {
			return fmt.Errorf("%w: BURST needs 0 < burst_duration < burst_period and no ramp_duration", ErrInvalidProfile)
		}
	case Ramp:
		if !rateOK(p.PeakRPS) || p.PeakRPS <= p.BaseRPS {
			return fmt.Errorf("%w: RAMP peak_rps must exceed base_rps within ceiling", ErrInvalidProfile)
		}
		if p.RampDuration <= 0 || p.BurstDuration != 0 || p.BurstPeriod != 0 {
			return fmt.Errorf("%w: RAMP needs ramp_duration > 0 and no burst parameters", ErrInvalidProfile)
		}
	}

	return nil
}

func rateOK(r float64) bool { return r > 0 && r <= MaxRequestsPerSecond }
