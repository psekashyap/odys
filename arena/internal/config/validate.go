package config

import (
	"fmt"
	"math"
	"regexp"
	"strings"
	"time"
)

// Safety ceilings bound synthetic failure injection while retaining enough
// range to model severe incidents deliberately.
const (
	MaxRetryCount          = 100
	MaxWorkCPUMilliseconds = 60_000
	MaxWorkAllocKiB        = 65_536
)

var queueNamePattern = regexp.MustCompile(
	`^[a-z0-9](?:[a-z0-9._-]{0,126}[a-z0-9])?$`,
)

func (c Config) Validate() error {
	if strings.TrimSpace(c.Service.Name) == "" {
		return fmt.Errorf("service.name must be non-empty")
	}

	switch c.Service.Role {
	case "entry", "mid", "leaf", "worker", "front_door":
	default:
		return fmt.Errorf("service.role %q is invalid", c.Service.Role)
	}

	if c.Server.Port < 1 || c.Server.Port > 65535 {
		return fmt.Errorf("server.port must be between 1 and 65535")
	}
	if c.Server.MaxConcurrent <= 0 {
		return fmt.Errorf("server.max_concurrent must be > 0")
	}

	if c.Telemetry.MetricDialect != "canonical" {
		return fmt.Errorf("telemetry.metric_dialect must be canonical")
	}
	if c.Telemetry.LogFormat != "json" {
		return fmt.Errorf("telemetry.log_format must be json")
	}
	if !finite(c.Telemetry.SampleRatio) ||
		c.Telemetry.SampleRatio < 0 ||
		c.Telemetry.SampleRatio > 1 {
		return fmt.Errorf("telemetry.sample_ratio must be between 0 and 1")
	}
	if b := c.Telemetry.HistogramBucketsS; b != nil {
		if len(b) < MinHistogramBuckets || len(b) > MaxHistogramBuckets {
			return fmt.Errorf("telemetry.histogram_buckets_s must carry %d..%d bounds", MinHistogramBuckets, MaxHistogramBuckets)
		}
		for i, v := range b {
			if !finite(v) || v < MinHistogramBoundS || v > 2*MaxHistogramBoundS || (i > 0 && v <= b[i-1]) {
				return fmt.Errorf("telemetry.histogram_buckets_s must be strictly ascending finite bounds in [%g, %g] s", MinHistogramBoundS, 2*MaxHistogramBoundS)
			}
		}
	}

	if !finite(c.Behaviour.ShedLoadAbove) ||
		c.Behaviour.ShedLoadAbove <= 0 ||
		c.Behaviour.ShedLoadAbove > 1 {
		return fmt.Errorf("behaviour.shed_load_above must be > 0 and <= 1")
	}

	paths := make(map[string]struct{}, len(c.Endpoints))
	hasPositiveWeight := false

	for ei, ep := range c.Endpoints {
		prefix := fmt.Sprintf("endpoints[%d]", ei)

		if strings.TrimSpace(ep.Path) == "" {
			return fmt.Errorf("%s.path must be non-empty", prefix)
		}
		routingConfigured :=
			ep.Routing.Policy != "" ||
				len(ep.Routing.Targets) > 0

		if c.Service.Role == "front_door" {
			if len(ep.Calls) > 0 {
				return fmt.Errorf(
					"%s.calls must be empty when front_door routing is configured",
					prefix,
				)
			}
			if !routingConfigured {
				return fmt.Errorf(
					"%s.routing is required for front_door",
					prefix,
				)
			}
			if ep.Routing.Policy != "round_robin" {
				return fmt.Errorf(
					"%s.routing.policy must be round_robin",
					prefix,
				)
			}
			if len(ep.Routing.Targets) < 2 {
				return fmt.Errorf(
					"%s.routing.targets must contain at least 2 targets",
					prefix,
				)
			}

			seenTargets := make(map[string]struct{}, len(ep.Routing.Targets))
			for ti, target := range ep.Routing.Targets {
				if target == "" ||
					target != strings.TrimSpace(target) {
					return fmt.Errorf(
						"%s.routing.targets[%d] must be non-empty without surrounding whitespace",
						prefix,
						ti,
					)
				}
				if _, exists := seenTargets[target]; exists {
					return fmt.Errorf(
						"%s.routing.targets contains duplicate target %q",
						prefix,
						target,
					)
				}
				seenTargets[target] = struct{}{}
			}
		} else if routingConfigured {
			return fmt.Errorf(
				"%s.routing is only valid for front_door",
				prefix,
			)
		}

		if ep.Path != strings.TrimSpace(ep.Path) ||
			!strings.HasPrefix(ep.Path, "/") ||
			strings.ContainsAny(ep.Path, "{}?# \t\r\n") {
			return fmt.Errorf(
				"%s.path must be a literal absolute HTTP path",
				prefix,
			)
		}
		switch ep.Path {
		case "/health", "/ready", "/metrics":
			return fmt.Errorf("%s.path %q is reserved", prefix, ep.Path)
		}
		if _, exists := paths[ep.Path]; exists {
			return fmt.Errorf("%s.path %q is duplicated", prefix, ep.Path)
		}
		paths[ep.Path] = struct{}{}

		if ep.Weight < 0 {
			return fmt.Errorf("%s.weight must be >= 0", prefix)
		}
		if ep.Weight > 0 {
			hasPositiveWeight = true
		}

		if err := ep.Work.validate(prefix + ".work"); err != nil {
			return err
		}

		for ci, call := range ep.Calls {
			if err := validateCall(
				call,
				fmt.Sprintf("%s.calls[%d]", prefix, ci),
			); err != nil {
				return err
			}
		}

		for di, op := range ep.Datastore {
			if err := c.validateDatastoreOp(
				op,
				fmt.Sprintf("%s.datastore[%d]", prefix, di),
			); err != nil {
				return err
			}
		}
	}

	if !hasPositiveWeight {
		return fmt.Errorf("at least one endpoint must have weight > 0")
	}

	for i, consumer := range c.Consumers {
		prefix := fmt.Sprintf("consumers[%d]", i)

		if err := validateQueueName(
			consumer.Queue,
			prefix+".queue",
		); err != nil {
			return err
		}
		if consumer.Concurrency <= 0 {
			return fmt.Errorf("%s.concurrency must be > 0", prefix)
		}
		if consumer.OnError.Retry < 0 {
			return fmt.Errorf("%s.on_error.retry must be >= 0", prefix)
		}
		if consumer.OnError.Retry > MaxRetryCount {
			return fmt.Errorf(
				"%s.on_error.retry must be <= %d",
				prefix,
				MaxRetryCount,
			)
		}
		if err := consumer.Work.validate(prefix + ".work"); err != nil {
			return err
		}

		// continue_path is optional for backward compatibility. When present,
		// it must resolve to an already validated service-local endpoint.
		if consumer.ContinuePath != "" {
			if _, ok := paths[consumer.ContinuePath]; !ok {
				return fmt.Errorf(
					"%s.continue_path %q does not resolve to a configured endpoint",
					prefix,
					consumer.ContinuePath,
				)
			}
		}
	}

	for ei, ep := range c.Endpoints {
		if err := c.validateEndpointCache(
			ep,
			fmt.Sprintf(
				"endpoints[%d].cache",
				ei,
			),
		); err != nil {
			return err
		}
	}

	return c.validateDatastores()
}

// validateDatastores checks every datastores[*] entry.
func (c Config) validateDatastores() error {
	for ref, ds := range c.Datastores {
		if strings.TrimSpace(ref) == "" {
			return fmt.Errorf("datastore reference must be non-empty")
		}

		if ds.LockTimeoutMs != 0 && ds.Kind != "postgres" {
			return fmt.Errorf("datastores[%q].lock_timeout_ms is only valid for postgres", ref)
		}

		switch ds.Kind {
		case "postgres":
			if strings.TrimSpace(ds.DSNEnv) == "" {
				return fmt.Errorf("datastores[%q].dsn_env is required for postgres", ref)
			}
			if ds.Pool <= 0 {
				return fmt.Errorf("datastores[%q].pool must be > 0", ref)
			}
			if ds.LockTimeoutMs < 0 || ds.LockTimeoutMs > MaxDatastoreLockTimeoutMs {
				return fmt.Errorf("datastores[%q].lock_timeout_ms must be in 0..%d (0 = off)", ref, MaxDatastoreLockTimeoutMs)
			}
		case "redis":
			if strings.TrimSpace(ds.AddrEnv) == "" {
				return fmt.Errorf("datastores[%q].addr_env is required for redis", ref)
			}
			if ds.Pool <= 0 {
				return fmt.Errorf("datastores[%q].pool must be > 0", ref)
			}
		case "minio":
			if strings.TrimSpace(ds.AddrEnv) == "" {
				return fmt.Errorf("datastores[%q].addr_env is required for minio", ref)
			}
			if strings.TrimSpace(ds.AccessKeyEnv) == "" {
				return fmt.Errorf("datastores[%q].access_key_env is required for minio", ref)
			}
			if strings.TrimSpace(ds.SecretKeyEnv) == "" {
				return fmt.Errorf("datastores[%q].secret_key_env is required for minio", ref)
			}
			if strings.TrimSpace(ds.Bucket) == "" {
				return fmt.Errorf("datastores[%q].bucket is required for minio", ref)
			}
			if ds.Pool <= 0 {
				return fmt.Errorf("datastores[%q].pool must be > 0", ref)
			}
		default:
			return fmt.Errorf(
				"datastores[%q].kind %q is invalid",
				ref,
				ds.Kind,
			)
		}
	}

	return nil
}

var serviceTargetPattern = regexp.MustCompile(
	`^[a-z0-9](?:[a-z0-9-]*[a-z0-9])?$`,
)

func validateCall(call CallConfig, prefix string) error {
	if call.Retries.Count < 0 {
		return fmt.Errorf("%s.retries.count must be >= 0", prefix)
	}
	if call.Retries.Count > MaxRetryCount {
		return fmt.Errorf(
			"%s.retries.count must be <= %d",
			prefix,
			MaxRetryCount,
		)
	}
	if call.Retries.BackoffMs < 0 {
		return fmt.Errorf("%s.retries.backoff_ms must be >= 0", prefix)
	}
	if !durationMillisFits(call.Retries.BackoffMs) {
		return fmt.Errorf(
			"%s.retries.backoff_ms exceeds time.Duration capacity",
			prefix,
		)
	}
	if call.PayloadBytes < 0 {
		return fmt.Errorf("%s.payload_bytes must be >= 0", prefix)
	}

	switch call.Kind {
	case "sync":
		if strings.TrimSpace(call.Target) == "" {
			return fmt.Errorf("%s.target must be non-empty", prefix)
		}
		if strings.HasPrefix(call.Target, "queue:") {
			return fmt.Errorf("%s.target must not begin with queue: for sync calls", prefix)
		}
		if !serviceTargetPattern.MatchString(call.Target) {
			return fmt.Errorf("%s.target must be a service target", prefix)
		}
		if strings.TrimSpace(call.Path) == "" {
			return fmt.Errorf("%s.path is required for sync calls", prefix)
		}
		if call.TimeoutMs <= 0 {
			return fmt.Errorf("%s.timeout_ms must be > 0 for sync calls", prefix)
		}
		if !durationMillisFits(call.TimeoutMs) {
			return fmt.Errorf(
				"%s.timeout_ms exceeds time.Duration capacity",
				prefix,
			)
		}

	case "async_publish":
		if !strings.HasPrefix(
			call.Target,
			"queue:",
		) {
			return fmt.Errorf(
				"%s.target must begin with queue: and name a queue for async_publish",
				prefix,
			)
		}

		queueName := strings.TrimPrefix(
			call.Target,
			"queue:",
		)

		if err := validateQueueName(
			queueName,
			prefix+".target",
		); err != nil {
			return err
		}
		if call.PayloadBytes <= 0 {
			return fmt.Errorf("%s.payload_bytes must be > 0 for async_publish", prefix)
		}

	default:
		return fmt.Errorf("%s.kind %q is invalid", prefix, call.Kind)
	}

	return nil
}

func (c Config) validateDatastoreOp(op DatastoreOp, prefix string) error {
	ds, ok := c.Datastores[op.Ref]
	if !ok {
		return fmt.Errorf("%s.ref %q does not resolve to a configured datastore", prefix, op.Ref)
	}

	switch op.Op {
	case "query", "insert", "update", "get", "set":
	default:
		return fmt.Errorf("%s.op %q is invalid", prefix, op.Op)
	}

	switch ds.Kind {
	case "postgres":
		if op.Op != "query" && op.Op != "insert" && op.Op != "update" {
			return fmt.Errorf(
				"%s.op %q is incompatible with postgres datastore %q",
				prefix,
				op.Op,
				op.Ref,
			)
		}
	case "redis":
		if op.Op != "get" && op.Op != "set" {
			return fmt.Errorf(
				"%s.op %q is incompatible with redis datastore %q",
				prefix,
				op.Op,
				op.Ref,
			)
		}
	case "minio":
		if op.Op != "get" && op.Op != "set" {
			return fmt.Errorf(
				"%s.op %q is incompatible with minio datastore %q",
				prefix,
				op.Op,
				op.Ref,
			)
		}
	}

	if err := op.Rows.validate(prefix+".rows", true); err != nil {
		return err
	}
	if err := op.CostMs.validate(prefix+".cost_ms", true); err != nil {
		return err
	}

	if !finite(op.HitRatio) || op.HitRatio < 0 || op.HitRatio > 1 {
		return fmt.Errorf("%s.hit_ratio must be between 0 and 1", prefix)
	}
	if op.MissPenaltyMs < 0 {
		return fmt.Errorf("%s.miss_penalty_ms must be >= 0", prefix)
	}

	return nil
}

func (w WorkConfig) validate(prefix string) error {
	if err := w.CPUMs.validate(
		prefix+".cpu_ms",
		true,
	); err != nil {
		return err
	}

	if upper := w.CPUMs.upperBound(); upper >
		MaxWorkCPUMilliseconds {
		return fmt.Errorf(
			"%s.cpu_ms exceeds safety ceiling %.0fms",
			prefix,
			float64(MaxWorkCPUMilliseconds),
		)
	}

	if err := w.AllocKB.validate(
		prefix+".alloc_kb",
		true,
	); err != nil {
		return err
	}

	if upper := w.AllocKB.upperBound(); upper >
		MaxWorkAllocKiB {
		return fmt.Errorf(
			"%s.alloc_kb exceeds safety ceiling %.0fKiB",
			prefix,
			float64(MaxWorkAllocKiB),
		)
	}

	return nil
}

// Validate validates a distribution without requiring an additional runtime
// clamp. Runtime-dangerous fields call validate with requireBound=true.
func (d Dist) Validate() error {
	return d.validate("distribution", false)
}

func (d Dist) validate(prefix string, requireBound bool) error {
	switch d.Kind {
	case "fixed":
		if !finite(d.Value) || d.Value < 0 {
			return fmt.Errorf("%s fixed value must be finite and >= 0", prefix)
		}

	case "uniform":
		if !finite(d.Min) || !finite(d.Max) {
			return fmt.Errorf("%s uniform min/max must be finite", prefix)
		}
		if d.Min < 0 {
			return fmt.Errorf("%s uniform min must be >= 0", prefix)
		}
		if d.Max < d.Min {
			return fmt.Errorf("%s uniform max must be >= min", prefix)
		}

	case "lognormal":
		if !finite(d.Median) || d.Median <= 0 {
			return fmt.Errorf("%s lognormal median must be finite and > 0", prefix)
		}
		if !finite(d.Sigma) || d.Sigma < 0 {
			return fmt.Errorf("%s lognormal sigma must be finite and >= 0", prefix)
		}
		if !finite(d.Min) || d.Min < 0 {
			return fmt.Errorf("%s lognormal min must be finite and >= 0", prefix)
		}

		if requireBound {
			if !finite(d.Max) || d.Max <= 0 {
				return fmt.Errorf(
					"%s lognormal max must be a finite positive safety clamp",
					prefix,
				)
			}
		} else if d.Max != 0 && (!finite(d.Max) || d.Max < d.Min) {
			return fmt.Errorf("%s lognormal max must be finite and >= min", prefix)
		}

		if d.Max != 0 && d.Max < d.Min {
			return fmt.Errorf("%s lognormal max must be >= min", prefix)
		}

	case "zipf":
		if !finite(d.Min) || !finite(d.Max) {
			return fmt.Errorf("%s zipf min/max must be finite", prefix)
		}
		if d.Min < 0 || d.Max < d.Min {
			return fmt.Errorf("%s zipf requires 0 <= min <= max", prefix)
		}
		if math.Trunc(d.Min) != d.Min || math.Trunc(d.Max) != d.Max {
			return fmt.Errorf("%s zipf min/max must be whole numbers", prefix)
		}
		if !finite(d.S) || d.S <= 1 {
			return fmt.Errorf("%s zipf s must be finite and > 1", prefix)
		}

	default:
		return fmt.Errorf("%s kind %q is invalid", prefix, d.Kind)
	}

	return nil
}

func (d Dist) upperBound() float64 {
	switch d.Kind {
	case "fixed":
		return d.Value

	case "uniform", "lognormal", "zipf":
		return d.Max

	default:
		return 0
	}
}

func validateQueueName(
	name string,
	prefix string,
) error {
	if name == "" {
		return fmt.Errorf(
			"%s must be non-empty",
			prefix,
		)
	}

	if name != strings.TrimSpace(name) ||
		!queueNamePattern.MatchString(name) {
		return fmt.Errorf(
			"%s must use canonical lowercase queue syntax",
			prefix,
		)
	}

	return nil
}

func finite(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

func durationMillisFits(ms int) bool {
	if ms < 0 {
		return false
	}

	return uint64(ms) <=
		uint64(math.MaxInt64/int64(time.Millisecond))
}
