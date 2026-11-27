package arrival

import (
	"errors"
	"math/big"
	"math/rand"
	"testing"
	"time"
)

func arrivals(p Plan, n int) []time.Duration {
	s := p.Schedule()
	out := make([]time.Duration, n)
	for i := range out {
		out[i] = s.Next()
	}

	return out
}

// The schedule examples the contract names: 0.25 rps is one request every
// 4 s, 0.5 rps every 2 s, 0.75 rps three requests per 4 s.
func TestFractionalRateExamples(t *testing.T) {
	for _, c := range []struct {
		rate MilliRPS
		want []time.Duration
	}{
		{250, []time.Duration{4 * time.Second, 8 * time.Second, 12 * time.Second}},
		{500, []time.Duration{2 * time.Second, 4 * time.Second, 6 * time.Second}},
		{750, []time.Duration{
			1333333334, 2666666667, 4 * time.Second, // 3 per 4 s, never early
			5333333334, 6666666667, 8 * time.Second,
		}},
		{1000, []time.Duration{time.Second, 2 * time.Second, 3 * time.Second}},
		{3000, []time.Duration{333333334, 666666667, time.Second}},
	} {
		got := arrivals(Steady(c.rate), len(c.want))
		for i := range c.want {
			if got[i] != c.want[i] {
				t.Fatalf("%s rps arrival %d at %v, want %v", c.rate, i+1, got[i], c.want[i])
			}
		}
	}
	if Steady(750).ArrivalsBy(4*time.Second) != 3 || Steady(750).ArrivalsBy(4*time.Second-1) != 2 {
		t.Fatal("0.75 rps must offer exactly 3 requests in 4 s")
	}
}

// Same complete plan, same schedule: within a process and across fresh
// schedules of an equal plan value.
func TestSameFractionalPlanSameSchedule(t *testing.T) {
	plans := []Plan{
		Steady(267),
		Steady(1),
		Bursty(300, 750, 5*time.Second, time.Minute),
		Bursty(267, 667, 5*time.Second, time.Minute),
		{Segments: []Segment{{Rate: 1234, Duration: 1500 * time.Millisecond}, {Rate: 77, Duration: 3 * time.Second}}},
	}
	for _, p := range plans {
		if err := p.Validate(); err != nil {
			t.Fatal(err)
		}
		a := arrivals(p, 500)
		copyPlan := Plan{Segments: append([]Segment(nil), p.Segments...)}
		b := arrivals(copyPlan, 500)
		for i := range a {
			if a[i] != b[i] {
				t.Fatalf("plan %+v diverged at arrival %d: %v vs %v", p, i, a[i], b[i])
			}
			if i > 0 && a[i] <= a[i-1] {
				t.Fatalf("plan %+v arrival %d not strictly later", p, i)
			}
		}
	}
}

// exactArrivalsBy is floor(W(d)) computed independently with rationals.
func exactArrivalsBy(p Plan, d time.Duration) int64 {
	w := new(big.Rat)
	var at time.Duration
	for at < d {
		for _, s := range p.Segments {
			if at >= d {
				break
			}
			step := min(s.Duration, d-at)
			w.Add(w, new(big.Rat).Mul(big.NewRat(int64(s.Rate), 1000), new(big.Rat).SetFrac64(int64(step), int64(time.Second))))
			at += step
		}
	}
	n := new(big.Int).Quo(w.Num(), w.Denom())

	return n.Int64()
}

// The schedule places exactly floor(W(d)) arrivals in (0, d] at every
// instant: it is never early (no overdrive) and never more than the
// fraction of one request behind the plan (no systematic underdrive).
func TestScheduleIsTheExactIntegral(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	for trial := 0; trial < 60; trial++ {
		var p Plan
		for i := 0; i < 1+rng.Intn(3); i++ {
			p.Segments = append(p.Segments, Segment{
				Rate:     MilliRPS(1 + rng.Intn(20_000)),
				Duration: time.Duration(1+rng.Intn(9000)) * time.Millisecond,
			})
		}
		if err := p.Validate(); err != nil {
			t.Fatal(err)
		}
		s := p.Schedule()
		prev := time.Duration(0)
		for k := int64(1); k <= 400; k++ {
			at := s.Next()
			// Arrival k is the first nanosecond the plan has offered k
			// requests.
			if got := exactArrivalsBy(p, at); got < k {
				t.Fatalf("trial %d: arrival %d at %v is early: the plan has offered only %d", trial, k, at, got)
			}
			if got := exactArrivalsBy(p, at-1); got >= k {
				t.Fatalf("trial %d: arrival %d at %v is late: the plan offered it by %v", trial, k, at, at-1)
			}
			if p.ArrivalsBy(at) != k || p.ArrivalsBy(at-1) != k-1 || at <= prev {
				t.Fatalf("trial %d: ArrivalsBy disagrees with the schedule at arrival %d", trial, k)
			}
			prev = at
		}
	}
}

// A long window holds exactly the plan's offered requests, to within the
// one request a window edge can split.
func TestLongWindowRequestCount(t *testing.T) {
	for _, c := range []struct {
		plan   Plan
		window time.Duration
		want   int64
	}{
		{Steady(250), 12 * time.Minute, 180},
		{Steady(500), 12 * time.Minute, 360},
		{Steady(750), 12 * time.Minute, 540},
		{Steady(267), 12 * time.Minute, 192}, // 192.24
		{Steady(1000), time.Hour, 3600},
		// 12 bursts of 5 s at 0.75 plus 12 x 55 s at 0.3: 45 + 198.
		{Bursty(300, 750, 5*time.Second, time.Minute), 12 * time.Minute, 243},
	} {
		if got := c.plan.ArrivalsBy(c.window); got != c.want {
			t.Fatalf("%+v over %v: %d arrivals, want %d", c.plan, c.window, got, c.want)
		}
		s := c.plan.Schedule()
		n := int64(0)
		for s.Next() <= c.window {
			n++
		}
		if n != c.want {
			t.Fatalf("%+v: the schedule placed %d arrivals in %v, want %d", c.plan, n, c.window, c.want)
		}
	}
}

// No systematic overdrive at any rate the 1/rate-interval loop rounds: the
// realized mean over a long run never exceeds the requested rate, and lags
// it by less than one request.
func TestNoSystematicOverdrive(t *testing.T) {
	for _, r := range []MilliRPS{1, 3, 7, 250, 267, 333, 667, 750, 1000, 3000, 7000, 33_333, 99_999, MaxMilliRPS} {
		p := Steady(r)
		horizon := 6 * time.Hour
		got := p.ArrivalsBy(horizon)
		offered := new(big.Rat).Mul(big.NewRat(int64(r), 1000), big.NewRat(int64(horizon/time.Second), 1))
		offeredFloor := new(big.Int).Quo(offered.Num(), offered.Denom()).Int64()
		if got != offeredFloor {
			t.Fatalf("%s rps over %v: %d arrivals, offered %s", r, horizon, got, offered.RatString())
		}
		if mean := p.MeanRPS(); mean != r.RPS() {
			t.Fatalf("%s rps mean %v", r, mean)
		}
	}
}

// A burst with a fractional base keeps the driver's burst semantics: the
// first window of every period runs at the peak, the rest at the base.
func TestBurstWithFractionalBase(t *testing.T) {
	p := Bursty(300, 750, 5*time.Second, time.Minute)
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	if p.PeakRate() != 750 || p.Period() != time.Minute {
		t.Fatalf("peak %v period %v", p.PeakRate(), p.Period())
	}
	// Mean: (0.75*5 + 0.3*55)/60 = 0.3375 rps.
	if mean := p.MeanRPS(); mean != 0.3375 {
		t.Fatalf("mean %v want 0.3375", mean)
	}
	// Over 12 periods the bursts offer 45 requests, the base 198.
	var inBurst, inBase int64
	s := p.Schedule()
	for {
		at := s.Next()
		if at > 12*time.Minute {
			break
		}
		// An arrival at exactly the window end was offered by the burst.
		if phase := at % time.Minute; phase > 0 && phase <= 5*time.Second {
			inBurst++
		} else {
			inBase++
		}
	}
	if inBurst+inBase != 243 {
		t.Fatalf("burst plan placed %d+%d arrivals in 12 periods, want 243", inBurst, inBase)
	}
	// Per-second density inside the burst exceeds the base's by the ratio.
	if inBurst*55 <= inBase*5 {
		t.Fatalf("burst windows are not denser than the base: %d in bursts, %d in base", inBurst, inBase)
	}
	// Window bound: every 75 s window holds at least floor of its smallest
	// integral (one burst + 70 s of base = 3.75 + 21 = 24.75 requests).
	if got := p.MinArrivalsInWindow(75 * time.Second); got != 24 {
		t.Fatalf("min arrivals in 75 s = %d want 24", got)
	}
	if got := Steady(267).MinArrivalsInWindow(75 * time.Second); got != 20 {
		t.Fatalf("0.267 rps min arrivals in 75 s = %d want 20", got)
	}
	if got := Steady(266).MinArrivalsInWindow(75 * time.Second); got != 19 {
		t.Fatalf("0.266 rps min arrivals in 75 s = %d want 19", got)
	}
}

// The minimum-window bound is never above any observed window count.
func TestMinArrivalsInWindowIsALowerBound(t *testing.T) {
	rng := rand.New(rand.NewSource(11))
	for _, p := range []Plan{Steady(267), Steady(750), Bursty(300, 750, 5*time.Second, time.Minute), Bursty(1234, 4567, 7*time.Second, 23*time.Second)} {
		w := 75 * time.Second
		bound := p.MinArrivalsInWindow(w)
		for i := 0; i < 2000; i++ {
			from := time.Duration(rng.Int63n(int64(30 * time.Minute)))
			if n := p.ArrivalsIn(from, from+w); n < bound {
				t.Fatalf("%+v: window at %v holds %d < bound %d", p, from, n, bound)
			}
		}
	}
}

func TestInvalidPlansAreRefused(t *testing.T) {
	for _, p := range []Plan{
		{},
		Steady(0),
		Steady(-5),
		Steady(MaxMilliRPS + 1),
		{Segments: []Segment{{Rate: 500, Duration: 0}}},
		{Segments: []Segment{{Rate: 500, Duration: 2 * time.Hour}}},
	} {
		if err := p.Validate(); !errors.Is(err, ErrInvalidPlan) {
			t.Fatalf("%+v accepted: %v", p, err)
		}
	}
	if FromRPS(3) != 3000 || MilliRPS(267).String() != "0.267" || MilliRPS(12500).String() != "12.500" {
		t.Fatal("exact rate conversions")
	}
}
