package telemetry

import (
	"fmt"
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

type Metrics struct {
	registry *prometheus.Registry
	service  string

	httpRequests *prometheus.CounterVec
	httpDuration *prometheus.HistogramVec

	downstreamCalls    *prometheus.CounterVec
	downstreamDuration *prometheus.HistogramVec
	// DBLV-004: first attempts and retries are counted apart, and retries
	// the retry-subtree rule (DBLV-001) suppressed are counted.
	downstreamAttempts        *prometheus.CounterVec
	downstreamRetrySuppressed *prometheus.CounterVec

	queueDepth           *prometheus.GaugeVec
	queueDepthKnown      *prometheus.GaugeVec
	queueConsumeDuration *prometheus.HistogramVec
	queuePoison          *prometheus.CounterVec
	queueRetry           *prometheus.CounterVec
	queueDLQPublish      *prometheus.CounterVec
	// C-F08: RabbitMQ deliveries the broker marked redelivered. A vector
	// child exists only after the first redelivery, so a run without one
	// keeps a byte-identical exposition.
	queueRedelivered *prometheus.CounterVec
	// C13 F07 evidence (kafka_offsets.go): broker-side per-partition
	// offsets of a Kafka consumer's group. Not part of the BrainView metric
	// plane (brainview.metricFamilies), so never Brain-visible; the
	// Prometheus export keeps them as evaluator evidence.
	queueKafkaOffset        *prometheus.GaugeVec
	queueKafkaOffsetSampled *prometheus.GaugeVec

	datastoreOps        *prometheus.CounterVec
	datastoreDuration   *prometheus.HistogramVec
	datastoreObjectSize *prometheus.HistogramVec

	inflightRequests *prometheus.GaugeVec
	shedRequests     *prometheus.CounterVec
}

func NewMetrics(service string) (*Metrics, error) {
	return NewMetricsWithLatencyBuckets(service, nil)
}

// NewMetricsWithLatencyBuckets is NewMetrics with explicit latency
// histogram bounds (config telemetry.histogram_buckets_s) for the four
// latency histograms; nil keeps prometheus.DefBuckets (NewMetrics, byte for
// byte the same exposition).
func NewMetricsWithLatencyBuckets(service string, latencyBuckets []float64) (*Metrics, error) {
	if service == "" {
		return nil, fmt.Errorf("service name is required")
	}
	latency := prometheus.DefBuckets
	if latencyBuckets != nil {
		for i, b := range latencyBuckets {
			if b <= 0 || (i > 0 && b <= latencyBuckets[i-1]) {
				return nil, fmt.Errorf("latency buckets must be strictly ascending positive bounds")
			}
		}
		latency = append([]float64(nil), latencyBuckets...)
	}

	m := &Metrics{
		registry: prometheus.NewRegistry(),
		service:  service,

		httpRequests: prometheus.NewCounterVec(
			prometheus.CounterOpts{
				Name: "http_requests_total",
				Help: "Total HTTP requests handled by the service.",
			},
			[]string{"service", "endpoint", "status"},
		),

		httpDuration: prometheus.NewHistogramVec(
			prometheus.HistogramOpts{
				Name:    "http_request_duration_seconds",
				Help:    "HTTP request duration in seconds.",
				Buckets: latency,
			},
			[]string{"service", "endpoint"},
		),

		downstreamCalls: prometheus.NewCounterVec(
			prometheus.CounterOpts{
				Name: "downstream_calls_total",
				Help: "Total downstream call attempts by local call slot and outcome.",
			},
			[]string{"service", "call_slot", "outcome"},
		),

		downstreamDuration: prometheus.NewHistogramVec(
			prometheus.HistogramOpts{
				Name:    "downstream_duration_seconds",
				Help:    "Downstream call duration in seconds by local call slot.",
				Buckets: latency,
			},
			[]string{"service", "call_slot"},
		),

		downstreamAttempts: prometheus.NewCounterVec(
			prometheus.CounterOpts{
				Name: "downstream_attempts_total",
				Help: "Downstream HTTP attempts by local call slot, first attempt or retry.",
			},
			[]string{"service", "call_slot", "attempt"},
		),
		downstreamRetrySuppressed: prometheus.NewCounterVec(
			prometheus.CounterOpts{
				Name: "downstream_retry_suppressed_total",
				Help: "Downstream calls attempted once because they ran inside a retry subtree.",
			},
			[]string{"service", "call_slot"},
		),

		queueDepth: prometheus.NewGaugeVec(
			prometheus.GaugeOpts{
				Name: "queue_depth",
				Help: "Outstanding queue work owed to this service consumer by service-local queue slot.",
			},
			[]string{"service", "queue_slot"},
		),
		queueDepthKnown: prometheus.NewGaugeVec(
			prometheus.GaugeOpts{
				Name: "queue_depth_known",
				Help: "Whether the latest queue backlog observation is complete (1) or unavailable (0).",
			},
			[]string{"service", "queue_slot"},
		),

		queueConsumeDuration: prometheus.NewHistogramVec(
			prometheus.HistogramOpts{
				Name:    "queue_consume_duration_seconds",
				Help:    "Queue message consumption duration in seconds.",
				Buckets: latency,
			},
			[]string{"service", "queue_slot"},
		),
		queuePoison: prometheus.NewCounterVec(
			prometheus.CounterOpts{
				Name: "queue_poison_total",
				Help: "Terminal malformed queue inputs by service-local queue slot and bounded reason.",
			},
			[]string{"service", "queue_slot", "reason"},
		),
		queueRetry: prometheus.NewCounterVec(
			prometheus.CounterOpts{
				Name: "queue_retry_total",
				Help: "Queue handler retries actually scheduled after failed attempts by bounded reason.",
			},
			[]string{"service", "queue_slot", "reason"},
		),
		queueDLQPublish: prometheus.NewCounterVec(
			prometheus.CounterOpts{
				Name: "queue_dlq_publish_total",
				Help: "DLQ publication attempts by service-local queue slot and bounded outcome.",
			},
			[]string{"service", "queue_slot", "outcome"},
		),

		queueRedelivered: prometheus.NewCounterVec(
			prometheus.CounterOpts{
				Name: QueueRedeliveredMetric,
				Help: "Queue deliveries the broker marked redelivered (RabbitMQ Redelivered) by service-local queue slot.",
			},
			[]string{"service", "queue_slot"},
		),

		datastoreOps: prometheus.NewCounterVec(
			prometheus.CounterOpts{
				Name: "datastore_ops_total",
				Help: "Datastore operations by local datastore slot, kind, operation, and outcome.",
			},
			[]string{
				"service",
				"datastore_slot",
				"kind",
				"op",
				"outcome",
			},
		),

		datastoreDuration: prometheus.NewHistogramVec(
			prometheus.HistogramOpts{
				Name:    "datastore_duration_seconds",
				Help:    "Datastore operation duration in seconds.",
				Buckets: latency,
			},
			[]string{
				"service",
				"datastore_slot",
				"kind",
				"op",
			},
		),

		datastoreObjectSize: prometheus.NewHistogramVec(
			prometheus.HistogramOpts{
				Name: "datastore_object_size_bytes",
				Help: "Successful object-store payload size in bytes by local datastore slot, kind, and operation.",
				Buckets: prometheus.ExponentialBuckets(
					1,
					4,
					11,
				),
			},
			[]string{
				"service",
				"datastore_slot",
				"kind",
				"op",
			},
		),
		queueKafkaOffset: prometheus.NewGaugeVec(
			prometheus.GaugeOpts{
				Name: KafkaPartitionOffsetMetric,
				Help: "Broker-side offsets of this Kafka consumer's group on its topic by local queue slot, partition and kind (log_start, log_end, committed, position).",
			},
			[]string{"service", "queue_slot", "partition", "offset"},
		),
		queueKafkaOffsetSampled: prometheus.NewGaugeVec(
			prometheus.GaugeOpts{
				Name: KafkaOffsetsSampledMetric,
				Help: "Unix time of the complete broker read behind queue_kafka_partition_offset.",
			},
			[]string{"service", "queue_slot"},
		),
		inflightRequests: prometheus.NewGaugeVec(
			prometheus.GaugeOpts{
				Name: "inflight_requests",
				Help: "Current in-flight business HTTP requests.",
			},
			[]string{"service"},
		),

		shedRequests: prometheus.NewCounterVec(
			prometheus.CounterOpts{
				Name: "shed_requests_total",
				Help: "Total requests rejected by saturation policy.",
			},
			[]string{"service", "endpoint"},
		),
	}

	m.registry.MustRegister(
		m.httpRequests,
		m.httpDuration,
		m.downstreamCalls,
		m.downstreamDuration,
		m.downstreamAttempts,
		m.downstreamRetrySuppressed,
		m.queueDepth,
		m.queueDepthKnown,
		m.queueConsumeDuration,
		m.queuePoison,
		m.queueRetry,
		m.queueDLQPublish,
		m.queueRedelivered,
		m.queueKafkaOffset,
		m.queueKafkaOffsetSampled,
		m.datastoreOps,
		m.datastoreDuration,
		m.datastoreObjectSize,
		m.inflightRequests,
		m.shedRequests,
	)

	return m, nil
}

func (m *Metrics) Registry() *prometheus.Registry {
	return m.registry
}

func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(
		m.registry,
		promhttp.HandlerOpts{},
	)
}

func (m *Metrics) ObserveHTTP(
	endpoint string,
	status string,
	duration time.Duration,
) {
	m.httpRequests.
		WithLabelValues(m.service, endpoint, status).
		Inc()

	m.httpDuration.
		WithLabelValues(m.service, endpoint).
		Observe(duration.Seconds())
}

func (m *Metrics) ObserveDownstream(
	callSlot string,
	outcome string,
	duration time.Duration,
) {
	m.downstreamCalls.
		WithLabelValues(m.service, callSlot, outcome).
		Inc()

	m.downstreamDuration.
		WithLabelValues(m.service, callSlot).
		Observe(duration.Seconds())
}

// Attempt counts one downstream HTTP attempt (DBLV-004).
func (m *Metrics) Attempt(callSlot string, retry bool) {
	kind := "first"
	if retry {
		kind = "retry"
	}
	m.downstreamAttempts.WithLabelValues(m.service, callSlot, kind).Inc()
}

// RetrySuppressed counts one call the retry-subtree rule attempted once.
func (m *Metrics) RetrySuppressed(callSlot string) {
	m.downstreamRetrySuppressed.WithLabelValues(m.service, callSlot).Inc()
}

func (m *Metrics) SetQueueDepth(
	queueSlot string,
	depth float64,
) {
	m.queueDepth.
		WithLabelValues(m.service, queueSlot).
		Set(depth)
	m.queueDepthKnown.WithLabelValues(m.service, queueSlot).Set(1)
}

func (m *Metrics) SetQueueDepthUnknown(queueSlot string) {
	m.queueDepth.DeleteLabelValues(m.service, queueSlot)
	m.queueDepthKnown.WithLabelValues(m.service, queueSlot).Set(0)
}

func (m *Metrics) ObserveQueueConsume(
	queueSlot string,
	duration time.Duration,
) {
	m.queueConsumeDuration.
		WithLabelValues(m.service, queueSlot).
		Observe(duration.Seconds())
}

func (m *Metrics) IncQueuePoison(
	queueSlot string,
	reason string,
) {
	switch reason {
	case "invalid_event_id",
		"event_id_message_id_mismatch":
	default:
		return
	}

	m.queuePoison.
		WithLabelValues(
			m.service,
			queueSlot,
			reason,
		).
		Inc()
}

func (m *Metrics) IncQueueRetry(
	queueSlot string,
	reason string,
) {
	switch reason {
	case "handler_error",
		"handler_panic":
	default:
		return
	}

	m.queueRetry.
		WithLabelValues(
			m.service,
			queueSlot,
			reason,
		).
		Inc()
}

// QueueRedeliveredMetric is the RabbitMQ redelivery counter (C-F08).
const QueueRedeliveredMetric = "queue_redelivered_total"

// IncQueueRedelivered counts one delivery the broker marked redelivered.
func (m *Metrics) IncQueueRedelivered(queueSlot string) {
	m.queueRedelivered.WithLabelValues(m.service, queueSlot).Inc()
}

func (m *Metrics) IncQueueDLQPublish(
	queueSlot string,
	outcome string,
) {
	switch outcome {
	case "success",
		"failure":
	default:
		return
	}

	m.queueDLQPublish.
		WithLabelValues(
			m.service,
			queueSlot,
			outcome,
		).
		Inc()
}

func (m *Metrics) ObserveDatastore(
	datastoreSlot string,
	kind string,
	op string,
	outcome string,
	duration time.Duration,
) {
	m.datastoreOps.
		WithLabelValues(
			m.service,
			datastoreSlot,
			kind,
			op,
			outcome,
		).
		Inc()

	m.datastoreDuration.
		WithLabelValues(
			m.service,
			datastoreSlot,
			kind,
			op,
		).
		Observe(duration.Seconds())
}

func (m *Metrics) ObserveDatastoreObjectSize(
	datastoreSlot string,
	kind string,
	op string,
	sizeBytes int64,
) {
	if sizeBytes < 0 {
		return
	}

	m.datastoreObjectSize.
		WithLabelValues(
			m.service,
			datastoreSlot,
			kind,
			op,
		).
		Observe(float64(sizeBytes))
}

func (m *Metrics) SetInflight(value float64) {
	m.inflightRequests.
		WithLabelValues(m.service).
		Set(value)
}

func (m *Metrics) IncShed(endpoint string) {
	m.shedRequests.
		WithLabelValues(m.service, endpoint).
		Inc()
}
