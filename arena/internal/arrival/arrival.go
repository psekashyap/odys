// Package arrival is the deterministic fractional-rate arrival schedule of
// the in-cluster traffic driver (Factory-v4, D7-FV4-004).
//
// A rate is an exact fixed-point quantity, MilliRPS: thousandths of a
// request per second. It is never a float and never rounded to whole
// requests per second, so 0.25, 0.5, 0.75 or 0.267 requests per second are
// all representable exactly, and so is every integer rate up to the arena
// ceiling.
//
// A Plan is a periodic, piecewise-constant rate: a cycle of segments, each
// holding one rate for a whole number of nanoseconds. A steady plan is one
// segment; the driver's "bursty" shape is a peak segment followed by a base
// segment.
//
// The schedule is the exact integral of the plan. Let W(t) be the requests
// the plan has offered by offset t (the integral of the rate). Arrival k
// (k = 1, 2, ...) is scheduled at the first whole nanosecond t with
// W(t) >= k. Everything is integer arithmetic on milli-request-nanoseconds
// (1 request = 10^12 units), so:
//
//   - identical plans give identical schedules, on every platform;
//   - an arrival is never early: the number of arrivals in (0, d] is exactly
//     floor(W(d)) for every whole-nanosecond d, so a long window never sees
//     more requests than the plan offers (no overdrive) and never more than
//     one fewer (no systematic underdrive);
//   - timer rounding cannot accumulate: arrival instants are absolute
//     offsets from the start, not sums of rounded intervals.
package arrival

import (
	"errors"
	"fmt"
	"math/big"
	"time"
)

// MilliRPS is an arrival rate in thousandths of a request per second.
type MilliRPS int64

// Bounds of a rate. MaxMilliRPS is the arena's 100 requests per second
// safety ceiling (traffic.MaxRequestsPerSecond).
const (
	MinMilliRPS MilliRPS = 1
	MaxMilliRPS MilliRPS = 100_000
)

// unitsPerRequest is one request in milli-request-nanoseconds: a rate of r
// MilliRPS held for d nanoseconds offers r*d units.
const unitsPerRequest = int64(1_000) * int64(time.Second)

// ErrInvalidPlan reports a rate or plan outside the schedulable domain.
var ErrInvalidPlan = errors.New("arrival: invalid plan")

// FromRPS is the exact MilliRPS of a whole number of requests per second.
func FromRPS(rps int) MilliRPS { return MilliRPS(rps) * 1000 }

// Validate checks the rate is within (0, MaxMilliRPS].
func (r MilliRPS) Validate() error {
	if r < MinMilliRPS || r > MaxMilliRPS {
		return fmt.Errorf("%w: rate %d milli-rps outside [%d,%d]", ErrInvalidPlan, int64(r), MinMilliRPS, MaxMilliRPS)
	}

	return nil
}

// RPS is the rate in requests per second. It is for reporting and
// comparison with measured rates only; the schedule never uses it.
func (r MilliRPS) RPS() float64 { return float64(r) / 1000 }

// String renders the rate exactly, e.g. "0.250".
func (r MilliRPS) String() string { return fmt.Sprintf("%d.%03d", int64(r)/1000, int64(r)%1000) }

// Segment holds Rate for Duration.
type Segment struct {
	Rate     MilliRPS
	Duration time.Duration
}

// Plan is a periodic piecewise-constant rate: Segments repeat in order for
// ever. A steady plan has one segment.
type Plan struct {
	Segments []Segment
}

// steadySegment is the period of a steady plan: any positive duration
// gives the same schedule; one second keeps the integral small.
const steadySegment = time.Second

// Steady is the constant-rate plan.
func Steady(rate MilliRPS) Plan {
	return Plan{Segments: []Segment{{Rate: rate, Duration: steadySegment}}}
}

// Bursty is the driver's burst shape: the first window of every period at
// peak, the rest of the period at base.
func Bursty(base, peak MilliRPS, window, period time.Duration) Plan {
	return Plan{Segments: []Segment{
		{Rate: peak, Duration: window},
		{Rate: base, Duration: period - window},
	}}
}

// maxPeriod bounds a plan's cycle; together with MaxMilliRPS it keeps
// every per-cycle integral far inside int64.
const maxPeriod = time.Hour

// Validate checks every segment is schedulable.
func (p Plan) Validate() error {
	if len(p.Segments) == 0 {
		return fmt.Errorf("%w: a plan needs at least one segment", ErrInvalidPlan)
	}
	var period time.Duration
	for i, s := range p.Segments {
		if err := s.Rate.Validate(); err != nil {
			return fmt.Errorf("segment %d: %w", i, err)
		}
		if s.Duration <= 0 {
			return fmt.Errorf("%w: segment %d duration %s is not positive", ErrInvalidPlan, i, s.Duration)
		}
		period += s.Duration
		if period > maxPeriod {
			return fmt.Errorf("%w: period exceeds %s", ErrInvalidPlan, maxPeriod)
		}
	}

	return nil
}

// Period is the length of one cycle.
func (p Plan) Period() time.Duration {
	var d time.Duration
	for _, s := range p.Segments {
		d += s.Duration
	}

	return d
}

// cycleUnits is the integral of one cycle.
func (p Plan) cycleUnits() int64 {
	var u int64
	for _, s := range p.Segments {
		u += int64(s.Rate) * int64(s.Duration)
	}

	return u
}

// MeanRPS is the plan's exact long-run mean rate, in requests per second,
// for comparison with measured rates.
func (p Plan) MeanRPS() float64 {
	period := p.Period()
	if period <= 0 {
		return 0
	}
	mean := new(big.Rat).SetFrac(big.NewInt(p.cycleUnits()), big.NewInt(int64(period)))
	mean.Quo(mean, big.NewRat(1000, 1))
	f, _ := mean.Float64()

	return f
}

// PeakRate is the plan's largest segment rate.
func (p Plan) PeakRate() MilliRPS {
	var peak MilliRPS
	for _, s := range p.Segments {
		peak = max(peak, s.Rate)
	}

	return peak
}

// unitsBy is W(d) in units, exactly (big: d may span many cycles).
func (p Plan) unitsBy(d time.Duration) *big.Int {
	total := new(big.Int)
	if d <= 0 {
		return total
	}
	period := p.Period()
	cycles := int64(d / period)
	total.Mul(big.NewInt(cycles), big.NewInt(p.cycleUnits()))
	rest := d - time.Duration(cycles)*period
	for _, s := range p.Segments {
		if rest <= 0 {
			break
		}
		step := min(rest, s.Duration)
		total.Add(total, big.NewInt(int64(s.Rate)*int64(step)))
		rest -= step
	}

	return total
}

// ArrivalsBy is the exact number of arrivals the schedule places in
// (0, d]: floor(W(d)).
func (p Plan) ArrivalsBy(d time.Duration) int64 {
	n := new(big.Int).Quo(p.unitsBy(d), big.NewInt(unitsPerRequest))

	return n.Int64()
}

// ArrivalsIn is the exact number of arrivals in (from, to].
func (p Plan) ArrivalsIn(from, to time.Duration) int64 {
	if to <= from {
		return 0
	}

	return p.ArrivalsBy(to) - p.ArrivalsBy(from)
}

// MinArrivalsInWindow is a guaranteed lower bound on the arrivals of every
// window of length w, wherever it starts: floor of the smallest integral
// of the plan over any such window. A window offering I requests holds
// floor(I) or ceil(I) arrivals (the count is floor(W(end)) - floor(W(start))),
// so the bound is exact up to that one request. The integral over a window
// is piecewise linear in its start, with breakpoints where the start or the
// end crosses a segment boundary, so its minimum is at one of them.
func (p Plan) MinArrivalsInWindow(w time.Duration) int64 {
	if w <= 0 {
		return 0
	}
	period := p.Period()
	var minimum *big.Int
	var boundary time.Duration
	for _, s := range p.Segments {
		for _, start := range []time.Duration{boundary, ((boundary-w)%period + period) % period} {
			i := new(big.Int).Sub(p.unitsBy(start+w), p.unitsBy(start))
			if minimum == nil || i.Cmp(minimum) < 0 {
				minimum = i
			}
		}
		boundary += s.Duration
	}

	return new(big.Int).Quo(minimum, big.NewInt(unitsPerRequest)).Int64()
}

// Schedule iterates the plan's arrival instants.
type Schedule struct {
	plan Plan
	// at is the offset reached; segment is the current segment, which ends
	// at segEnd; carry is the units offered since the last arrival.
	at      time.Duration
	segment int
	segEnd  time.Duration
	carry   int64
	arrived int64
}

// Schedule starts the plan's schedule at offset zero. The plan must be
// valid.
func (p Plan) Schedule() *Schedule {
	segs := append([]Segment(nil), p.Segments...)

	return &Schedule{plan: Plan{Segments: segs}, segEnd: segs[0].Duration}
}

// Next is the offset of the next arrival from the schedule's start. Every
// call returns a strictly later offset.
func (s *Schedule) Next() time.Duration {
	need := unitsPerRequest - s.carry
	for {
		rate := int64(s.plan.Segments[s.segment].Rate)
		avail := int64(s.segEnd - s.at)
		if rate*avail >= need {
			// The first whole nanosecond at which the integral reaches the
			// next request; the overshoot carries to the next arrival.
			dt := (need + rate - 1) / rate
			s.at += time.Duration(dt)
			s.carry = rate*dt - need
			s.arrived++

			return s.at
		}
		need -= rate * avail
		s.at = s.segEnd
		s.segment = (s.segment + 1) % len(s.plan.Segments)
		s.segEnd = s.at + s.plan.Segments[s.segment].Duration
	}
}

// Arrived is the number of arrivals Next has returned.
func (s *Schedule) Arrived() int64 { return s.arrived }
