package queue

import (
	"os"
	"strings"
	"testing"
)

func TestD4Found004TraceSourceContainsNoGlobalTopologyIdentity(
	t *testing.T,
) {
	t.Parallel()

	type sourceRule struct {
		path      string
		forbidden []string
		required  []string
	}

	rules := []sourceRule{
		{
			path: "../datastore/executor.go",
			forbidden: []string{
				`"db.system"`,
				`"arena.datastore.ref"`,
				`"server.address"`,
			},
			required: []string{
				`"arena.datastore.slot"`,
				`"db.operation.name"`,
				`"arena.endpoint.index"`,
			},
		},
		{
			path: "../downstream/downstream.go",
			forbidden: []string{
				`"arena.call.target"`,
				`"arena.call.resolved_address"`,
				`"server.address"`,
				"otelhttp.NewTransport",
			},
			required: []string{
				`"arena.call.slot"`,
				`"http.request.method"`,
				`"http.response.status_code"`,
				"propagator.Inject(",
			},
		},
		{
			path: "queue.go",
			forbidden: []string{
				`"messaging.system"`,
				`"messaging.destination.name"`,
				`"redis.stream publish"`,
				`"redis.stream consume"`,
			},
			required: []string{
				`"arena.queue.slot"`,
				`"messaging.message.id"`,
				`"arena.consumer.attempt"`,
				`queueTracerName      = "arena/queue"`,
			},
		},
		{
			path: "kafka.go",
			forbidden: []string{
				`"messaging.system"`,
				`"messaging.destination.name"`,
				`"messaging.kafka.partition"`,
				`"messaging.kafka.offset"`,
				`"arena/queue/kafka"`,
				`"kafka publish"`,
				`"kafka consume"`,
			},
			required: []string{
				"queuePublishSpanName",
				"queueConsumeSpanName",
				"queueConsumerTraceAttributes(",
			},
		},
		{
			path: "rabbitmq.go",
			forbidden: []string{
				`"messaging.system"`,
				`"messaging.destination.name"`,
				`"messaging.rabbitmq.redelivered"`,
				`"arena/queue/rabbitmq"`,
				`"rabbitmq publish"`,
				`"rabbitmq consume"`,
			},
			required: []string{
				"queuePublishSpanName",
				"queueConsumeSpanName",
				"queueConsumerTraceAttributes(",
			},
		},
	}

	for _, rule := range rules {
		rule := rule

		t.Run(
			rule.path,
			func(t *testing.T) {
				raw, err := os.ReadFile(
					rule.path,
				)
				if err != nil {
					t.Fatalf(
						"read %s: %v",
						rule.path,
						err,
					)
				}

				source := string(raw)

				for _, forbidden := range rule.forbidden {
					if strings.Contains(
						source,
						forbidden,
					) {
						t.Fatalf(
							"%s contains forbidden trace token %q",
							rule.path,
							forbidden,
						)
					}
				}

				for _, required := range rule.required {
					if !strings.Contains(
						source,
						required,
					) {
						t.Fatalf(
							"%s missing required sanitized trace token %q",
							rule.path,
							required,
						)
					}
				}
			},
		)
	}
}
