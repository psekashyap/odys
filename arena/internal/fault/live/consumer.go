package live

import (
	"github.com/psekashyap/odys/arena/internal/intervention"
)

// Provider-specific mapping for F-RABBIT-CONSUMER-SLOWDOWN: the arena-node
// CONSUMER_SLOWDOWN runtime intervention, driven through the existing
// controlHandle (`kubectl exec ... /arena-node control`) on the local queue
// slot (qN) of the target. The delay is added inside arena-node, in the
// handler path, before a delivered message is processed and acknowledged. It
// is a consumer/handler-path slowdown, NOT a RabbitMQ broker slowdown.
// Queues, QoS, consumer tags, channels and the broker are never touched, so no
// second AMQP client, auth or TLS stack exists here.
//
// Kafka does not use this operation: F-KAFKA-CONSUMER-SLOWDOWN is the
// franz-go fetch pause in kafka.go.
//
// D4-BLK-1 (RabbitMQ broker replacement) is repaired only in part, offline
// and not live-verified: arena-node's application publisher and the
// consumer's DLQ publisher share one recovering publish session that reopens
// after a failed publish (bounded retry; the failed message is never
// replayed). The consumer has no in-process reconnect: a lost connection ends
// it with a connection-lost error, the process exits and the container
// restart reconnects (unacknowledged deliveries are redelivered). This
// operation does not compensate for either: a broker replacement seen during
// a run is still recorded as BLOCKED_BY_DAY4, never worked around.

func init() {
	// UNVERIFIED(F-RABBIT-CONSUMER-SLOWDOWN): provider plumbing implemented but never
	// executed against a real broker. Registry-disabled until post-DAY4_FINAL qualification.
	controlOps["rabbitmq.consumer_slowdown"] = controlOp{
		op: intervention.ConsumerSlowdown, slot: true, provider: "rabbitmq", param: "delay_ms",
	}
}
