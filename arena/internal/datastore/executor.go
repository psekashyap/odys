package datastore

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/telemetry"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

type MetricsRecorder interface {
	ObserveDatastore(
		datastoreSlot string,
		kind string,
		op string,
		outcome string,
		duration time.Duration,
	)
}

// ObjectSizeMetricsRecorder is an optional capability for metrics
// implementations that can record successful object-store payload sizes.
//
// MetricsRecorder intentionally remains unchanged so existing queue/provider
// qualification recorders and datastore test doubles stay source-compatible.
type ObjectSizeMetricsRecorder interface {
	ObserveDatastoreObjectSize(
		datastoreSlot string,
		kind string,
		op string,
		sizeBytes int64,
	)
}

type DatastoreLogger interface {
	Datastore(
		context.Context,
		telemetry.Correlation,
		string,
		string,
		string,
		string,
	)
}

// LatencyInjector is the optional runtime hook that adds client-path latency
// at the datastore-operation boundary for one local slot. It returns the
// delay to add for an operation on slot (0 for none).
type LatencyInjector interface {
	Datastore(slot string) time.Duration
}

type Executor struct {
	latency  LatencyInjector
	backends map[string]Backend
	sampler  *config.Sampler
	slots    config.SlotAssignments
	tracer   trace.Tracer
	metrics  MetricsRecorder
	logger   DatastoreLogger
	keySeq   atomic.Uint64
}

func NewExecutor(
	cfg config.Config,
	backends map[string]Backend,
	sampler *config.Sampler,
) (*Executor, error) {
	return NewExecutorWithTracer(
		cfg,
		backends,
		sampler,
		otel.Tracer("arena/datastore"),
	)
}

func NewExecutorWithTracer(
	cfg config.Config,
	backends map[string]Backend,
	sampler *config.Sampler,
	tracer trace.Tracer,
) (*Executor, error) {
	if sampler == nil {
		return nil, fmt.Errorf("sampler is required")
	}
	if tracer == nil {
		return nil, fmt.Errorf("tracer is required")
	}

	for ref := range cfg.Datastores {
		backend, ok := backends[ref]
		if !ok || backend == nil {
			return nil, fmt.Errorf("backend for datastore %q is required", ref)
		}

		if backend.Kind() != cfg.Datastores[ref].Kind {
			return nil, fmt.Errorf(
				"backend kind mismatch for datastore %q: got %q want %q",
				ref,
				backend.Kind(),
				cfg.Datastores[ref].Kind,
			)
		}
	}

	return &Executor{
		backends: backends,
		sampler:  sampler,
		slots:    config.AssignSlots(cfg),
		tracer:   tracer,
	}, nil
}

// SetMetrics attaches an optional quantitative telemetry recorder.
//
// It must be configured during runtime construction, before Execute is called.
func (e *Executor) SetMetrics(metrics MetricsRecorder) {
	e.metrics = metrics
}

// UpdateObserver is the optional passive hook the runtime latency injector
// may also offer for the "update" operation: BeginUpdate is called right
// before the row update and the returned func right after it. It cannot
// change the operation.
type UpdateObserver interface {
	BeginUpdate(slot string) (end func())
}

// SetLatencyInjector attaches the optional runtime latency hook. It must be
// configured during runtime construction, before Execute is called.
func (e *Executor) SetLatencyInjector(l LatencyInjector) {
	e.latency = l
}

func (e *Executor) SetLogger(logger DatastoreLogger) {
	e.logger = logger
}

// Execute satisfies the server datastore boundary.
//
// Operations are intentionally sequential in configuration order so the
// synthetic workload is deterministic and trace causality remains obvious.
func (e *Executor) Execute(
	ctx context.Context,
	endpoint int,
	ops []config.DatastoreOp,
) error {
	_, err := e.ExecuteWithResult(
		ctx,
		endpoint,
		ops,
	)

	return err
}

// ExecuteWithResult preserves the existing datastore side effects while also
// returning semantic operation outcomes needed by conditional cache policy.
func (e *Executor) ExecuteWithResult(
	ctx context.Context,
	endpoint int,
	ops []config.DatastoreOp,
) (ExecutionResult, error) {
	result := ExecutionResult{
		Ops: make(
			[]OpResult,
			0,
			len(ops),
		),
	}

	for _, op := range ops {
		opResult, err := e.executeOne(
			ctx,
			endpoint,
			op,
		)
		if err != nil {
			return result, err
		}

		result.Ops = append(
			result.Ops,
			opResult,
		)
	}

	return result, nil
}

func (e *Executor) executeOne(
	ctx context.Context,
	endpoint int,
	op config.DatastoreOp,
) (
	result OpResult,
	err error,
) {
	result = OpResult{
		Ref: op.Ref,
		Op:  op.Op,
	}

	backend, ok := e.backends[op.Ref]
	if !ok || backend == nil {
		return result, fmt.Errorf(
			"datastore backend is unavailable",
		)
	}

	slot, ok := e.slots.DatastoreSlot(op.Ref)
	if !ok {
		return result, fmt.Errorf(
			"datastore slot is unavailable",
		)
	}

	started := time.Now()

	var (
		objectSizeBytes   int64
		observeObjectSize bool
	)

	defer func() {
		outcome := normalizedDatastoreMetricOutcome(err)

		if e.metrics != nil {
			e.metrics.ObserveDatastore(
				slot,
				backend.Kind(),
				op.Op,
				outcome,
				time.Since(started),
			)

			if err == nil &&
				observeObjectSize {
				if recorder, ok :=
					e.metrics.(ObjectSizeMetricsRecorder); ok {
					recorder.ObserveDatastoreObjectSize(
						slot,
						backend.Kind(),
						op.Op,
						objectSizeBytes,
					)
				}
			}
		}

		if e.logger != nil {
			e.logger.Datastore(
				ctx,
				telemetry.Correlation{},
				slot,
				backend.Kind(),
				op.Op,
				outcome,
			)
		}
	}()

	ctx, span := e.tracer.Start(
		ctx,
		"datastore "+op.Op,
		trace.WithSpanKind(
			trace.SpanKindClient,
		),
		trace.WithAttributes(
			attribute.String(
				"db.operation.name",
				op.Op,
			),
			attribute.String(
				"arena.datastore.slot",
				slot,
			),
			attribute.Int(
				"arena.endpoint.index",
				endpoint,
			),
		),
	)
	defer span.End()

	rowsValue, err := e.sampler.Sample(
		op.Rows,
	)
	if err != nil {
		return result, e.spanError(
			span,
			fmt.Errorf(
				"sample datastore rows: %w",
				err,
			),
		)
	}

	rows, err := sampledRows(rowsValue)
	if err != nil {
		return result, e.spanError(
			span,
			err,
		)
	}

	costMs, err := e.sampler.Sample(
		op.CostMs,
	)
	if err != nil {
		return result, e.spanError(
			span,
			fmt.Errorf(
				"sample datastore cost_ms: %w",
				err,
			),
		)
	}

	if err := sleepMilliseconds(
		ctx,
		costMs,
	); err != nil {
		return result, e.spanError(
			span,
			err,
		)
	}

	// Client-path latency is added inside the operation's tracing interval
	// and metrics interval, so it reads as datastore-operation latency. The
	// datastore server itself is never touched.
	if e.latency != nil {
		if delay := e.latency.Datastore(slot); delay > 0 {
			if err := sleepMilliseconds(
				ctx,
				float64(delay)/float64(time.Millisecond),
			); err != nil {
				return result, e.spanError(
					span,
					err,
				)
			}
		}
	}

	span.SetAttributes(
		attribute.Int(
			"db.operation.rows",
			rows,
		),
	)

	switch op.Op {
	case "query":
		err = backend.Query(
			ctx,
			rows,
		)

	case "insert":
		err = backend.Insert(
			ctx,
			rows,
		)

	case "update":
		updater, ok := backend.(ContentionUpdater)
		if !ok {
			err = fmt.Errorf(
				"unsupported datastore operation",
			)

			break
		}

		// The passive observer sees when the update starts and ends, so a
		// wait behind a held row lock is observable while it lasts.
		var end func()
		if observer, ok := e.latency.(UpdateObserver); ok {
			end = observer.BeginUpdate(slot)
		}

		err = updater.UpdateContentionRow(ctx)

		if end != nil {
			end()
		}

	case "get":
		var (
			found bool
			sized bool
		)

		found, objectSizeBytes, sized, err =
			e.executeDatastoreGet(
				ctx,
				backend,
				op,
				slot,
			)

		if err == nil {
			actual := found

			result.Found = &actual

			observeObjectSize =
				found && sized

			if backend.Kind() == "redis" {
				span.SetAttributes(
					attribute.Bool(
						"arena.cache.hit",
						found,
					),
				)
			}
		}

	case "set":
		key := "arena:set:" + slot

		value := []byte(
			strconv.FormatUint(
				e.keySeq.Add(1),
				10,
			),
		)

		err = backend.Set(
			ctx,
			key,
			value,
		)

		if err == nil &&
			backend.Kind() == "minio" {
			objectSizeBytes =
				int64(len(value))
			observeObjectSize = true
		}

	default:
		err = fmt.Errorf(
			"unsupported datastore operation",
		)
	}

	if err != nil {
		return result, e.spanError(
			span,
			err,
		)
	}

	span.SetStatus(
		codes.Ok,
		"",
	)

	return result, nil
}

func (e *Executor) executeDatastoreGet(
	ctx context.Context,
	backend Backend,
	op config.DatastoreOp,
	slot string,
) (
	bool,
	int64,
	bool,
	error,
) {
	hit, err := e.sampler.Chance(
		op.HitRatio,
	)
	if err != nil {
		return false, 0, false, fmt.Errorf(
			"sample datastore hit ratio: %w",
			err,
		)
	}

	key := "arena:seed:hit"

	if !hit {
		key = fmt.Sprintf(
			"arena:miss:%s:%d",
			slot,
			e.keySeq.Add(1),
		)
	}

	var (
		found     bool
		sizeBytes int64
		sized     bool
	)

	if sizedBackend, ok :=
		backend.(SizedGetBackend); ok {
		found, sizeBytes, err =
			sizedBackend.GetWithSize(
				ctx,
				key,
			)

		sized = true
	} else {
		found, err = backend.Get(
			ctx,
			key,
		)
	}

	if err != nil {
		return false, 0, false, err
	}

	// Sampled hit ratio chooses synthetic workload input only.
	// The actual external datastore result remains authoritative.
	if !found &&
		op.MissPenaltyMs > 0 {
		if err := sleepMilliseconds(
			ctx,
			float64(
				op.MissPenaltyMs,
			),
		); err != nil {
			return false, 0, false, err
		}
	}

	return found, sizeBytes, sized, nil
}

func (e *Executor) spanError(
	span trace.Span,
	err error,
) error {
	if err == nil {
		return nil
	}

	span.RecordError(err)
	span.SetStatus(codes.Error, normalizedDatastoreError(err))
	return err
}

func normalizedDatastoreMetricOutcome(err error) string {
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case strings.Contains(strings.ToLower(err.Error()), "timeout"):
		return "timeout"
	default:
		return "error"
	}
}

func normalizedDatastoreError(err error) string {
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case strings.Contains(strings.ToLower(err.Error()), "timeout"):
		return "timeout"
	default:
		return "datastore_error"
	}
}

func sampledRows(value float64) (int, error) {
	if math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
		return 0, fmt.Errorf("datastore rows must be finite and non-negative")
	}

	rounded := math.Round(value)

	intLimit := math.Ldexp(
		1,
		strconv.IntSize-1,
	)

	if math.IsNaN(rounded) ||
		math.IsInf(rounded, 0) ||
		rounded >= intLimit {
		return 0, fmt.Errorf(
			"datastore rows exceed int capacity",
		)
	}

	rows := int(rounded)
	if rows < 1 {
		rows = 1
	}

	return rows, nil
}

func sleepMilliseconds(
	ctx context.Context,
	ms float64,
) error {
	if math.IsNaN(ms) || math.IsInf(ms, 0) || ms < 0 {
		return fmt.Errorf("duration must be finite and non-negative")
	}
	if ms == 0 {
		return nil
	}

	nanos := ms * float64(time.Millisecond)

	if math.IsInf(nanos, 0) ||
		nanos >= math.Ldexp(1, 63) {
		return fmt.Errorf(
			"duration exceeds time.Duration capacity",
		)
	}

	timer := time.NewTimer(
		time.Duration(nanos),
	)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
