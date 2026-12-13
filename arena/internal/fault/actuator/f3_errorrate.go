package actuator

import (
	"github.com/psekashyap/odys/arena/internal/fault"
)

// ActuatorErrorRate (F3) injects a bounded service error rate through the
// arena-node workload control path.
const ActuatorErrorRate = "F-ERROR-RATE"

var defF3 = Definition{
	ID: ActuatorErrorRate,
	Requirements: Requirements{
		Provider:  KindWorkloadControl,
		Operation: "workload.error_rate",
		Params: map[string]ParamBound{
			"error_ppm": {Min: 1, Max: 1000000},
		},
	},
	RecoveryMode:      fault.TargetNativeTTL,
	RecoveryRationale: "The SERVICE_ERROR_RATE runtime intervention carries an absolute deadline and removes itself inside arena-node when it passes, with or without the controller.",
	AffectedSignal:    "failed_ops",
}

func regF3() Registration {
	return Registration{Definition: defF3, New: func(env Env) fault.Actuator { return newImpl(defF3, env) }}
}
