package queue

import (
	"errors"
	"fmt"
	"regexp"
	"sync"
	"time"
)

// KafkaFetchPauser is the narrow provider capability over the EXISTING
// KafkaConsumeSession and its EXISTING *kgo.Client: it pauses and resumes
// fetching for one topic (or one partition of it) using only the franz-go
// PauseFetchTopics / PauseFetchPartitions / ResumeFetchTopics /
// ResumeFetchPartitions methods. It creates no client, holds no broker
// address, credential or TLS material, and never touches offsets, commits,
// seeks, topics, brokers or consumer groups. It does not export the client.
//
// A franz-go fetch pause never expires by itself, so it is reversed only by
// Resume. The pauser records exactly which pause IT introduced (owned): when
// the target was already paused before the mutation (by anything else) the
// mutation is recorded as not owned, no client call is made, and Resume
// never resumes it. Only an owned pause is ever resumed.
//
// UNVERIFIED(F-KAFKA-CONSUMER-SLOWDOWN): provider plumbing implemented but never
// executed against a real broker. Registry-disabled until post-DAY4_FINAL qualification.
type KafkaFetchPauser struct {
	client KafkaFetchClient
	now    func() time.Time

	mu            sync.Mutex
	recs          map[string]*kafkaFetchRecord
	order         []string
	entries       []time.Time
	inflight      int
	inflightSince time.Time
}

// KafkaFetchClient is the exact franz-go pause/resume surface used.
// *kgo.Client satisfies it. It is exported only so the pauser can be built
// over a test double; production code obtains a pauser from the session.
type KafkaFetchClient interface {
	PauseFetchTopics(topics ...string) []string
	PauseFetchPartitions(topicPartitions map[string][]int32) map[string][]int32
	ResumeFetchTopics(topics ...string)
	ResumeFetchPartitions(topicPartitions map[string][]int32)
}

// KafkaFetchWholeTopic is the Partition value that scopes a pause to the
// whole topic.
const KafkaFetchWholeTopic int32 = -1

// KafkaFetchScope is the stable, non-secret identity of one pause target.
type KafkaFetchScope struct {
	Topic     string
	Partition int32 // KafkaFetchWholeTopic pauses the whole topic
}

var kafkaFetchTopicPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,249}$`)

func (s KafkaFetchScope) Validate() error {
	if !kafkaFetchTopicPattern.MatchString(s.Topic) {
		return fmt.Errorf("kafka fetch pause: invalid topic")
	}
	if s.Partition < KafkaFetchWholeTopic {
		return fmt.Errorf("kafka fetch pause: invalid partition")
	}

	return nil
}

func (s KafkaFetchScope) overlaps(o KafkaFetchScope) bool {
	return s.Topic == o.Topic &&
		(s.Partition == KafkaFetchWholeTopic || o.Partition == KafkaFetchWholeTopic || s.Partition == o.Partition)
}

var (
	ErrKafkaFetchKeyConflict = errors.New("kafka fetch pause: key already used for a different pause")
	ErrKafkaFetchBusy        = errors.New("kafka fetch pause: an overlapping pause is already active")
	// ErrKafkaFetchIrreversible: the pause could not be reversed without
	// disturbing pauses this pauser does not own, so it is not applied.
	ErrKafkaFetchIrreversible = errors.New("kafka fetch pause: cannot be reversed safely")
	// ErrKafkaFetchNotResumed: a resume did not take effect on the client.
	ErrKafkaFetchNotResumed = errors.New("kafka fetch pause: resume did not take effect")
	// ErrKafkaFetchNotApplied: a pause did not take effect on the client.
	ErrKafkaFetchNotApplied = errors.New("kafka fetch pause: pause did not take effect")
)

const (
	maxKafkaFetchRecords = 64
	maxKafkaPollEntries  = 4096
)

type kafkaFetchRecord struct {
	scope     KafkaFetchScope
	owned     bool
	active    bool
	appliedAt time.Time
	clearedAt time.Time
}

// KafkaFetchInspection is what the pauser reports for one key.
type KafkaFetchInspection struct {
	Scope     KafkaFetchScope
	Found     bool // the key has been applied at some point
	Active    bool // recorded and not yet resumed
	Owned     bool // this pauser introduced the pause
	Paused    bool // the target is paused on the client right now
	AppliedAt time.Time
	ClearedAt time.Time
}

// NewKafkaFetchPauser builds a pauser over a fetch client. The consumer session
// uses it over its own client; tests use it over a fake.
func NewKafkaFetchPauser(client KafkaFetchClient, now func() time.Time) *KafkaFetchPauser {
	return newKafkaFetchPauser(client, now)
}

func newKafkaFetchPauser(client KafkaFetchClient, now func() time.Time) *KafkaFetchPauser {
	if now == nil {
		now = time.Now
	}

	return &KafkaFetchPauser{client: client, now: now, recs: map[string]*kafkaFetchRecord{}}
}

// FetchPauser returns the pause capability of this session. It wraps the
// session's own client; no other client is ever created.
func (s *KafkaConsumeSession) FetchPauser() *KafkaFetchPauser {
	if s == nil {
		return nil
	}

	return s.pauser
}

func (p *KafkaFetchPauser) pausedNow(scope KafkaFetchScope) bool {
	for _, t := range p.client.PauseFetchTopics() {
		if t == scope.Topic {
			return true
		}
	}
	if scope.Partition == KafkaFetchWholeTopic {
		return false
	}
	for _, part := range p.client.PauseFetchPartitions(nil)[scope.Topic] {
		if part == scope.Partition {
			return true
		}
	}

	return false
}

// Pause applies the pause for key at scope. The same key with the same scope
// returns the existing pause (created=false, even after it was resumed: keys
// are single-use). The same key with another scope is rejected. Overlapping
// active pauses never stack.
func (p *KafkaFetchPauser) Pause(key string, scope KafkaFetchScope) (created bool, appliedAt time.Time, err error) {
	if p == nil || p.client == nil {
		return false, time.Time{}, errors.New("kafka fetch pause: no consumer session")
	}
	if key == "" {
		return false, time.Time{}, errors.New("kafka fetch pause: key is required")
	}
	if err := scope.Validate(); err != nil {
		return false, time.Time{}, err
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	if rec, ok := p.recs[key]; ok {
		if rec.scope != scope {
			return false, time.Time{}, ErrKafkaFetchKeyConflict
		}

		return false, rec.appliedAt, nil
	}
	for _, other := range p.recs {
		if other.active && other.scope.overlaps(scope) {
			return false, time.Time{}, ErrKafkaFetchBusy
		}
	}

	owned := !p.pausedNow(scope)
	if owned && scope.Partition == KafkaFetchWholeTopic && len(p.client.PauseFetchPartitions(nil)[scope.Topic]) > 0 {
		// franz-go's ResumeFetchTopics cannot lift a topic pause while
		// individual partitions of that topic are also paused (it clears the
		// flag on a copy). Such a pause could not be reversed without
		// touching pauses this pauser does not own, so it is refused.
		return false, time.Time{}, ErrKafkaFetchIrreversible
	}
	if owned {
		if scope.Partition == KafkaFetchWholeTopic {
			p.client.PauseFetchTopics(scope.Topic)
		} else {
			p.client.PauseFetchPartitions(map[string][]int32{scope.Topic: {scope.Partition}})
		}
		// Verify the exact requested scope is paused before claiming it.
		if !p.pausedNow(scope) {
			return false, time.Time{}, ErrKafkaFetchNotApplied
		}
	}

	p.pruneLocked()
	rec := &kafkaFetchRecord{scope: scope, owned: owned, active: true, appliedAt: p.now()}
	p.recs[key] = rec
	p.order = append(p.order, key)

	return true, rec.appliedAt, nil
}

// Resume reverses exactly the pause this pauser introduced for key. An
// unknown, already resumed or not-owned key makes no client call. It reports
// whether a client pause was actually removed.
func (p *KafkaFetchPauser) Resume(key string) (removed bool, err error) {
	if p == nil || p.client == nil {
		return false, errors.New("kafka fetch pause: no consumer session")
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	rec, ok := p.recs[key]
	if !ok || !rec.active {
		return false, nil
	}

	if rec.owned {
		if rec.scope.Partition == KafkaFetchWholeTopic {
			p.client.ResumeFetchTopics(rec.scope.Topic)
		} else {
			p.client.ResumeFetchPartitions(map[string][]int32{rec.scope.Topic: {rec.scope.Partition}})
		}
		// Verify, never assume: an unresumed pause stays recorded so the
		// controller reports the recovery as failed and can retry.
		if p.pausedNow(rec.scope) {
			return false, ErrKafkaFetchNotResumed
		}
	}
	rec.active = false
	rec.clearedAt = p.now()

	return rec.owned, nil
}

// Inspect reports the recorded and the live state for key.
func (p *KafkaFetchPauser) Inspect(key string) KafkaFetchInspection {
	if p == nil || p.client == nil {
		return KafkaFetchInspection{}
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	rec, ok := p.recs[key]
	if !ok {
		return KafkaFetchInspection{}
	}

	return KafkaFetchInspection{
		Scope:     rec.scope,
		Found:     true,
		Active:    rec.active,
		Owned:     rec.owned,
		Paused:    rec.active && p.pausedNow(rec.scope),
		AppliedAt: rec.appliedAt,
		ClearedAt: rec.clearedAt,
	}
}

// LivePaused reports whether scope is paused on the client right now, by
// anything. It is a read only; it never mutates.
func (p *KafkaFetchPauser) LivePaused(scope KafkaFetchScope) bool {
	if p == nil || p.client == nil {
		return false
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	return p.pausedNow(scope)
}

// Sample counts consumer poll attempts inside the half-open window
// [from, to). exercised counts polls the consumer entered (a poll still
// blocked at the start of the window counts once); affected counts those
// entered or held while this pauser's pause for key was in place. A fully
// paused consumer stops entering polls, so a held poll is what represents it.
// Lag itself is a broker-side quantity and is observed by the later
// qualification, not here.
func (p *KafkaFetchPauser) Sample(key string, from, to time.Time) (exercised, affected int64) {
	if p == nil {
		return 0, 0
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	rec, ok := p.recs[key]
	if !ok {
		// Never applied here (for example this process replaced the one that
		// held the pause, so its pause disappeared with its client): nothing
		// is affected, and polls are still counted as exercised.
		for _, at := range p.entries {
			if !at.Before(from) && at.Before(to) {
				exercised++
			}
		}
		if p.inflight > 0 && p.inflightSince.Before(from) {
			exercised++
		}

		return exercised, 0
	}
	inPause := func(at time.Time) bool {
		return !at.Before(rec.appliedAt) && (rec.active || at.Before(rec.clearedAt))
	}

	for _, at := range p.entries {
		if at.Before(from) || !at.Before(to) {
			continue
		}
		exercised++
		if inPause(at) {
			affected++
		}
	}

	if p.inflight > 0 && p.inflightSince.Before(from) {
		// A poll entered before the window is still blocked: it is held
		// through the window, and is affected if the pause held at any
		// point of it.
		exercised++
		end := to
		if !rec.active && rec.clearedAt.Before(end) {
			end = rec.clearedAt
		}
		start := from
		if rec.appliedAt.After(start) {
			start = rec.appliedAt
		}
		if start.Before(end) {
			affected++
		}
	}

	return exercised, affected
}

func (p *KafkaFetchPauser) pruneLocked() {
	for len(p.recs) >= maxKafkaFetchRecords {
		dropped := false
		for i, k := range p.order {
			if rec := p.recs[k]; rec != nil && !rec.active {
				delete(p.recs, k)
				p.order = append(p.order[:i], p.order[i+1:]...)
				dropped = true

				break
			}
		}
		if !dropped {
			return
		}
	}
}

// NotePollEntered and NotePollReturned observe the consumer's Poll calls. They only
// count; they change nothing about fetching, committing or rebalancing.
func (p *KafkaFetchPauser) NotePollEntered() {
	if p == nil {
		return
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	at := p.now()
	if len(p.entries) >= maxKafkaPollEntries {
		p.entries = append(p.entries[:0], p.entries[len(p.entries)/2:]...)
	}
	p.entries = append(p.entries, at)
	if p.inflight == 0 {
		p.inflightSince = at
	}
	p.inflight++
}

func (p *KafkaFetchPauser) NotePollReturned() {
	if p == nil {
		return
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	if p.inflight > 0 {
		p.inflight--
	}
	if p.inflight == 0 {
		p.inflightSince = time.Time{}
	}
}
