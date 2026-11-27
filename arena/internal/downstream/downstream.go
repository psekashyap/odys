package downstream

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/retrybudget"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"golang.org/x/sync/errgroup"
)

const (
	OutcomeOK      = "ok"
	OutcomeTimeout = "timeout"
	OutcomeError   = "error"
)

const (
	ReasonOK              = "ok"
	ReasonTimeout         = "timeout"
	ReasonConnectionError = "connection_error"
	ReasonHTTP4xx         = "http_4xx"
	ReasonHTTP5xx         = "http_5xx"
	ReasonCancelled       = "cancelled"
	ReasonRequestError    = "request_error"
)

// Resolver translates evaluator-hidden service identity into a transport
// address. Production resolution intentionally keeps service identity inside
// the trace/transport plane rather than exposing it through metrics or logs.
type Resolver interface {
	Resolve(target string) (string, error)
}

// DNSResolver resolves Kubernetes-style service targets over HTTP.
type DNSResolver struct {
	Scheme string
	Port   int
}

func (r DNSResolver) Resolve(target string) (string, error) {
	if strings.TrimSpace(target) == "" {
		return "", fmt.Errorf("empty service target")
	}
	if strings.HasPrefix(target, "queue:") {
		return "", fmt.Errorf("queue target cannot be resolved as HTTP service")
	}
	if r.Port <= 0 || r.Port > 65535 {
		return "", fmt.Errorf(
			"service port must be between 1 and 65535",
		)
	}

	scheme := r.Scheme
	if scheme == "" {
		scheme = "http"
	}

	return fmt.Sprintf(
		"%s://%s:%d",
		scheme,
		target,
		r.Port,
	), nil
}

// StaticResolver is useful for deterministic integration tests where opaque
// service identities map to httptest server addresses.
type StaticResolver map[string]string

func (r StaticResolver) Resolve(target string) (string, error) {
	base, ok := r[target]
	if !ok {
		return "", fmt.Errorf("service target is unresolved")
	}
	return base, nil
}

type Sleeper func(context.Context, time.Duration) error

type callTraceIdentity struct {
	Slot string
}

type callTraceIdentityContextKey struct{}

type traceIdentityTransport struct {
	base       http.RoundTripper
	propagator propagation.TextMapPropagator
}

func (t traceIdentityTransport) RoundTrip(
	req *http.Request,
) (*http.Response, error) {
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}

	if req == nil {
		return nil, fmt.Errorf(
			"downstream request is required",
		)
	}

	identity, ok := req.Context().Value(
		callTraceIdentityContextKey{},
	).(callTraceIdentity)

	if !ok {
		return base.RoundTrip(req)
	}

	// Use the provider that owns the active local parent span.
	// This preserves causal recording when callers use an
	// explicitly constructed SDK tracer provider instead of
	// the process-global provider.
	tracerProvider := otel.GetTracerProvider()

	parentSpan := trace.SpanFromContext(
		req.Context(),
	)

	if parentSpan.SpanContext().IsValid() {
		tracerProvider =
			parentSpan.TracerProvider()
	}

	tracer := tracerProvider.Tracer(
		"arena/downstream",
	)

	propagator := t.propagator
	if propagator == nil {
		propagator =
			otel.GetTextMapPropagator()
	}

	ctx, span := tracer.Start(
		req.Context(),
		"http client",
		trace.WithSpanKind(
			trace.SpanKindClient,
		),
		trace.WithAttributes(
			attribute.String(
				"arena.call.slot",
				identity.Slot,
			),
			attribute.String(
				"http.request.method",
				req.Method,
			),
		),
	)
	defer span.End()

	tracedRequest := req.Clone(ctx)

	propagator.Inject(
		ctx,
		propagation.HeaderCarrier(
			tracedRequest.Header,
		),
	)

	response, err :=
		base.RoundTrip(tracedRequest)

	if err != nil {
		span.SetStatus(
			codes.Error,
			"request failed",
		)
		return nil, err
	}

	span.SetAttributes(
		attribute.Int(
			"http.response.status_code",
			response.StatusCode,
		),
	)

	if response.StatusCode >=
		http.StatusInternalServerError {
		span.SetStatus(
			codes.Error,
			"server error",
		)
	}

	return response, nil
}

type Client struct {
	HTTP          *http.Client
	Resolver      Resolver
	Sampler       *config.Sampler
	Sleep         Sleeper
	ParallelLimit int
	// Retries, when set, counts first and retry attempts separately and
	// the retries the retry-subtree rule suppressed (DBLV-001/004).
	Retries RetryRecorder
}

// RetryRecorder separates first attempts from retries so a retry storm is
// visible as such, not only as a higher request rate (DBLV-004).
type RetryRecorder interface {
	Attempt(slot string, retry bool)
	RetrySuppressed(slot string)
}

type Result struct {
	Slot       string
	Required   bool
	Outcome    string
	Reason     string
	Attempts   int
	StatusCode int
	Duration   time.Duration
}

type PlannedCall struct {
	Slot    string
	Config  config.CallConfig
	Payload []byte
}

type BatchResult struct {
	Results []Result
}

func (r BatchResult) RequiredFailed() bool {
	for _, result := range r.Results {
		if result.Required && result.Outcome != OutcomeOK {
			return true
		}
	}
	return false
}

func New(
	sampler *config.Sampler,
	resolver Resolver,
) *Client {
	baseTransport :=
		http.DefaultTransport.(*http.Transport).
			Clone()

	transport := traceIdentityTransport{
		base:       baseTransport,
		propagator: otel.GetTextMapPropagator(),
	}

	return &Client{
		HTTP: &http.Client{
			Transport: transport,
		},
		Resolver:      resolver,
		Sampler:       sampler,
		Sleep:         sleepContext,
		ParallelLimit: 16,
	}
}

func (c *Client) Call(
	ctx context.Context,
	slot string,
	call config.CallConfig,
	payload []byte,
) Result {
	result := Result{
		Slot:     slot,
		Required: call.Required,
		Outcome:  OutcomeError,
		Reason:   ReasonRequestError,
	}

	if c == nil || c.HTTP == nil || c.Resolver == nil || c.Sampler == nil {
		return result
	}

	base, err := c.Resolver.Resolve(call.Target)
	if err != nil {
		return result
	}

	endpoint, err := joinURL(base, call.Path)
	if err != nil {
		return result
	}

	resolvedURL, err := url.Parse(endpoint)
	if err != nil || resolvedURL.Host == "" {
		return result
	}

	traceIdentity := callTraceIdentity{
		Slot: slot,
	}

	retries := call.Retries.Count

	if retries < 0 || retries > config.MaxRetryCount {
		// Normal startup validation rejects this. Runtime callers that bypass
		// config validation degrade safely to one initial attempt.
		retries = 0
	}

	// DBLV-001: no retry inside a retry. A call made while serving a retry
	// attempt (or anything it caused) is attempted once.
	retries = retrybudget.Retries(ctx, retries)
	if retries < call.Retries.Count && call.Retries.Count > 0 && c.Retries != nil {
		c.Retries.RetrySuppressed(slot)
	}

	attempts := retries + 1

	for attempt := 1; attempt <= attempts; attempt++ {
		if err := ctx.Err(); err != nil {
			result.Outcome = OutcomeError
			result.Reason = ReasonCancelled
			return result
		}

		result.Attempts = attempt

		attemptCtx, cancel := context.WithTimeout(
			ctx,
			time.Duration(call.TimeoutMs)*time.Millisecond,
		)

		attemptCtx = context.WithValue(
			attemptCtx,
			callTraceIdentityContextKey{},
			traceIdentity,
		)
		if attempt > 1 {
			// DBLV-001: a retry attempt and its whole downstream subtree
			// run inside a retry subtree.
			attemptCtx = retrybudget.WithinRetrySubtree(attemptCtx)
		}
		if c.Retries != nil {
			c.Retries.Attempt(slot, attempt > 1)
		}

		start := time.Now()
		current := c.doAttempt(attemptCtx, endpoint, payload)
		current.Duration = time.Since(start)
		cancel()

		result.Outcome = current.Outcome
		result.Reason = current.Reason
		result.StatusCode = current.StatusCode
		result.Duration += current.Duration

		if result.Outcome == OutcomeOK {
			return result
		}

		if attempt == attempts {
			return result
		}

		backoff := time.Duration(call.Retries.BackoffMs) * time.Millisecond
		jitterCeiling := backoff / 4

		jitter, jitterErr := c.Sampler.Jitter(jitterCeiling)
		if jitterErr != nil {
			result.Outcome = OutcomeError
			result.Reason = ReasonRequestError
			return result
		}

		if err := c.sleep()(ctx, backoff+jitter); err != nil {
			result.Outcome = OutcomeError
			if errors.Is(err, context.Canceled) ||
				errors.Is(err, context.DeadlineExceeded) {
				result.Reason = ReasonCancelled
			} else {
				result.Reason = ReasonRequestError
			}
			return result
		}
	}

	return result
}

func (c *Client) Execute(ctx context.Context, calls []PlannedCall) BatchResult {
	results := make([]Result, len(calls))

	for i := 0; i < len(calls); {
		if !calls[i].Config.Parallel {
			results[i] = c.Call(
				ctx,
				calls[i].Slot,
				calls[i].Config,
				calls[i].Payload,
			)
			i++
			continue
		}

		end := i
		for end < len(calls) && calls[end].Config.Parallel {
			end++
		}

		c.executeParallelGroup(ctx, calls[i:end], results[i:end])
		i = end
	}

	return BatchResult{Results: results}
}

func (c *Client) executeParallelGroup(
	ctx context.Context,
	calls []PlannedCall,
	results []Result,
) {
	group, groupCtx := errgroup.WithContext(ctx)

	limit := c.ParallelLimit
	if limit <= 0 {
		limit = 1
	}
	if limit > len(calls) {
		limit = len(calls)
	}
	group.SetLimit(limit)

	for i := range calls {
		i := i

		group.Go(func() error {
			// Downstream failure is represented in Result rather than as an
			// errgroup error. This ensures one failed call does not cancel
			// unrelated optional work and all started goroutines are joined.
			results[i] = c.Call(
				groupCtx,
				calls[i].Slot,
				calls[i].Config,
				calls[i].Payload,
			)
			return nil
		})
	}

	_ = group.Wait()
}

type attemptResult struct {
	Outcome    string
	Reason     string
	StatusCode int
	Duration   time.Duration
}

func (c *Client) doAttempt(
	ctx context.Context,
	endpoint string,
	payload []byte,
) attemptResult {
	method := http.MethodGet
	var body io.Reader

	if len(payload) > 0 {
		method = http.MethodPost
		body = bytes.NewReader(payload)
	}

	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return attemptResult{
			Outcome: OutcomeError,
			Reason:  ReasonRequestError,
		}
	}
	if retrybudget.InRetrySubtree(ctx) {
		retrybudget.Mark(req)
	}

	resp, err := c.HTTP.Do(req)
	if err != nil {
		switch {
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			return attemptResult{
				Outcome: OutcomeTimeout,
				Reason:  ReasonTimeout,
			}
		case errors.Is(ctx.Err(), context.Canceled):
			return attemptResult{
				Outcome: OutcomeError,
				Reason:  ReasonCancelled,
			}
		default:
			return attemptResult{
				Outcome: OutcomeError,
				Reason:  ReasonConnectionError,
			}
		}
	}
	defer resp.Body.Close()

	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64*1024))

	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return attemptResult{
			Outcome:    OutcomeOK,
			Reason:     ReasonOK,
			StatusCode: resp.StatusCode,
		}
	case resp.StatusCode >= 500:
		return attemptResult{
			Outcome:    OutcomeError,
			Reason:     ReasonHTTP5xx,
			StatusCode: resp.StatusCode,
		}
	default:
		return attemptResult{
			Outcome:    OutcomeError,
			Reason:     ReasonHTTP4xx,
			StatusCode: resp.StatusCode,
		}
	}
}

func (c *Client) sleep() Sleeper {
	if c.Sleep != nil {
		return c.Sleep
	}
	return sleepContext
}

func sleepContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}

	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func joinURL(base, path string) (string, error) {
	u, err := url.Parse(base)
	if err != nil {
		return "", fmt.Errorf("parse resolved service address")
	}
	if u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("resolved service address is invalid")
	}

	relative, err := url.Parse(path)
	if err != nil {
		return "", fmt.Errorf("parse downstream path")
	}

	u.Path = strings.TrimRight(u.Path, "/") + "/" + strings.TrimLeft(relative.Path, "/")
	u.RawQuery = relative.RawQuery

	return u.String(), nil
}
