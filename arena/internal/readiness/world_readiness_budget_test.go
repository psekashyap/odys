package readiness

import (
	"testing"
	"time"
)

func TestD4BLK5FourMinuteWorldReadinessBudgetIsAdmitted(
	t *testing.T,
) {
	options := Options{
		Timeout:      4 * time.Minute,
		PollInterval: time.Second,
		ProbeTimeout: 15 * time.Second,
	}

	if err := options.validate(); err != nil {
		t.Fatalf(
			"D4-BLK-5 4m readiness budget rejected: %v",
			err,
		)
	}

	if MaxReadinessTimeout != 4*time.Minute {
		t.Fatalf(
			"D4-BLK-5 MaxReadinessTimeout=%v want %v",
			MaxReadinessTimeout,
			4*time.Minute,
		)
	}
}
