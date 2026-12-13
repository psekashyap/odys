// Package kafkapause is the arena-node side of KAFKA_FETCH_PAUSE: an
// in-process hub that routes the private control actions to the pause
// capability of the EXISTING Kafka consumer session serving a topic.
//
// The hub creates no Kafka client and holds no broker address, credential or
// TLS material. Ownership state lives inside each session's KafkaFetchPauser
// and therefore has exactly the lifetime of the kgo client whose pause it
// describes: when the process (and its client) is replaced, both disappear
// together, so nothing is persisted on disk. Durable recovery intent and the
// recovery deadline stay in the external control-state store.
//
// Nothing here writes logs, metrics or trace attributes.
//
// UNVERIFIED(F-KAFKA-CONSUMER-SLOWDOWN): provider plumbing implemented but never
// executed against a real broker. Registry-disabled until post-DAY4_FINAL qualification.
package kafkapause

import (
	"errors"
	"sync"

	"github.com/psekashyap/odys/arena/internal/intervention"
	"github.com/psekashyap/odys/arena/internal/queue"
)

// Hub maps a consumed topic to the pauser of the session consuming it.
type Hub struct {
	mu      sync.Mutex
	pausers map[string]*queue.KafkaFetchPauser
}

var _ intervention.KafkaFetchControl = (*Hub)(nil)

func NewHub() *Hub { return &Hub{pausers: map[string]*queue.KafkaFetchPauser{}} }

// Register makes the session's pauser reachable for topic. It is called when
// the consumer session is created.
func (h *Hub) Register(topic string, p *queue.KafkaFetchPauser) {
	if h == nil || p == nil {
		return
	}

	h.mu.Lock()
	defer h.mu.Unlock()

	h.pausers[topic] = p
}

// Unregister removes topic only if it is still served by p, so a replaced
// session never unregisters its successor.
func (h *Hub) Unregister(topic string, p *queue.KafkaFetchPauser) {
	if h == nil {
		return
	}

	h.mu.Lock()
	defer h.mu.Unlock()

	if h.pausers[topic] == p {
		delete(h.pausers, topic)
	}
}

func (h *Hub) pauser(topic string) (*queue.KafkaFetchPauser, error) {
	h.mu.Lock()
	defer h.mu.Unlock()

	p := h.pausers[topic]
	if p == nil {
		return nil, &intervention.Error{Kind: intervention.ErrKindNoConsumer, Detail: "no consumer session for the topic"}
	}

	return p, nil
}

func mapError(err error) error {
	switch {
	case errors.Is(err, queue.ErrKafkaFetchKeyConflict), errors.Is(err, queue.ErrKafkaFetchBusy):
		return &intervention.Error{Kind: intervention.ErrKindKeyConflict, Detail: "pause key or scope conflict"}
	case errors.Is(err, queue.ErrKafkaFetchIrreversible):
		return &intervention.Error{Kind: intervention.ErrKindIrreversible, Detail: "pause could not be reversed safely"}
	case errors.Is(err, queue.ErrKafkaFetchNotApplied), errors.Is(err, queue.ErrKafkaFetchNotResumed):
		return &intervention.Error{Kind: intervention.ErrKindNotVerified, Detail: "pause state was not verified"}
	default:
		return &intervention.Error{Kind: intervention.ErrKindInvalidSpec, Detail: "pause rejected"}
	}
}

func ownership(in queue.KafkaFetchInspection) intervention.KafkaOwnership {
	switch {
	case !in.Found:
		return intervention.KafkaAbsent
	case !in.Active:
		return intervention.KafkaRemoved
	case in.Owned:
		return intervention.KafkaOwned
	default:
		return intervention.KafkaNotOwned
	}
}

func state(p *queue.KafkaFetchPauser, key, topic string, in queue.KafkaFetchInspection) intervention.KafkaState {
	st := intervention.KafkaState{
		Topic:       topic,
		Partition:   intervention.KafkaWholeTopic,
		Found:       in.Found,
		Active:      in.Active,
		Paused:      in.Paused,
		Ownership:   ownership(in),
		TopicPaused: p.LivePaused(queue.KafkaFetchScope{Topic: topic, Partition: queue.KafkaFetchWholeTopic}),
		AppliedAt:   in.AppliedAt,
		ClearedAt:   in.ClearedAt,
	}
	if in.Found {
		st.Topic, st.Partition = in.Scope.Topic, in.Scope.Partition
	}

	return st
}

// Apply pauses exactly the requested scope, or reports it not owned.
func (h *Hub) Apply(req intervention.KafkaApplyRequest) (intervention.KafkaState, bool, error) {
	p, err := h.pauser(req.Topic)
	if err != nil {
		return intervention.KafkaState{}, false, err
	}

	created, _, err := p.Pause(req.Key, queue.KafkaFetchScope{Topic: req.Topic, Partition: req.Partition})
	if err != nil {
		return intervention.KafkaState{}, false, mapError(err)
	}

	return state(p, req.Key, req.Topic, p.Inspect(req.Key)), created, nil
}

// Inspect reports the private state, including the live pause and poll
// counters for the requested window. For a key this process never applied,
// polls are exercised but nothing is affected, and a topic that is live
// paused reports no exercised polls: recovery is not verified until the fresh
// target is not paused.
func (h *Hub) Inspect(req intervention.KafkaInspectRequest) (intervention.KafkaState, error) {
	p, err := h.pauser(req.Topic)
	if err != nil {
		return intervention.KafkaState{}, err
	}

	in := p.Inspect(req.Key)
	st := state(p, req.Key, req.Topic, in)
	if !req.From.IsZero() && req.To.After(req.From) {
		st.Exercised, st.Affected = p.Sample(req.Key, req.From, req.To)
		if !in.Found && st.TopicPaused {
			st.Exercised = 0
		}
	}

	return st, nil
}

// Remove reverses exactly the pause this process introduced for the key. An
// unknown, already removed or not-owned key makes no client call.
func (h *Hub) Remove(req intervention.KafkaRemoveRequest) (bool, error) {
	p, err := h.pauser(req.Topic)
	if err != nil {
		return false, err
	}

	removed, err := p.Resume(req.Key)
	if err != nil {
		return false, mapError(err)
	}

	return removed, nil
}
