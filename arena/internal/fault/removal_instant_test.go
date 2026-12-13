package fault

import (
	"testing"
	"time"
)

func TestV7RemovalInstantUsesValidTargetTransitionOnly(t *testing.T) {
	applied := time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)
	now := applied.Add(4 * time.Minute)
	for _, tc := range []struct {
		name          string
		cleared, want time.Time
	}{
		{"fast F1 replacement", applied.Add(3 * time.Second), applied.Add(3 * time.Second)},
		{"no target timestamp", time.Time{}, now},
		{"future timestamp", now.Add(time.Second), now},
		{"before application", applied.Add(-time.Second), now},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := removalInstant(now, applied, tc.cleared); !got.Equal(tc.want) {
				t.Fatalf("RemovedAt=%s want %s", got, tc.want)
			}
		})
	}
}
