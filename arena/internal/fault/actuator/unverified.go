package actuator

import (
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

// Provider families of the post-DAY4_FINAL providers. They are declared here
// as open Kind identifiers; the provider package is unchanged.
const (
	KindKafka    provider.Kind = "kafka"
	KindRabbitMQ provider.Kind = "rabbitmq"
	KindMinIO    provider.Kind = "minio"
)

// Exact IDs of the IMPLEMENTED_UNVERIFIED actuators.
const (
	ActuatorKafkaConsumerSlowdown  = "F-KAFKA-CONSUMER-SLOWDOWN"
	ActuatorRabbitConsumerSlowdown = "F-RABBIT-CONSUMER-SLOWDOWN"
	ActuatorMinIOLatency           = "F-MINIO-LATENCY"
)

// The three definitions below are contract-complete. What is unverified is
// the provider-specific plumbing behind them: the real provider.Handle for
// each Kind and Operation (live/) and the runtime paths it drives. None of it
// has been executed against a real provider.
//
//   - Kafka: the existing franz-go fetch pause on the existing consumer
//     client (queue.KafkaFetchPauser). A fetch pause never expires on its own,
//     so recovery is CONTROLLER_RECONCILE: only Recover resumes it, and only
//     the pause this actuator introduced.
//   - RabbitMQ: the arena-node CONSUMER_SLOWDOWN handler-path delay, which
//     self-expires at its absolute deadline: TARGET_NATIVE_TTL. It is a
//     consumer/handler-path slowdown, not a broker slowdown.
//   - MinIO: the arena-node DATASTORE_LATENCY client-path delay at the
//     datastore-operation boundary, which self-expires: TARGET_NATIVE_TTL. It
//     is client-path/datastore-operation latency, not a MinIO server slowdown.
//
// No broker, offset, queue, bucket or object is edited, deleted, restarted or
// replaced by any of them.

// UNVERIFIED(F-KAFKA-CONSUMER-SLOWDOWN): provider plumbing implemented but never
// executed against a real broker. Registry-disabled until post-DAY4_FINAL qualification.
var defKafkaConsumerSlowdown = Definition{
	ID: ActuatorKafkaConsumerSlowdown,
	Requirements: Requirements{
		Provider:  KindKafka,
		Operation: "kafka.fetch_pause",
		Params: map[string]ParamBound{
			// -1 pauses the whole topic; N >= 0 pauses only partition N (the
			// narrowest target the frozen contract can carry).
			"partition": {Min: -1, Max: 1 << 20},
		},
	},
	RecoveryMode:      fault.ControllerReconcile,
	RecoveryRationale: "A franz-go fetch pause on the existing consumer client persists until resumed and has no expiry of its own, so the controller must issue the resume. Recovery resumes only the pause this actuator introduced and never a pre-existing one. Offsets, commits, topics, consumer groups and brokers are never touched.",
	AffectedSignal:    "fetch_held_polls",
}

// UNVERIFIED(F-RABBIT-CONSUMER-SLOWDOWN): provider plumbing implemented but never
// executed against a real broker. Registry-disabled until post-DAY4_FINAL qualification.
var defRabbitConsumerSlowdown = Definition{
	ID: ActuatorRabbitConsumerSlowdown,
	Requirements: Requirements{
		Provider:  KindRabbitMQ,
		Operation: "rabbitmq.consumer_slowdown",
		Params: map[string]ParamBound{
			"delay_ms": {Min: 1, Max: 10000},
		},
	},
	RecoveryMode:      fault.TargetNativeTTL,
	RecoveryRationale: "The CONSUMER_SLOWDOWN runtime intervention delays each delivery in the handler path of one local queue slot, before processing and acknowledgement, and removes itself at its absolute deadline inside arena-node. It is a consumer/handler-path slowdown, not a broker slowdown: queues, QoS, channels and the broker are never touched, deleted, purged, restarted or replaced.",
	AffectedSignal:    "consumer_delayed_messages",
}

// UNVERIFIED(F-MINIO-LATENCY): provider plumbing implemented but never
// executed against a real provider. Registry-disabled until post-DAY4_FINAL qualification.
var defMinIOLatency = Definition{
	ID: ActuatorMinIOLatency,
	Requirements: Requirements{
		Provider:  KindMinIO,
		Operation: "minio.latency",
		Params: map[string]ParamBound{
			"latency_ms": {Min: 1, Max: 10000},
		},
	},
	RecoveryMode:      fault.TargetNativeTTL,
	RecoveryRationale: "The DATASTORE_LATENCY runtime intervention adds client-path latency at the arena-node datastore-operation boundary of one local slot, inside the operation's tracing and metrics interval, and removes itself at its absolute deadline inside arena-node. It is client-path/datastore-operation latency, not a MinIO server slowdown: objects and buckets are never deleted, corrupted or mutated and MinIO is never restarted or replaced.",
	AffectedSignal:    "client_path_delayed_ops",
}

func unverified(def Definition) Registration {
	return Registration{Definition: def, Unverified: true, New: func(env Env) fault.Actuator { return newImpl(def, env) }}
}

// UnverifiedRegistrations lists the IMPLEMENTED_UNVERIFIED actuators.
func UnverifiedRegistrations() []Registration {
	return []Registration{
		unverified(defKafkaConsumerSlowdown),
		unverified(defRabbitConsumerSlowdown),
		unverified(defMinIOLatency),
	}
}
