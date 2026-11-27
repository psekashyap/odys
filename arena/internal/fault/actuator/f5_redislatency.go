package actuator

import (
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

// ActuatorRedisLatency (F5) adds bounded REDIS_CLIENT_PATH_LATENCY: delay at
// the arena-node Redis datastore-operation boundary of one local slot, inside
// the operation's tracing interval. It does not slow the Redis server and
// never restarts, destroys or replaces it. The external ID is unchanged.
const ActuatorRedisLatency = "F-REDIS-LATENCY"

var defF5 = Definition{
	ID: ActuatorRedisLatency,
	Requirements: Requirements{
		Provider:  provider.KindRedis,
		Operation: "redis.latency",
		Params: map[string]ParamBound{
			"latency_ms": {Min: 1, Max: 10000},
		},
	},
	RecoveryMode:      fault.TargetNativeTTL,
	RecoveryRationale: "The DATASTORE_LATENCY runtime intervention adds client-path latency at the arena-node datastore-operation boundary of one local slot and removes itself at its absolute deadline inside arena-node. The Redis server is never slowed, restarted, destroyed or replaced.",
	AffectedSignal:    "client_path_delayed_ops",
}

func regF5() Registration {
	return Registration{Definition: defF5, New: func(env Env) fault.Actuator { return newImpl(defF5, env) }}
}
