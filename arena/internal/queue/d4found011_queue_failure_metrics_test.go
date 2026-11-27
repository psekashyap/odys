package queue

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
)

type d4Found011MetricRecorder struct {
	poison []string
	retry  []string
	dlq    []string
}

func (m *d4Found011MetricRecorder) SetQueueDepth(
	string,
	float64,
) {
}

func (m *d4Found011MetricRecorder) ObserveQueueConsume(
	string,
	time.Duration,
) {
}

func (m *d4Found011MetricRecorder) IncQueuePoison(
	queueSlot string,
	reason string,
) {
	m.poison = append(
		m.poison,
		queueSlot+"|"+reason,
	)
}

func (m *d4Found011MetricRecorder) IncQueueRetry(
	queueSlot string,
	reason string,
) {
	m.retry = append(
		m.retry,
		queueSlot+"|"+reason,
	)
}

func (m *d4Found011MetricRecorder) IncQueueDLQPublish(
	queueSlot string,
	outcome string,
) {
	m.dlq = append(
		m.dlq,
		queueSlot+"|"+outcome,
	)
}

func d4Found011Slots(
	t *testing.T,
	queueName string,
) config.SlotAssignments {
	t.Helper()

	cfg := config.Config{
		Consumers: []config.ConsumerConfig{
			{
				Queue: queueName,
			},
		},
	}

	slots := config.AssignSlots(
		cfg,
	)

	slot, ok := slots.QueueSlot(
		queueName,
	)
	if !ok {
		t.Fatalf(
			"queue %q did not receive local slot",
			queueName,
		)
	}

	if slot != "q0" {
		t.Fatalf(
			"queue slot=%q want=q0",
			slot,
		)
	}

	return slots
}

func TestD4Found011ProviderNeutralHelpersUseOnlyLocalQueueSlot(
	t *testing.T,
) {
	const privateQueue = "orders-provider-private-topic-stream"

	slots := d4Found011Slots(
		t,
		privateQueue,
	)

	recorder :=
		&d4Found011MetricRecorder{}

	recordQueuePoison(
		recorder,
		slots,
		privateQueue,
		queuePoisonInvalidEventID,
	)

	recordQueuePoison(
		recorder,
		slots,
		privateQueue,
		queuePoisonEventIDMismatch,
	)

	recordQueueRetry(
		recorder,
		slots,
		privateQueue,
		errors.New(
			"private provider handler failure",
		),
	)

	recordQueueRetry(
		recorder,
		slots,
		privateQueue,
		errQueueHandlerPanicked,
	)

	recordQueueDLQPublish(
		recorder,
		slots,
		privateQueue,
		queueDLQPublishSuccess,
	)

	recordQueueDLQPublish(
		recorder,
		slots,
		privateQueue,
		queueDLQPublishFailure,
	)

	if got := strings.Join(
		recorder.poison,
		",",
	); got !=
		"q0|invalid_event_id,"+
			"q0|event_id_message_id_mismatch" {
		t.Fatalf(
			"poison metrics=%q",
			got,
		)
	}

	if got := strings.Join(
		recorder.retry,
		",",
	); got !=
		"q0|handler_error,"+
			"q0|handler_panic" {
		t.Fatalf(
			"retry metrics=%q",
			got,
		)
	}

	if got := strings.Join(
		recorder.dlq,
		",",
	); got !=
		"q0|success,q0|failure" {
		t.Fatalf(
			"DLQ metrics=%q",
			got,
		)
	}

	combined :=
		strings.Join(
			append(
				append(
					append(
						[]string{},
						recorder.poison...,
					),
					recorder.retry...,
				),
				recorder.dlq...,
			),
			",",
		)

	if strings.Contains(
		combined,
		privateQueue,
	) {
		t.Fatalf(
			"metric recorder leaked provider identity %q",
			privateQueue,
		)
	}
}

func TestD4Found011PoisonReasonIsClosedEnum(
	t *testing.T,
) {
	const privateQueue = "orders-secret"

	slots := d4Found011Slots(
		t,
		privateQueue,
	)

	recorder :=
		&d4Found011MetricRecorder{}

	recordQueuePoison(
		recorder,
		slots,
		privateQueue,
		"user-controlled-unbounded-reason",
	)

	recordQueueDLQPublish(
		recorder,
		slots,
		privateQueue,
		"user-controlled-unbounded-outcome",
	)

	if len(recorder.poison) != 0 {
		t.Fatalf(
			"unbounded poison reason accepted: %v",
			recorder.poison,
		)
	}

	if len(recorder.dlq) != 0 {
		t.Fatalf(
			"unbounded DLQ outcome accepted: %v",
			recorder.dlq,
		)
	}
}

func TestD4Found011FilteredMetricsPreserveOptionalCapabilities(
	t *testing.T,
) {
	recorder :=
		&d4Found011MetricRecorder{}

	filtered :=
		&filteredQueueMetrics{
			delegate: recorder,
		}

	filtered.IncQueuePoison(
		"q0",
		queuePoisonInvalidEventID,
	)

	filtered.IncQueueRetry(
		"q0",
		queueRetryHandlerPanic,
	)

	filtered.IncQueueDLQPublish(
		"q0",
		queueDLQPublishFailure,
	)

	if len(recorder.poison) != 1 ||
		len(recorder.retry) != 1 ||
		len(recorder.dlq) != 1 {
		t.Fatalf(
			"optional capability delegation failed: poison=%v retry=%v dlq=%v",
			recorder.poison,
			recorder.retry,
			recorder.dlq,
		)
	}
}

func d4Found011Function(
	t *testing.T,
	source string,
	signature string,
) string {
	t.Helper()

	start := strings.Index(
		source,
		signature,
	)
	if start < 0 {
		t.Fatalf(
			"function %q not found",
			signature,
		)
	}

	relative := strings.Index(
		source[start+1:],
		"\nfunc ",
	)

	if relative < 0 {
		return source[start:]
	}

	end :=
		start +
			1 +
			relative

	return source[start:end]
}

func TestD4Found011AllProvidersReachProviderNeutralMetricHelpers(
	t *testing.T,
) {
	type providerExpectation struct {
		file             string
		settleSignature  string
		processSignature string
		poisonCalls      int
		retryCalls       int
		settleDLQCalls   int
		processDLQCalls  int
	}

	cases := []providerExpectation{
		{
			file:             "queue.go",
			settleSignature:  "func (r *ConsumerRunner) settlePoisonMessage(",
			processSignature: "func (r *ConsumerRunner) processMessage(",
			poisonCalls:      1,
			retryCalls:       1,
			settleDLQCalls:   2,
			processDLQCalls:  2,
		},
		{
			file:             "kafka.go",
			settleSignature:  "func (r *KafkaConsumerRunner) settlePoisonRecord(",
			processSignature: "func (r *KafkaConsumerRunner) processRecord(",
			poisonCalls:      1,
			retryCalls:       1,
			settleDLQCalls:   2,
			processDLQCalls:  2,
		},
		{
			file:             "rabbitmq.go",
			settleSignature:  "func (r *RabbitConsumerRunner) settlePoisonDelivery(",
			processSignature: "func (r *RabbitConsumerRunner) processDelivery(",
			poisonCalls:      2,
			retryCalls:       1,
			settleDLQCalls:   2,
			processDLQCalls:  2,
		},
	}

	for _, tc := range cases {
		raw, err := os.ReadFile(
			tc.file,
		)
		if err != nil {
			t.Fatalf(
				"read %s: %v",
				tc.file,
				err,
			)
		}

		source := string(raw)

		settle :=
			d4Found011Function(
				t,
				source,
				tc.settleSignature,
			)

		process :=
			d4Found011Function(
				t,
				source,
				tc.processSignature,
			)

		if got := strings.Count(
			process,
			"recordQueuePoison(",
		); got != tc.poisonCalls {
			t.Fatalf(
				"%s poison metric calls=%d want=%d",
				tc.file,
				got,
				tc.poisonCalls,
			)
		}

		if got := strings.Count(
			process,
			"recordQueueRetry(",
		); got != tc.retryCalls {
			t.Fatalf(
				"%s retry metric calls=%d want=%d",
				tc.file,
				got,
				tc.retryCalls,
			)
		}

		if got := strings.Count(
			settle,
			"recordQueueDLQPublish(",
		); got != tc.settleDLQCalls {
			t.Fatalf(
				"%s poison DLQ metric calls=%d want=%d",
				tc.file,
				got,
				tc.settleDLQCalls,
			)
		}

		if got := strings.Count(
			process,
			"recordQueueDLQPublish(",
		); got != tc.processDLQCalls {
			t.Fatalf(
				"%s terminal DLQ metric calls=%d want=%d",
				tc.file,
				got,
				tc.processDLQCalls,
			)
		}

		for _, body := range []string{
			settle,
			process,
		} {
			if strings.Contains(
				body,
				"IncQueuePoison(",
			) ||
				strings.Contains(
					body,
					"IncQueueRetry(",
				) ||
				strings.Contains(
					body,
					"IncQueueDLQPublish(",
				) {
				t.Fatalf(
					"%s bypasses provider-neutral helper abstraction",
					tc.file,
				)
			}
		}
	}
}

// Compile-time evidence that the base interface remains intentionally
// small. Existing recorders are not forced to implement failure metrics.
var _ MetricsRecorder = (*d4Found011MetricRecorder)(nil)

// Avoid unused context import if the base interface evolves during
// hostile review without accidentally hiding that change.
var _ = context.Background
