package actuator

import (
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

// ActuatorPostgresLock (F4) is deterministic held-lock contention:
// BEGIN; SELECT ... FOR UPDATE; hold for a bounded interval; release. It is
// deliberately not a deadlock: one session holds, others wait.
const ActuatorPostgresLock = "F-PG-LOCK-CONTENTION"

var defF4 = Definition{
	ID: ActuatorPostgresLock,
	Requirements: Requirements{
		Provider:  provider.KindPostgreSQL,
		Operation: "postgres.held_lock",
		Params: map[string]ParamBound{
			"hold_ms":   {Min: 100, Max: 300000},
			"lock_rows": {Min: 1, Max: 100},
		},
	},
	RecoveryMode:      fault.TargetNativeTTL,
	RecoveryRationale: "The lock is held by one transaction whose idle_in_transaction_session_timeout bounds the hold; PostgreSQL itself terminates the session and releases the lock, with or without the controller.",
	AffectedSignal:    "lock_waiting_ops",
}

func regF4() Registration {
	return Registration{Definition: defF4, New: func(env Env) fault.Actuator { return newImpl(defF4, env) }}
}
