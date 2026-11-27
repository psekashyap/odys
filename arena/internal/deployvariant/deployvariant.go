// Package deployvariant is the DEF-010 F-BAD-DEPLOY faulty-build variant of
// the arena-node runtime.
//
// The bad deployment F6 rolls out is the SAME arena-node binary as the good
// candidate, packaged in a derived image (Dockerfile.bad-deploy-v1) whose only
// difference is one baked-in environment variable, EnvVariant. The variant is
// therefore selected by image identity alone: the actuator swaps the pinned
// good image digest for the pinned bad image digest and nothing else, and no
// external or unvetted image is ever needed.
//
// The faulty behaviour is deliberately "readiness-passing but erroring": a
// variant never touches /health, /ready, /metrics or the runtime control
// listener, so the bad revision becomes Ready and the Deployment controller
// completes the rollout. A never-ready bad pod would leave the previous
// revision serving every request under RollingUpdate (maxUnavailable rounds
// to 0) and the regression would be invisible -- that was the DEF-010
// blocker. Here the regression is a deterministic fraction of ordinary
// business requests answered with the same generic 500 the F3 error path
// uses, visible to callers in metrics, traces and the qualification probe.
//
// Safety: the variant table is closed. An unknown non-empty value refuses to
// start the process (it never silently runs good or bad), an empty or unset
// value is the unchanged good behaviour, and nothing here logs, labels or
// otherwise names the variant in workload telemetry.
package deployvariant

import (
	"fmt"
	"hash/fnv"
	"sort"
	"sync"

	"github.com/psekashyap/odys/arena/internal/intervention"
)

// EnvVariant is the image-baked selector. It is never written by the
// Kubernetes adapter (kubectl.AllowedEnv) or by world materialization.
const EnvVariant = "ARENA_DEPLOY_VARIANT"

// Variant is one closed, versioned faulty-build behaviour.
type Variant struct {
	// Name is the exact EnvVariant value that selects it.
	Name string
	// ErrorPPM is the deterministic fraction, in parts per million, of
	// ordinary business request attempts answered with a generic 500.
	ErrorPPM int64
}

// BadV1 is the only registered variant: 25% of business request attempts
// fail. Selection is per attempt (trace/span, as DBLV-001 requires), so a
// caller retry is an independent draw and retries cannot amplify it into an
// outage; at the qualification probe rates (<= ~30 rps) it stays far inside
// the 30/s retry ceiling.
var BadV1 = Variant{Name: "bad-v1", ErrorPPM: 250000}

var registered = map[string]Variant{BadV1.Name: BadV1}

// Names lists the registered variant names, sorted.
func Names() []string {
	out := make([]string, 0, len(registered))
	for n := range registered {
		out = append(out, n)
	}
	sort.Strings(out)

	return out
}

// Lookup returns the registered variant for name.
func Lookup(name string) (Variant, bool) {
	v, ok := registered[name]

	return v, ok
}

// FromEnv reads EnvVariant. ok=false with a nil error is the good build. Any
// value that is not exactly a registered name is an error: the process must
// refuse to start rather than guess.
func FromEnv(getenv func(string) string) (Variant, bool, error) {
	if getenv == nil {
		return Variant{}, false, fmt.Errorf("deploy variant: getenv is required")
	}
	raw := getenv(EnvVariant)
	if raw == "" {
		return Variant{}, false, nil
	}
	v, ok := registered[raw]
	if !ok {
		return Variant{}, false, fmt.Errorf("deploy variant: %s is not a registered variant", EnvVariant)
	}

	return v, true, nil
}

// selectionKey is fixed per variant so the same request input always gives
// the same answer in every bad pod of the same variant.
func (v Variant) selectionKey() string { return "deploy-variant/" + v.Name }

// Selected is the deterministic per-attempt selector.
func (v Variant) Selected(input string) bool {
	h := fnv.New64a()
	_, _ = h.Write([]byte(v.selectionKey()))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(input))

	return int64(h.Sum64()%1000000) < v.ErrorPPM
}

// Requester is the business-request hook shape of server.BusinessIntervention.
// It is declared here so this package does not import the server.
type Requester interface {
	Request(input string) intervention.Decision
}

// downstreamObserver mirrors server.DownstreamObserver.
type downstreamObserver interface {
	Downstream(slot string, failed bool)
}

// Hook composes the variant with the (optional) runtime intervention
// registry. The registry still sees every request, so F2/F3 evidence and the
// passive downstream observation are unchanged.
type Hook struct {
	v    Variant
	base Requester

	mu  sync.Mutex
	seq uint64
}

// NewHook wraps base (which may be nil) with variant v.
func NewHook(v Variant, base Requester) *Hook {
	return &Hook{v: v, base: base}
}

// Request implements server.BusinessIntervention.
func (h *Hook) Request(input string) intervention.Decision {
	var d intervention.Decision
	if h.base != nil {
		d = h.base.Request(input)
	}
	if input == "" {
		h.mu.Lock()
		h.seq++
		input = fmt.Sprintf("seq:%d", h.seq)
		h.mu.Unlock()
	}
	if h.v.Selected(input) {
		d.Fail = true
	}

	return d
}

// Downstream implements server.DownstreamObserver by delegation only.
func (h *Hook) Downstream(slot string, failed bool) {
	if o, ok := h.base.(downstreamObserver); ok {
		o.Downstream(slot, failed)
	}
}
