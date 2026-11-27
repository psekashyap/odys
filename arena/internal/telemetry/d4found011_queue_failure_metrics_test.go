package telemetry

import (
	"strings"
	"testing"
)

func TestD4Found011QueueFailureMetricsAreBoundedAndProviderNeutral(
	t *testing.T,
) {
	metrics, err := NewMetrics("svc-014")
	if err != nil {
		t.Fatal(err)
	}

	metrics.IncQueuePoison(
		"q0",
		"invalid_event_id",
	)
	metrics.IncQueuePoison(
		"q0",
		"event_id_message_id_mismatch",
	)

	metrics.IncQueueRetry(
		"q0",
		"handler_error",
	)
	metrics.IncQueueRetry(
		"q0",
		"handler_panic",
	)

	metrics.IncQueueDLQPublish(
		"q0",
		"success",
	)
	metrics.IncQueueDLQPublish(
		"q0",
		"failure",
	)

	// Hostile unbounded/provider-private values must never
	// become label values.
	metrics.IncQueuePoison(
		"q0",
		"kafka-topic-orders-private",
	)
	metrics.IncQueueRetry(
		"q0",
		"evt-private-123",
	)
	metrics.IncQueueDLQPublish(
		"q0",
		"rabbit-routing-key-private",
	)

	body := scrapeMetrics(
		t,
		metrics,
	)

	required := []string{
		`queue_poison_total{queue_slot="q0",reason="invalid_event_id",service="svc-014"} 1`,
		`queue_poison_total{queue_slot="q0",reason="event_id_message_id_mismatch",service="svc-014"} 1`,
		`queue_retry_total{queue_slot="q0",reason="handler_error",service="svc-014"} 1`,
		`queue_retry_total{queue_slot="q0",reason="handler_panic",service="svc-014"} 1`,
		`queue_dlq_publish_total{outcome="success",queue_slot="q0",service="svc-014"} 1`,
		`queue_dlq_publish_total{outcome="failure",queue_slot="q0",service="svc-014"} 1`,
	}

	for _, want := range required {
		if !strings.Contains(
			body,
			want,
		) {
			t.Fatalf(
				"required queue failure metric missing %q:\n%s",
				want,
				body,
			)
		}
	}

	for _, forbidden := range []string{
		"kafka-topic-orders-private",
		"evt-private-123",
		"rabbit-routing-key-private",
		`event_id=`,
		`trace_id=`,
		`order_id=`,
		`topic=`,
		`partition=`,
		`provider=`,
		`queue_name=`,
		`routing_key=`,
		`delivery_tag=`,
		`consumer_group=`,
		`stream=`,
	} {
		if strings.Contains(
			body,
			forbidden,
		) {
			t.Fatalf(
				"queue failure metrics leaked forbidden identity %q:\n%s",
				forbidden,
				body,
			)
		}
	}
}
