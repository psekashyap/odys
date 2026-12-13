package telemetry

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"

	"go.opentelemetry.io/otel/trace"
)

type Correlation struct {
	RequestID  string
	OrderID    string
	EventID    string
	DecisionID string
}

type correlationContextKey struct{}

func WithCorrelation(
	ctx context.Context,
	correlation Correlation,
) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}

	return context.WithValue(
		ctx,
		correlationContextKey{},
		correlation,
	)
}

func CorrelationFromContext(
	ctx context.Context,
) Correlation {
	if ctx == nil {
		return Correlation{}
	}

	correlation, _ := ctx.Value(
		correlationContextKey{},
	).(Correlation)

	return correlation
}

func mergeCorrelation(
	base Correlation,
	override Correlation,
) Correlation {
	if override.RequestID != "" {
		base.RequestID = override.RequestID
	}
	if override.OrderID != "" {
		base.OrderID = override.OrderID
	}
	if override.EventID != "" {
		base.EventID = override.EventID
	}
	if override.DecisionID != "" {
		base.DecisionID = override.DecisionID
	}

	return base
}

type Logger struct {
	logger    *slog.Logger
	service   string
	role      string
	version   string
	deploySHA string
}

func NewLogger(
	writer io.Writer,
	service string,
	role string,
	version string,
	deploySHA string,
) (*Logger, error) {
	if writer == nil {
		return nil, fmt.Errorf("log writer is required")
	}
	if strings.TrimSpace(service) == "" {
		return nil, fmt.Errorf("service name is required")
	}

	handler := slog.NewJSONHandler(
		writer,
		&slog.HandlerOptions{
			Level: slog.LevelInfo,
		},
	)

	return &Logger{
		logger:    slog.New(handler),
		service:   service,
		role:      role,
		version:   version,
		deploySHA: deploySHA,
	}, nil
}

func (l *Logger) Request(
	ctx context.Context,
	correlation Correlation,
	endpoint string,
	status int,
	degraded bool,
) {
	l.emit(
		ctx,
		"request_complete",
		correlation,
		slog.String("endpoint", endpoint),
		slog.Int("status", status),
		slog.Bool("degraded", degraded),
	)
}

func (l *Logger) Downstream(
	ctx context.Context,
	correlation Correlation,
	callSlot string,
	outcome string,
	required bool,
) {
	l.emit(
		ctx,
		"downstream_call",
		correlation,
		slog.String("call_slot", callSlot),
		slog.String("outcome", normalizeLogOutcome(outcome)),
		slog.Bool("required", required),
	)
}

func (l *Logger) Datastore(
	ctx context.Context,
	correlation Correlation,
	datastoreSlot string,
	kind string,
	op string,
	outcome string,
) {
	l.emit(
		ctx,
		"datastore_op",
		correlation,
		slog.String("datastore_slot", datastoreSlot),
		slog.String("kind", kind),
		slog.String("op", op),
		slog.String("outcome", normalizeLogOutcome(outcome)),
	)
}

func (l *Logger) QueuePublish(
	ctx context.Context,
	correlation Correlation,
	queueSlot string,
	outcome string,
) {
	l.emit(
		ctx,
		"queue_publish",
		correlation,
		slog.String("queue_slot", queueSlot),
		slog.String("outcome", normalizeLogOutcome(outcome)),
	)
}

func (l *Logger) QueueConsume(
	ctx context.Context,
	correlation Correlation,
	queueSlot string,
	outcome string,
) {
	l.emit(
		ctx,
		"queue_consume",
		correlation,
		slog.String("queue_slot", queueSlot),
		slog.String("outcome", normalizeLogOutcome(outcome)),
	)
}

func (l *Logger) emit(
	ctx context.Context,
	event string,
	correlation Correlation,
	attrs ...slog.Attr,
) {
	correlation = mergeCorrelation(
		CorrelationFromContext(ctx),
		correlation,
	)

	traceID := ""
	spanID := ""

	spanContext := spanContextFromContext(ctx)
	if spanContext.IsValid() {
		traceID = spanContext.TraceID().String()
		spanID = spanContext.SpanID().String()
	}

	base := []slog.Attr{
		slog.String("event", event),
		slog.String("service", l.service),
		slog.String("role", l.role),
		slog.String("version", l.version),
		slog.String("deploy_sha", l.deploySHA),

		// Standardized correlation schema. Fields stay present even when a
		// particular event does not naturally carry that identifier.
		slog.String("request_id", correlation.RequestID),
		slog.String("trace_id", traceID),
		slog.String("span_id", spanID),
		slog.String("order_id", correlation.OrderID),
		slog.String("event_id", correlation.EventID),
		slog.String("decision_id", correlation.DecisionID),
	}

	base = append(base, attrs...)

	l.logger.LogAttrs(
		ctx,
		slog.LevelInfo,
		event,
		base...,
	)
}

func spanContextFromContext(ctx context.Context) trace.SpanContext {
	if ctx == nil {
		return trace.SpanContext{}
	}

	return trace.SpanContextFromContext(ctx)
}

func normalizeLogOutcome(outcome string) string {
	switch strings.ToLower(strings.TrimSpace(outcome)) {
	case "ok":
		return "ok"
	case "timeout":
		return "timeout"
	case "cancelled":
		return "cancelled"
	case "degraded":
		return "degraded"
	case "shed":
		return "shed"
	case "error":
		return "error"
	default:
		return "error"
	}
}
