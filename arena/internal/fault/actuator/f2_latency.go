package actuator

import (
	"github.com/psekashyap/odys/arena/internal/fault"
)

// ActuatorServiceLatency (F2) injects bounded service latency through the
// arena-node workload control path.
const ActuatorServiceLatency = "F-SERVICE-LATENCY"

var defF2 = Definition{
	ID: ActuatorServiceLatency,
	Requirements: Requirements{
		Provider:  KindWorkloadControl,
		Operation: "workload.latency",
		Params: map[string]ParamBound{
			"latency_ms": {Min: 1, Max: 30000},
		},
	},
	RecoveryMode:      fault.TargetNativeTTL,
	RecoveryRationale: "The SERVICE_LATENCY runtime intervention carries an absolute deadline and removes itself inside arena-node when it passes, with or without the controller.",
	AffectedSignal:    "delayed_ops",
}

func regF2() Registration {
	return Registration{Definition: defF2, New: func(env Env) fault.Actuator { return newImpl(defF2, env) }}
}
