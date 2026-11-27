package live

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/intervention"
	"github.com/psekashyap/odys/arena/internal/kubectl"
)

// Provider-specific handle for F-KAFKA-CONSUMER-SLOWDOWN. It does NOT use the
// generic CONSUMER_SLOWDOWN runtime intervention. The mechanism is the
// existing franz-go fetch pause, owned by the arena-node consumer process and
// reached like every other runtime control: the existing Kubernetes exec
// adapter runs `/arena-node control kafka <apply|inspect|remove> <json>`, which
// talks to the 127.0.0.1 control listener, which routes to the pauser of the
// existing KafkaConsumeSession.
//
// This handle never instantiates a Kafka client, never knows a broker address
// or credential, and never touches offsets, commits, consumer groups or
// topics. Runtime control is off by default: a disabled listener, a missing
// consumer session or any unreadable response is reported UNREACHABLE (fail
// closed), never applied and never faked.
//
// A franz-go pause has no expiry of its own, so the mutation carries no
// target-side deadline (ExpiryNone, RecoveryMode CONTROLLER_RECONCILE): only
// Revert resumes it, and only the pause this mutation introduced. The recovery
// deadline is the external control-state store's.
//
// UNVERIFIED(F-KAFKA-CONSUMER-SLOWDOWN): provider plumbing implemented but never
// executed against a real broker. Registry-disabled until post-DAY4_FINAL qualification.

// OperationKafkaFetchPause is the Mutation operation of the Kafka actuator.
const OperationKafkaFetchPause provider.Operation = "kafka.fetch_pause"

// FetchPauser is the narrow external capability the handle needs: the three
// private control actions, nothing else.
type FetchPauser interface {
	Apply(ctx context.Context, req intervention.KafkaApplyRequest) (intervention.KafkaState, bool, error)
	Inspect(ctx context.Context, req intervention.KafkaInspectRequest) (intervention.KafkaState, error)
	Remove(ctx context.Context, req intervention.KafkaRemoveRequest) (bool, error)
}

// KafkaFetchOpener builds the pause capability for one resolved target. The
// production opener is the exec-backed loopback control path.
type KafkaFetchOpener func(ctx context.Context, ref provider.Ref, t Target, kube *kubectl.Adapter) (FetchPauser, error)

// openKafkaControl is the production opener: the exec adapter over the
// existing kubectl runner, addressing exactly the resolved pod.
func openKafkaControl(_ context.Context, ref provider.Ref, t Target, kube *kubectl.Adapter) (FetchPauser, error) {
	if kube == nil || t.Pod == "" {
		return nil, &provider.Error{Kind: provider.ErrorUnreachable, Ref: ref, Detail: "no pod to reach runtime control on"}
	}

	return kafkaExec{kube: kube, t: t}, nil
}

// kafkaExec drives the control subcommand inside one exact pod.
type kafkaExec struct {
	kube *kubectl.Adapter
	t    Target
}

func (k kafkaExec) call(ctx context.Context, action string, body any) (intervention.KafkaResponse, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return intervention.KafkaResponse{}, err
	}

	out, _ := k.kube.ExecIn(ctx, k.t.Namespace, k.t.Pod, k.t.Container, controlBinary, "control", "kafka", action, string(raw))
	if ctx.Err() != nil {
		return intervention.KafkaResponse{}, ctx.Err()
	}

	var resp intervention.KafkaResponse
	if jerr := json.Unmarshal(bytes.TrimSpace(out), &resp); jerr != nil {
		// No readable response: the pod, kubectl or the (disabled) listener
		// is not reachable. Nothing more specific is surfaced.
		return intervention.KafkaResponse{}, &intervention.Error{Kind: intervention.ErrKindDisabled, Detail: "runtime control is disabled or the pod is unreachable"}
	}
	if resp.Error != nil {
		return resp, resp.Error
	}

	return resp, nil
}

func (k kafkaExec) Apply(ctx context.Context, req intervention.KafkaApplyRequest) (intervention.KafkaState, bool, error) {
	resp, err := k.call(ctx, intervention.ActionApply, req)
	if err != nil {
		return intervention.KafkaState{}, false, err
	}
	if resp.State == nil || resp.Created == nil {
		return intervention.KafkaState{}, false, &intervention.Error{Kind: intervention.ErrKindDisabled, Detail: "control response is incomplete"}
	}

	return *resp.State, *resp.Created, nil
}

func (k kafkaExec) Inspect(ctx context.Context, req intervention.KafkaInspectRequest) (intervention.KafkaState, error) {
	resp, err := k.call(ctx, intervention.ActionInspect, req)
	if err != nil {
		return intervention.KafkaState{}, err
	}
	if resp.State == nil {
		return intervention.KafkaState{}, &intervention.Error{Kind: intervention.ErrKindDisabled, Detail: "control response is incomplete"}
	}

	return *resp.State, nil
}

func (k kafkaExec) Remove(ctx context.Context, req intervention.KafkaRemoveRequest) (bool, error) {
	resp, err := k.call(ctx, intervention.ActionRemove, req)
	if err != nil {
		return false, err
	}
	if resp.Removed == nil {
		return false, &intervention.Error{Kind: intervention.ErrKindDisabled, Detail: "control response is incomplete"}
	}

	return *resp.Removed, nil
}

type kafkaHandle struct {
	ref    provider.Ref
	t      Target
	pauser FetchPauser
	// identity is the UID of the consumer pod whose process holds the
	// pause. The pause dies with that process, so every answer carries the
	// identity of the instance that gave it (DB5-010).
	identity instanceIdentity
}

func (h *kafkaHandle) Ref() provider.Ref   { return h.ref }
func (h *kafkaHandle) Kind() provider.Kind { return h.t.Kind }

func (h *kafkaHandle) invalid(detail string) error {
	return &provider.Error{Kind: provider.ErrorInvalidMutation, Ref: h.ref, Detail: detail}
}

func (h *kafkaHandle) unreachable(detail string) error {
	return &provider.Error{Kind: provider.ErrorUnreachable, Ref: h.ref, Detail: detail}
}

// instance is the identity of the consumer pod that answers, never empty.
func (h *kafkaHandle) instance(ctx context.Context) (string, error) {
	if id := h.identity.get(ctx); id != "" {
		return id, nil
	}

	return "", h.unreachable("consumer pod identity unavailable")
}

// mapError maps the typed private control errors onto the seam. Everything
// that means "cannot reach or verify the target" is UNREACHABLE.
func (h *kafkaHandle) mapError(err error) error {
	var ie *intervention.Error
	if !errors.As(err, &ie) {
		return h.unreachable("kafka control unavailable")
	}
	switch ie.Kind {
	case intervention.ErrKindKeyConflict:
		return &provider.Error{Kind: provider.ErrorKeyConflict, Ref: h.ref, Detail: "kafka fetch pause key or scope conflict"}
	case intervention.ErrKindDisabled, intervention.ErrKindNoConsumer, intervention.ErrKindNotVerified:
		return h.unreachable(string(ie.Kind))
	default:
		return h.invalid(string(ie.Kind))
	}
}

func (h *kafkaHandle) Apply(ctx context.Context, m provider.Mutation) (provider.ApplyResult, error) {
	if err := m.Validate(); err != nil {
		return provider.ApplyResult{}, err
	}
	if m.Operation != OperationKafkaFetchPause {
		return provider.ApplyResult{}, h.invalid("unsupported operation")
	}
	// A fetch pause never expires on its own; claiming a target-side expiry
	// would be dishonest.
	if m.Expiry != provider.ExpiryNone {
		return provider.ApplyResult{}, h.invalid("a Kafka fetch pause does not expire on the target; expiry must be NONE")
	}
	part, ok := m.Params["partition"]
	if !ok || len(m.Params) != 1 || part < int64(intervention.KafkaWholeTopic) || part > 1<<20 {
		return provider.ApplyResult{}, h.invalid("unexpected parameters")
	}

	// Nothing is paused on a consumer whose identity is unknown: the
	// identity at the mutation boundary is what later evidence is held to.
	identity, err := h.instance(ctx)
	if err != nil {
		return provider.ApplyResult{}, err
	}
	st, created, err := h.pauser.Apply(ctx, intervention.KafkaApplyRequest{Key: string(m.Key), Topic: h.t.Topic, Partition: int32(part)})
	if err != nil {
		return provider.ApplyResult{}, h.mapError(err)
	}

	return provider.ApplyResult{Created: created, AppliedAt: st.AppliedAt, TargetIdentity: identity, TargetIdentityKnown: true}, nil
}

func (h *kafkaHandle) Inspect(ctx context.Context, key provider.MutationKey) (provider.Inspection, error) {
	identity, err := h.instance(ctx)
	if err != nil {
		return provider.Inspection{}, err
	}
	st, err := h.pauser.Inspect(ctx, intervention.KafkaInspectRequest{Key: string(key), Topic: h.t.Topic})
	if err != nil {
		return provider.Inspection{}, h.mapError(err)
	}
	if !st.Found {
		// Never applied on this process: absent, whatever the reason (for
		// example the process holding the pause was replaced, and the pause
		// disappeared with its client).
		return provider.Inspection{Presence: provider.Absent, TargetIdentity: identity}, nil
	}

	out := provider.Inspection{
		Presence: provider.Absent, Applied: true, AppliedAt: st.AppliedAt,
		ClearedAt: st.ClearedAt, TargetIdentity: identity,
	}
	switch {
	case st.Active && st.Paused:
		out.Presence = provider.Present
	case !st.Active:
		out.Cause = provider.ClearedByRevert
	}

	return out, nil
}

func (h *kafkaHandle) Revert(ctx context.Context, key provider.MutationKey) (provider.RevertResult, error) {
	removed, err := h.pauser.Remove(ctx, intervention.KafkaRemoveRequest{Key: string(key), Topic: h.t.Topic})
	if err != nil {
		return provider.RevertResult{}, h.mapError(err)
	}

	return provider.RevertResult{Removed: removed}, nil
}

func (h *kafkaHandle) Sample(ctx context.Context, key provider.MutationKey, from, to time.Time) (provider.Sample, error) {
	if !to.After(from) {
		return provider.Sample{}, fmt.Errorf("sample window must be non-empty")
	}
	identity, err := h.instance(ctx)
	if err != nil {
		return provider.Sample{}, err
	}
	st, err := h.pauser.Inspect(ctx, intervention.KafkaInspectRequest{Key: string(key), Topic: h.t.Topic, From: from, To: to})
	if err != nil {
		return provider.Sample{}, h.mapError(err)
	}

	return provider.Sample{Exercised: st.Exercised, Affected: st.Affected, TargetIdentity: identity}, nil
}

func (r *Resolver) kafka(ctx context.Context, ref provider.Ref, t Target) (provider.Handle, error) {
	t, identity, err := r.podInstance(ctx, ref, t)
	if err != nil {
		return nil, err
	}
	if r.deps.KafkaFetch == nil {
		return nil, &provider.Error{Kind: provider.ErrorUnreachable, Ref: ref, Detail: "kafka fetch control is not configured"}
	}
	p, err := r.deps.KafkaFetch(ctx, ref, t, r.kube)
	if err != nil || p == nil {
		return nil, &provider.Error{Kind: provider.ErrorUnreachable, Ref: ref, Detail: "kafka fetch control unreachable"}
	}

	return &kafkaHandle{ref: ref, t: t, pauser: p, identity: identity}, nil
}
