package brainview

import (
	"regexp"
	"strings"
)

// Value vocabularies. Every string that reaches a BrainView either matches
// one of these patterns or is a member of one of these closed sets. A value
// that fails is dropped (identity fields drop the whole record); it is never
// copied through.

var (
	// Workload / service identity (the emitting actor, never a target).
	serviceNamePattern = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	// Kubernetes object name (pod, deployment, replicaset) — DNS-1123 subdomain.
	objectNamePattern = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9.-]{0,251}[a-z0-9])?$`)
	containerPattern  = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)

	// Service-local opaque dependency slots.
	callSlotPattern      = regexp.MustCompile(`^c[0-9]{1,4}$`)
	queueSlotPattern     = regexp.MustCompile(`^q[0-9]{1,4}$`)
	datastoreSlotPattern = regexp.MustCompile(`^d[0-9]{1,4}$`)

	traceIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)
	spanIDPattern  = regexp.MustCompile(`^[0-9a-f]{16}$`)

	// Correlation identifiers, pinned to the formats the arena-node
	// generates, so a free-form word cannot pass as a correlation id:
	// request ids are "req-<hex>-<hex>" (server.newRequestID), event ids are
	// 32 hex characters (queue.newEventID); order/decision ids are opaque
	// lowercase hex/uuid tokens.
	requestIDPattern = regexp.MustCompile(`^req-[0-9a-f]{1,16}-[0-9a-f]{1,16}$`)
	eventIDPattern   = regexp.MustCompile(`^[0-9a-f]{32}$`)
	opaqueIDPattern  = regexp.MustCompile(`^[0-9a-f]{8}(-?[0-9a-f]{4,32}){0,7}$`)

	// The service's own inbound route; never a URL, host or query.
	endpointPattern = regexp.MustCompile(`^/[A-Za-z0-9._~/-]{0,127}$`)

	httpStatusPattern = regexp.MustCompile(`^[1-5][0-9]{2}$`)

	// Prometheus histogram bucket bound.
	bucketBoundPattern = regexp.MustCompile(`^(\+Inf|[0-9]+(\.[0-9]+)?([eE][-+]?[0-9]+)?)$`)
)

// otherValue replaces a closed-set value the projection does not recognise,
// so an unknown outcome is visible as "something else" without its text.
const otherValue = "other"

var (
	logEvents = set("request_complete", "downstream_call", "datastore_op", "queue_publish", "queue_consume")

	serviceRoles = set("entry", "mid", "leaf", "worker", "front_door")

	outcomes = set("ok", "timeout", "cancelled", "degraded", "shed", "error", "success", "failure", "datastore_error")

	queueReasons = set("invalid_event_id", "event_id_message_id_mismatch", "handler_error", "handler_panic")

	datastoreKinds = set("postgres", "redis", "minio")

	datastoreOps = set("query", "insert", "update", "get", "set")

	httpMethods = set("GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS")
)

func set(values ...string) map[string]bool {
	out := make(map[string]bool, len(values))
	for _, v := range values {
		out[v] = true
	}

	return out
}

// closed returns v when it belongs to the set, otherValue for any other
// non-empty value and "" for an empty value.
func closed(v string, allowed map[string]bool) string {
	if v == "" {
		return ""
	}
	if allowed[v] {
		return v
	}

	return otherValue
}

// matched returns v when it matches the pattern and "" otherwise.
func matched(v string, p *regexp.Regexp) string {
	if p.MatchString(v) {
		return v
	}

	return ""
}

func validTraceID(v string) string {
	if traceIDPattern.MatchString(v) && v != strings.Repeat("0", 32) {
		return v
	}

	return ""
}

func validSpanID(v string) string {
	if spanIDPattern.MatchString(v) && v != strings.Repeat("0", 16) {
		return v
	}

	return ""
}
