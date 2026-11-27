// Package families is the fault-family table ODYS displays. It is
// evaluator-class presentation data and is pinned by test to the code
// mapping in ops/factory/supervisor/arena_factory.py (ACTUATOR), never to
// prose documentation: the Day 9 README and ARCHITECTURE call F03 "Postgres
// lock", but the code maps F03 to F-ERROR-RATE and F04 to
// F-PG-LOCK-CONTENTION.
package families

// Family is one Day 9 fault family.
type Family struct {
	Code       string `json:"code"`
	ActuatorID string `json:"actuator_id"`
	Label      string `json:"label"`
}

// All is the table in family-code order.
var All = []Family{
	{"F01", "F-POD-CRASH", "Pod crash"},
	{"F02", "F-SERVICE-LATENCY", "Service latency"},
	{"F03", "F-ERROR-RATE", "Error rate"},
	{"F04", "F-PG-LOCK-CONTENTION", "Postgres lock contention"},
	{"F05", "F-REDIS-LATENCY", "Redis latency"},
	{"F06", "F-BAD-DEPLOY", "Bad deploy"},
	{"F07", "F-KAFKA-CONSUMER-SLOWDOWN", "Kafka consumer slowdown"},
	{"F08", "F-RABBIT-CONSUMER-SLOWDOWN", "RabbitMQ consumer slowdown"},
	{"F09", "F-MINIO-LATENCY", "MinIO latency"},
}

// ByCode returns the family for code.
func ByCode(code string) (Family, bool) {
	for _, f := range All {
		if f.Code == code {
			return f, true
		}
	}

	return Family{}, false
}
