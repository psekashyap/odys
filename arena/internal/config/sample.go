package config

import (
	"fmt"
	"math"
	"math/rand"
	"sync"
	"time"
)

// Sampler owns the explicitly seeded process RNG.
//
// math/rand.Rand is not safe for concurrent use, so all access is serialized.
// The arena-node process must construct one Sampler and share it across request
// and consumer execution.
type Sampler struct {
	mu  sync.Mutex
	rng *rand.Rand
}

func NewSampler(seed int64) *Sampler {
	return &Sampler{
		rng: rand.New(rand.NewSource(seed)),
	}
}

func (s *Sampler) Sample(d Dist) (float64, error) {
	if s == nil || s.rng == nil {
		return 0, fmt.Errorf("sampler is not initialized")
	}
	if err := d.Validate(); err != nil {
		return 0, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	var value float64

	switch d.Kind {
	case "fixed":
		value = d.Value

	case "uniform":
		if d.Max == d.Min {
			value = d.Min
		} else {
			value = d.Min + s.rng.Float64()*(d.Max-d.Min)
		}

	case "lognormal":
		value = math.Exp(math.Log(d.Median) + d.Sigma*s.rng.NormFloat64())

	case "zipf":
		width := uint64(d.Max - d.Min)
		z := rand.NewZipf(s.rng, d.S, 1, width)
		if z == nil {
			return 0, fmt.Errorf("construct zipf distribution")
		}
		value = d.Min + float64(z.Uint64())

	default:
		// Validate already rejects this. Keep the runtime path defensive.
		return 0, fmt.Errorf("unsupported distribution kind %q", d.Kind)
	}

	// Honor an explicitly configured lower bound.
	if value < d.Min {
		value = d.Min
	}

	// A positive Max is an explicit clamp. Uniform and Zipf are already
	// naturally bounded; lognormal runtime fields require Max during
	// semantic validation.
	if d.Max > 0 && value > d.Max {
		value = d.Max
	}

	if math.IsNaN(value) || math.IsInf(value, 0) {
		return 0, fmt.Errorf("distribution %q produced non-finite value", d.Kind)
	}
	if value < 0 {
		value = 0
	}

	return value, nil
}

// Jitter returns a deterministic bounded duration from the process-wide RNG.
// The result is in [0, max). A zero maximum returns zero.
func (s *Sampler) Jitter(max time.Duration) (time.Duration, error) {
	if s == nil || s.rng == nil {
		return 0, fmt.Errorf("sampler is not initialized")
	}
	if max < 0 {
		return 0, fmt.Errorf("jitter maximum must be non-negative")
	}
	if max == 0 {
		return 0, nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	return time.Duration(s.rng.Int63n(int64(max))), nil
}

// Chance returns true with probability p using the same process-wide RNG.
func (s *Sampler) Chance(p float64) (bool, error) {
	if s == nil || s.rng == nil {
		return false, fmt.Errorf("sampler is not initialized")
	}
	if math.IsNaN(p) || math.IsInf(p, 0) || p < 0 || p > 1 {
		return false, fmt.Errorf("probability must be between 0 and 1")
	}

	if p == 0 {
		return false, nil
	}
	if p == 1 {
		return true, nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	return s.rng.Float64() < p, nil
}
