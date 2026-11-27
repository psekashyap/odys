package live

import (
	"bytes"
	"context"
	"fmt"
	"time"

	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/intervention"
	"github.com/psekashyap/odys/arena/internal/kubectl"
)

// controlBinary is the arena-node binary inside the (scratch) runtime image:
// no shell, no curl.
const controlBinary = "/arena-node"

func trimJSON(out []byte) []byte { return bytes.TrimSpace(out) }

type controlOp struct {
	op   intervention.Operation
	slot bool
	// provider is the provider family the slot must really be backed by,
	// empty for an operation that targets the service itself rather than a
	// provider-backed slot. The node checks it against its own world
	// configuration, so a Redis fault cannot land on a MinIO slot nor a
	// RabbitMQ one on a Kafka slot (DB5-011).
	provider string
	param    string
}

// controlOps maps a Mutation operation to the runtime intervention it uses.
// The paramName is the one numeric parameter the intervention takes.
var controlOps = map[provider.Operation]controlOp{
	"workload.latency":    {op: intervention.ServiceLatency, param: "latency_ms"},
	"workload.error_rate": {op: intervention.ServiceErrorRate, param: "error_ppm"},
	// F5: client-path latency at the datastore-operation boundary of one
	// local slot. The Redis server is never touched.
	"redis.latency": {op: intervention.DatastoreLatency, slot: true, provider: "redis", param: "latency_ms"},
}

// controlHandle drives the arena-node runtime intervention registry inside
// one exact pod through `kubectl exec ... /arena-node control`.
type controlHandle struct {
	ref    provider.Ref
	t      Target
	kube   *kubectl.Adapter
	ledger *Ledger
	deps   Deps
	audit  func(Resolution)
	// identity is the UID of the pod this handle talks to. A runtime
	// intervention lives in that pod's process and dies with it, so every
	// answer carries the identity of the instance that gave it (DB5-010).
	identity instanceIdentity
}

func (h *controlHandle) Ref() provider.Ref   { return h.ref }
func (h *controlHandle) Kind() provider.Kind { return h.t.Kind }

func (h *controlHandle) unreachable(detail string) error {
	return &provider.Error{Kind: provider.ErrorUnreachable, Ref: h.ref, Detail: detail}
}

// instance is the identity of the pod that answers, never empty.
func (h *controlHandle) instance(ctx context.Context) (string, error) {
	if id := h.identity.get(ctx); id != "" {
		return id, nil
	}

	return "", h.unreachable("target pod identity unavailable")
}

// call runs one control action and maps its typed outcome onto the seam.
func (h *controlHandle) call(ctx context.Context, action string, body any) (intervention.Response, error) {
	// No readable response means the pod, kubectl or the (disabled)
	// listener is not reachable; execControl surfaces nothing more specific.
	resp, err := execControl(ctx, h.kube, h.ref, h.t.Namespace, h.t.Pod, h.t.Container, action, body)
	if err != nil {
		return intervention.Response{}, err
	}
	if resp.Error != nil {
		return resp, h.mapError(resp.Error)
	}

	return resp, nil
}

func (h *controlHandle) mapError(e *intervention.Error) error {
	switch e.Kind {
	case intervention.ErrKindKeyConflict, intervention.ErrKindBusy:
		return &provider.Error{Kind: provider.ErrorKeyConflict, Ref: h.ref, Detail: string(e.Kind)}
	case intervention.ErrKindDisabled:
		return h.unreachable("runtime control is disabled")
	default:
		return &provider.Error{Kind: provider.ErrorInvalidMutation, Ref: h.ref, Detail: string(e.Kind)}
	}
}

func (h *controlHandle) Apply(ctx context.Context, m provider.Mutation) (provider.ApplyResult, error) {
	if err := m.Validate(); err != nil {
		return provider.ApplyResult{}, err
	}
	spec, ok := controlOps[m.Operation]
	if !ok {
		return provider.ApplyResult{}, &provider.Error{Kind: provider.ErrorInvalidMutation, Ref: h.ref, Detail: "unsupported operation"}
	}
	// The intervention expires inside arena-node at an absolute deadline:
	// that is exactly a target-native expiry, and nothing else is honest.
	if m.Expiry != provider.ExpiryTargetNative {
		return provider.ApplyResult{}, &provider.Error{Kind: provider.ErrorInvalidMutation, Ref: h.ref, Detail: "runtime interventions expire on the target; expiry must be TARGET_NATIVE"}
	}
	v, ok := m.Params[spec.param]
	if !ok || len(m.Params) != 1 {
		return provider.ApplyResult{}, &provider.Error{Kind: provider.ErrorInvalidMutation, Ref: h.ref, Detail: "unexpected parameters"}
	}

	is := intervention.Spec{Key: string(m.Key), Operation: spec.op, Params: map[string]int64{spec.param: v}, ExpiresAt: m.ExpiresAt}
	if spec.slot {
		if h.t.Slot == "" {
			return provider.ApplyResult{}, &provider.Error{Kind: provider.ErrorInvalidMutation, Ref: h.ref, Detail: "target has no datastore slot"}
		}
		is.Slot = h.t.Slot
		// The fault says which provider family its slot must be; the node
		// decides whether that is true of the slot it actually has.
		is.ProviderKind = spec.provider
	}

	// Nothing is applied to an instance whose identity is unknown: the
	// identity at the mutation boundary is what later evidence is held to.
	identity, err := h.instance(ctx)
	if err != nil {
		return provider.ApplyResult{}, err
	}
	resp, err := h.call(ctx, intervention.ActionApply, is)
	if err != nil {
		return provider.ApplyResult{}, err
	}
	// An episode-scoped target was late-bound to the service's sole Ready
	// pod; record which one the intervention landed on.
	if h.t.Scope == ScopeEpisode && h.audit != nil {
		h.audit(Resolution{Ref: h.ref, Key: m.Key, Namespace: h.t.Namespace, Service: h.t.Deployment, Pod: h.t.Pod, Candidates: 1, At: h.deps.Now()})
	}

	return provider.ApplyResult{
		Created:             resp.Created != nil && *resp.Created,
		AppliedAt:           resp.Status.AppliedAt,
		TargetIdentity:      identity,
		TargetIdentityKnown: true,
	}, nil
}

func (h *controlHandle) inspect(ctx context.Context, key provider.MutationKey, from, to time.Time) (intervention.Status, error) {
	resp, err := h.call(ctx, intervention.ActionInspect, intervention.InspectRequest{Key: string(key), From: from, To: to})
	if err != nil {
		return intervention.Status{}, err
	}
	if resp.Status == nil {
		return intervention.Status{}, h.unreachable("control response has no status")
	}

	return *resp.Status, nil
}

func (h *controlHandle) Inspect(ctx context.Context, key provider.MutationKey) (provider.Inspection, error) {
	identity, err := h.instance(ctx)
	if err != nil {
		return provider.Inspection{}, err
	}
	st, err := h.inspect(ctx, key, time.Time{}, time.Time{})
	if err != nil {
		return provider.Inspection{}, err
	}
	if !st.Found {
		return provider.Inspection{Presence: provider.Absent, TargetIdentity: identity}, nil
	}

	in := provider.Inspection{
		Presence: provider.Absent, Applied: true, AppliedAt: st.AppliedAt,
		ClearedAt: st.EndedAt, TargetIdentity: identity,
	}
	switch {
	case st.Active:
		in.Presence = provider.Present
	case st.Cause == intervention.CauseExpired:
		in.Cause = provider.ClearedByTargetTTL
	default:
		in.Cause = provider.ClearedByRevert
	}

	return in, nil
}

func (h *controlHandle) Revert(ctx context.Context, key provider.MutationKey) (provider.RevertResult, error) {
	resp, err := h.call(ctx, intervention.ActionRemove, intervention.RemoveRequest{Key: string(key)})
	if err != nil {
		return provider.RevertResult{}, err
	}

	return provider.RevertResult{Removed: resp.Removed != nil && *resp.Removed}, nil
}

// Sample reports the pod's private counters: business requests (or
// datastore operations on the slot) that reached the path in the window, and
// those that had the intervention applied.
func (h *controlHandle) Sample(ctx context.Context, key provider.MutationKey, from, to time.Time) (provider.Sample, error) {
	if !to.After(from) {
		return provider.Sample{}, fmt.Errorf("sample window must be non-empty")
	}
	identity, err := h.instance(ctx)
	if err != nil {
		return provider.Sample{}, err
	}
	st, err := h.inspect(ctx, key, from, to)
	if err != nil {
		return provider.Sample{}, err
	}

	return provider.Sample{Exercised: st.Exercised, Affected: st.Affected, TargetIdentity: identity}, nil
}
