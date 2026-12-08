package server

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/downstream"
	"github.com/psekashyap/odys/arena/internal/intervention"
	"github.com/psekashyap/odys/arena/internal/retrybudget"
	"github.com/psekashyap/odys/arena/internal/telemetry"
	"github.com/psekashyap/odys/arena/internal/work"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

type DownstreamExecutor interface {
	Execute(context.Context, []downstream.PlannedCall) downstream.BatchResult
}

type QueuePublisher interface {
	Publish(
		context.Context,
		string,
		config.CallConfig,
		[]byte,
	) bool
}

type DatastoreExecutor interface {
	Execute(
		context.Context,
		int,
		[]config.DatastoreOp,
	) error
}

type WorkExecutor func(
	*config.Sampler,
	config.WorkConfig,
) (work.Result, error)

type ContextWorkExecutor func(
	context.Context,
	*config.Sampler,
	config.WorkConfig,
) (work.Result, error)

type MetricsRecorder interface {
	ObserveHTTP(string, string, time.Duration)
	ObserveDownstream(string, string, time.Duration)
	SetInflight(float64)
	IncShed(string)
}

type RequestLogger interface {
	Request(
		context.Context,
		telemetry.Correlation,
		string,
		int,
		bool,
	)

	Downstream(
		context.Context,
		telemetry.Correlation,
		string,
		string,
		bool,
	)
}

// BusinessIntervention is the optional runtime intervention hook for ordinary
// business requests. It is never consulted for health, readiness, metrics or
// control paths, which are not served through serveEndpoint.
type BusinessIntervention interface {
	Request(input string) intervention.Decision
}

// DownstreamObserver is the optional passive hook a BusinessIntervention may
// also offer: it is told, for every completed synchronous downstream call,
// the local call slot and whether the call failed. It cannot change the
// call. The runtime intervention registry implements it so that experiment
// tooling can observe what the real workload did on a dependency path.
type DownstreamObserver interface {
	Downstream(slot string, failed bool)
}

// RouteObserver is the optional passive hook for routed calls: it is told,
// for every completed routed call, the local routing slot, the index of the
// target the call was routed to (in the slot's configured target order) and
// whether the call failed. It cannot change the call.
type RouteObserver interface {
	Route(slot string, target int, failed bool)
}

type Dependencies struct {
	Intervention   BusinessIntervention
	Downstream     DownstreamExecutor
	Queue          QueuePublisher
	Datastore      DatastoreExecutor
	Work           WorkExecutor
	WorkContext    ContextWorkExecutor
	Metrics        MetricsRecorder
	MetricsHandler http.Handler
	Logger         RequestLogger
	Tracer         trace.Tracer
	Propagator     propagation.TextMapPropagator
}

type Server struct {
	cfg           config.Config
	sampler       *config.Sampler
	slots         config.SlotAssignments
	admission     *AdmissionController
	deps          Dependencies
	handler       http.Handler
	routingCursor []atomic.Uint64
}

func New(
	cfg config.Config,
	sampler *config.Sampler,
	deps Dependencies,
) (*Server, error) {
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("validate server config: %w", err)
	}
	if sampler == nil {
		return nil, fmt.Errorf("sampler is required")
	}

	if deps.WorkContext == nil {
		if deps.Work == nil {
			deps.WorkContext = work.ExecuteContext
		} else {
			legacyWork := deps.Work

			deps.WorkContext = func(
				ctx context.Context,
				sampler *config.Sampler,
				cfg config.WorkConfig,
			) (work.Result, error) {
				if err := ctx.Err(); err != nil {
					return work.Result{}, err
				}

				return legacyWork(
					sampler,
					cfg,
				)
			}
		}
	}

	// Preserve the legacy dependency for existing tests/callers and
	// validateDependencies. Production runtime uses WorkContext.
	if deps.Work == nil {
		deps.Work = work.Execute
	}

	if deps.Tracer == nil {
		deps.Tracer = otel.Tracer("arena/server")
	}

	if deps.Propagator == nil {
		deps.Propagator = otel.GetTextMapPropagator()
	}

	if err := validateDependencies(cfg, deps); err != nil {
		return nil, err
	}

	admission, err := NewAdmissionController(
		cfg.Server.MaxConcurrent,
		cfg.Behaviour.ShedLoadAbove,
		cfg.Behaviour.GracefulDegrade,
	)
	if err != nil {
		return nil, fmt.Errorf("create admission controller: %w", err)
	}

	s := &Server{
		cfg:           cfg,
		sampler:       sampler,
		slots:         config.AssignSlots(cfg),
		admission:     admission,
		deps:          deps,
		routingCursor: make([]atomic.Uint64, len(cfg.Endpoints)),
	}

	mux := http.NewServeMux()

	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	})

	mux.HandleFunc("/ready", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ready\n"))
	})

	if deps.MetricsHandler != nil {
		mux.Handle("/metrics", deps.MetricsHandler)
	}

	for endpointIndex := range cfg.Endpoints {
		endpointIndex := endpointIndex
		ep := cfg.Endpoints[endpointIndex]

		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			s.serveEndpoint(w, r, endpointIndex)
		})

		handler = s.instrumentHTTP(ep.Path, handler)

		mux.Handle(ep.Path, handler)
	}

	s.handler = mux
	return s, nil
}

func (s *Server) Handler() http.Handler {
	return s.handler
}

func (s *Server) Inflight() int64 {
	return s.admission.Inflight()
}

// Continue executes the dependency portion of one configured endpoint under
// the supplied context.
//
// Queue consumers already execute ConsumerConfig.Work before calling Continue,
// so endpoint Work is intentionally not repeated here. This preserves the
// semantic sequence:
//
// CONSUMER -> consumer work -> datastore -> downstream / async publish
//
// Continue bypasses HTTP admission because queue consumption is already
// bounded independently by ConsumerConfig.Concurrency.
func (s *Server) Continue(
	ctx context.Context,
	path string,
) error {
	if s == nil {
		return fmt.Errorf("server is required")
	}

	endpointIndex := -1
	for i := range s.cfg.Endpoints {
		if s.cfg.Endpoints[i].Path == path {
			endpointIndex = i
			break
		}
	}

	if endpointIndex < 0 {
		return fmt.Errorf(
			"continuation endpoint %q is not configured",
			path,
		)
	}

	ep := s.cfg.Endpoints[endpointIndex]

	datastoreResult, err := s.executeEndpointDatastore(
		ctx,
		endpointIndex,
		ep,
	)
	if err != nil {
		return fmt.Errorf(
			"continuation datastore execution: %w",
			err,
		)
	}

	skipCallIndex, err := cacheOriginSkipIndex(
		ep,
		datastoreResult,
	)
	if err != nil {
		return fmt.Errorf(
			"continuation cache policy: %w",
			err,
		)
	}

	_, requiredFailed := s.executeCallsSkipping(
		ctx,
		endpointIndex,
		ep.Calls,
		false,
		skipCallIndex,
	)

	if requiredFailed {
		return fmt.Errorf(
			"continuation required dependency failed",
		)
	}

	// Optional dependency failures are intentionally non-fatal, matching the
	// HTTP service's graceful-degradation semantics.
	return nil
}

func (s *Server) serveEndpoint(
	w http.ResponseWriter,
	r *http.Request,
	endpointIndex int,
) {
	// DBLV-001: a request that is a retry, or descends from one, makes its
	// own downstream calls without retrying them.
	r = r.WithContext(retrybudget.FromRequest(r))

	admission := s.admission.Admit()

	if s.deps.Metrics != nil {
		s.deps.Metrics.SetInflight(float64(admission.Inflight()))
	}

	defer func() {
		admission.Release()

		if s.deps.Metrics != nil {
			s.deps.Metrics.SetInflight(float64(s.admission.Inflight()))
		}
	}()

	if admission.Mode() == AdmissionShed {
		if s.deps.Metrics != nil {
			s.deps.Metrics.IncShed(s.cfg.Endpoints[endpointIndex].Path)
		}

		http.Error(w, "service unavailable", http.StatusServiceUnavailable)
		return
	}

	ep := s.cfg.Endpoints[endpointIndex]

	if s.deps.Intervention != nil && !s.applyIntervention(w, r) {
		return
	}

	// Keep the returned allocation reachable until this request completes.
	workResult, err := s.deps.WorkContext(
		r.Context(),
		s.sampler,
		ep.Work,
	)
	if err != nil {
		http.Error(w, "internal work error", http.StatusInternalServerError)
		return
	}
	defer keepAlive(workResult)

	degraded := admission.Mode() == AdmissionDegraded

	// Frozen Day 3 request ordering:
	// work -> datastore -> downstream.
	datastoreResult, err := s.executeEndpointDatastore(
		r.Context(),
		endpointIndex,
		ep,
	)
	if err != nil {
		http.Error(
			w,
			"datastore failure",
			http.StatusInternalServerError,
		)
		return
	}

	skipCallIndex, err := cacheOriginSkipIndex(
		ep,
		datastoreResult,
	)
	if err != nil {
		http.Error(
			w,
			"cache policy failure",
			http.StatusInternalServerError,
		)
		return
	}

	routeDegraded, routeRequiredFailed := s.executeRouting(
		r.Context(),
		endpointIndex,
		ep.Routing,
	)
	degraded = degraded || routeDegraded

	if routeRequiredFailed {
		http.Error(w, "required dependency failure", http.StatusBadGateway)
		return
	}

	callDegraded, requiredFailed := s.executeCallsSkipping(
		r.Context(),
		endpointIndex,
		ep.Calls,
		admission.SkipOptional(),
		skipCallIndex,
	)
	degraded = degraded || callDegraded

	if requiredFailed {
		http.Error(w, "required dependency failure", http.StatusBadGateway)
		return
	}

	if degraded {
		w.Header().Set("X-Arena-Degraded", "true")
	}

	w.WriteHeader(http.StatusOK)

	if degraded {
		_, _ = w.Write([]byte("degraded\n"))
		return
	}

	_, _ = w.Write([]byte("ok\n"))
}

// observeDownstream hands one completed downstream call to the passive
// observer, when the runtime intervention registry is installed.
func (s *Server) observeDownstream(result downstream.Result) {
	if o, ok := s.deps.Intervention.(DownstreamObserver); ok {
		o.Downstream(result.Slot, result.Outcome != downstream.OutcomeOK)
	}
}

// applyIntervention applies the private runtime intervention to one ordinary
// business request: an optional fixed delay, then an optional generic
// failure. It reports whether the request may proceed. Nothing here logs,
// labels or otherwise names the intervention; a synthetic failure is
// indistinguishable from an ordinary internal work error.
func (s *Server) applyIntervention(w http.ResponseWriter, r *http.Request) bool {
	// DBLV-001: the error decision is per attempt. Keyed on the trace alone,
	// every retry of a selected trace failed again, so the selected traces
	// were retried at every hop and a configured 5% realized as ~93% of the
	// target's requests. The span identifies this one request attempt.
	input := ""
	if sc := trace.SpanContextFromContext(r.Context()); sc.HasTraceID() {
		input = sc.TraceID().String() + "/" + sc.SpanID().String()
	}

	d := s.deps.Intervention.Request(input)
	if d.Delay > 0 {
		timer := time.NewTimer(d.Delay)
		select {
		case <-r.Context().Done():
			timer.Stop()
			http.Error(w, "internal work error", http.StatusInternalServerError)

			return false
		case <-timer.C:
		}
	}
	if d.Fail {
		http.Error(w, "internal work error", http.StatusInternalServerError)

		return false
	}

	return true
}

func (s *Server) executeRouting(
	ctx context.Context,
	endpointIndex int,
	routing config.RoutingConfig,
) (degraded bool, requiredFailed bool) {
	if routing.Policy == "" {
		return false, false
	}

	slot, ok := s.slots.RoutingSlot(endpointIndex)
	if !ok {
		return true, true
	}

	n := s.routingCursor[endpointIndex].Add(1) - 1
	targetIndex := int(n % uint64(len(routing.Targets)))
	target := routing.Targets[targetIndex]

	call := config.CallConfig{
		Target:    target,
		Path:      s.cfg.Endpoints[endpointIndex].Path,
		Kind:      "sync",
		TimeoutMs: 1000,
		Required:  true,
	}

	results := s.deps.Downstream.Execute(
		ctx,
		[]downstream.PlannedCall{
			{
				Slot:   slot,
				Config: call,
			},
		},
	)

	for _, result := range results.Results {
		if s.deps.Metrics != nil {
			s.deps.Metrics.ObserveDownstream(
				result.Slot,
				result.Outcome,
				result.Duration,
			)
		}

		s.observeDownstream(result)
		if o, ok := s.deps.Intervention.(RouteObserver); ok {
			o.Route(result.Slot, targetIndex, result.Outcome != downstream.OutcomeOK)
		}

		if s.deps.Logger != nil {
			s.deps.Logger.Downstream(
				ctx,
				telemetry.Correlation{},
				result.Slot,
				result.Outcome,
				result.Required,
			)
		}

		if result.Outcome == downstream.OutcomeOK {
			continue
		}

		degraded = true
		if result.Required {
			requiredFailed = true
		}
	}

	return degraded, requiredFailed
}

func (s *Server) executeCalls(
	ctx context.Context,
	endpointIndex int,
	calls []config.CallConfig,
	skipOptional bool,
) (degraded bool, requiredFailed bool) {
	return s.executeCallsSkipping(
		ctx,
		endpointIndex,
		calls,
		skipOptional,
		-1,
	)
}

func (s *Server) executeCallsSkipping(
	ctx context.Context,
	endpointIndex int,
	calls []config.CallConfig,
	skipOptional bool,
	skipCallIndex int,
) (degraded bool, requiredFailed bool) {
	var syncCalls []downstream.PlannedCall

	for callIndex, call := range calls {
		if callIndex == skipCallIndex {
			continue
		}
		if skipOptional && !call.Required {
			degraded = true
			continue
		}

		payload := boundedPayload(call.PayloadBytes)

		switch call.Kind {
		case "sync":
			callSlot, ok := s.slots.CallSlot(
				endpointIndex,
				callIndex,
			)
			if !ok {
				return true, true
			}

			syncCalls = append(syncCalls, downstream.PlannedCall{
				Slot:    callSlot,
				Config:  call,
				Payload: payload,
			})

		case "async_publish":
			queueName := strings.TrimPrefix(
				call.Target,
				"queue:",
			)

			queueSlot, ok := s.slots.QueueSlot(queueName)
			if !ok {
				return true, true
			}

			ok = s.deps.Queue.Publish(
				ctx,
				queueSlot,
				call,
				payload,
			)

			if !ok {
				degraded = true
				if call.Required {
					requiredFailed = true
				}
			}
		}
	}

	if len(syncCalls) == 0 {
		return degraded, requiredFailed
	}

	results := s.deps.Downstream.Execute(ctx, syncCalls)

	for _, result := range results.Results {
		if s.deps.Metrics != nil {
			s.deps.Metrics.ObserveDownstream(
				result.Slot,
				result.Outcome,
				result.Duration,
			)
		}

		s.observeDownstream(result)

		if s.deps.Logger != nil {
			s.deps.Logger.Downstream(
				ctx,
				telemetry.Correlation{},
				result.Slot,
				result.Outcome,
				result.Required,
			)
		}

		if result.Outcome == downstream.OutcomeOK {
			continue
		}

		degraded = true
		if result.Required {
			requiredFailed = true
		}
	}

	return degraded, requiredFailed
}

func validateDependencies(
	cfg config.Config,
	deps Dependencies,
) error {
	needsSync := false
	needsQueue := false
	needsDatastore := false
	needsCacheResult := false

	for _, ep := range cfg.Endpoints {
		if ep.Routing.Policy != "" {
			needsSync = true
		}

		for _, call := range ep.Calls {
			switch call.Kind {
			case "sync":
				needsSync = true
			case "async_publish":
				needsQueue = true
			}
		}

		if len(ep.Datastore) > 0 {
			needsDatastore = true
		}

		if ep.Cache != nil {
			needsCacheResult = true
		}
	}

	if needsSync && deps.Downstream == nil {
		return fmt.Errorf("downstream executor is required by configuration")
	}
	if needsQueue && deps.Queue == nil {
		return fmt.Errorf("queue publisher is required by configuration")
	}
	if needsDatastore && deps.Datastore == nil {
		return fmt.Errorf("datastore executor is required by configuration")
	}

	if needsCacheResult {
		if _, ok := deps.Datastore.(DatastoreResultExecutor); !ok {
			return fmt.Errorf(
				"result-capable datastore executor is required by cache configuration",
			)
		}
	}

	return nil
}

func boundedPayload(size int) []byte {
	if size <= 0 {
		return nil
	}
	return make([]byte, size)
}

// keepAlive creates an explicit request-lifetime reference without relying on
// package-global state. The value remains live until the deferred call runs.
func keepAlive(result work.Result) {
	if len(result.Allocation) > 0 {
		_ = result.Allocation[len(result.Allocation)-1]
	}
}

func reservedEndpoint(path string) bool {
	switch strings.TrimSpace(path) {
	case "/health", "/ready", "/metrics":
		return true
	default:
		return false
	}
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(status int) {
	if w.status != 0 {
		return
	}

	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusWriter) Write(body []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}

	return w.ResponseWriter.Write(body)
}

var requestSequence atomic.Uint64

func newRequestID() string {
	return fmt.Sprintf(
		"req-%x-%x",
		uint64(time.Now().UnixNano()),
		requestSequence.Add(1),
	)
}

func (s *Server) instrumentHTTP(
	endpoint string,
	next http.HandlerFunc,
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()

		parentCtx := s.deps.Propagator.Extract(
			r.Context(),
			propagation.HeaderCarrier(r.Header),
		)

		ctx, span := s.deps.Tracer.Start(
			parentCtx,
			"http "+r.Method+" "+endpoint,
			trace.WithSpanKind(trace.SpanKindServer),
			trace.WithAttributes(
				attribute.String("http.request.method", r.Method),
				attribute.String("http.route", endpoint),
			),
		)
		defer span.End()

		correlation := telemetry.Correlation{
			RequestID: newRequestID(),
		}

		ctx = telemetry.WithCorrelation(
			ctx,
			correlation,
		)

		r = r.WithContext(ctx)

		tracked := &statusWriter{ResponseWriter: w}
		tracked.Header().Set(
			"X-Request-ID",
			correlation.RequestID,
		)

		next.ServeHTTP(tracked, r)

		status := tracked.status
		if status == 0 {
			status = http.StatusOK
		}

		span.SetAttributes(
			attribute.Int("http.response.status_code", status),
		)

		if status >= http.StatusInternalServerError {
			span.SetStatus(
				codes.Error,
				http.StatusText(status),
			)
		}

		if s.deps.Metrics != nil {
			s.deps.Metrics.ObserveHTTP(
				endpoint,
				strconv.Itoa(status),
				time.Since(start),
			)
		}

		if s.deps.Logger != nil {
			s.deps.Logger.Request(
				r.Context(),
				telemetry.Correlation{},
				endpoint,
				status,
				tracked.Header().Get(
					"X-Arena-Degraded",
				) == "true",
			)
		}
	}
}
