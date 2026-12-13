package episodeharness

import (
	"testing"
	"time"
)

func TestAlignObservationStartIsTheNextWholeSecond(t *testing.T) {
	base := time.Date(2026, 11, 24, 12, 0, 7, 0, time.UTC)
	for _, c := range []struct{ in, want time.Time }{
		{base, base},
		{base.Add(1), base.Add(time.Second)},
		{base.Add(456789123), base.Add(time.Second)},
		{base.Add(999999999), base.Add(time.Second)},
	} {
		got := alignObservationStart(c.in)
		if !got.Equal(c.want) || got.Before(c.in) || got.Nanosecond() != 0 {
			t.Fatalf("align(%s) = %s, want %s", c.in.Format(time.RFC3339Nano), got.Format(time.RFC3339Nano), c.want.Format(time.RFC3339Nano))
		}
		// every fault instant is t0 plus whole seconds: no fraction survives
		if d := got.Add(90 * time.Second).Add(OnsetResolution * 37); d.Nanosecond() != 0 {
			t.Fatalf("deadline %s has a fraction", d.Format(time.RFC3339Nano))
		}
	}
}
