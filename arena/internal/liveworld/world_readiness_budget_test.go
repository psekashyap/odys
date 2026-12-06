package liveworld

import (
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/readiness"
)

func TestD4BLK5ProductionUsesFourMinuteWorldReadinessBudget(
	t *testing.T,
) {
	deps := productionDependencies()

	const want = 4 * time.Minute

	if deps.ReadinessOptions.Timeout != want {
		t.Fatalf(
			"D4-BLK-5 production readiness timeout=%v want %v",
			deps.ReadinessOptions.Timeout,
			want,
		)
	}

	if deps.ReadinessOptions.Timeout >
		readiness.MaxReadinessTimeout {
		t.Fatalf(
			"D4-BLK-5 production timeout=%v exceeds readiness maximum=%v",
			deps.ReadinessOptions.Timeout,
			readiness.MaxReadinessTimeout,
		)
	}
}
