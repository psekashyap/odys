package intervention

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// KAFKA_FETCH_PAUSE is NOT a runtime intervention. It shares only the private
// loopback control TRANSPORT (listener, client, subcommand). It has no
// registry record, no deadline and no TTL: a Kafka fetch pause never expires
// on its own, so its lifecycle (durable intent and recovery deadline) belongs
// to the external controller's control-state store, and the in-process
// ownership state lives with the consumer's own client.
//
// The surface is exactly three actions (apply, inspect, remove) under
// /v1/kafka/. There is no method dispatch and nothing that names a kgo call.
// Responses are private: they never reach logs, metrics or traces.

// KafkaOwnership is who introduced the pause for a key.
type KafkaOwnership string

const (
	// KafkaOwned: this process introduced the pause; remove resumes it.
	KafkaOwned KafkaOwnership = "OWNED"
	// KafkaNotOwned: the target was already paused independently; remove
	// never resumes it.
	KafkaNotOwned KafkaOwnership = "NOT_OWNED"
	// KafkaRemoved: applied once, since removed.
	KafkaRemoved KafkaOwnership = "REMOVED"
	// KafkaAbsent: this process has never applied the key (for example it
	// replaced the process that did, and the pause disappeared with that
	// process's client).
	KafkaAbsent KafkaOwnership = "ABSENT"
)

// Kafka control error kinds (in addition to the shared kinds).
const (
	ErrKindNoConsumer   ErrorKind = "NO_CONSUMER_SESSION"
	ErrKindIrreversible ErrorKind = "PAUSE_IRREVERSIBLE"
	ErrKindNotVerified  ErrorKind = "PAUSE_NOT_VERIFIED"
)

var (
	ErrNoConsumer   = &Error{Kind: ErrKindNoConsumer}
	ErrIrreversible = &Error{Kind: ErrKindIrreversible}
	ErrNotVerified  = &Error{Kind: ErrKindNotVerified}
)

// KafkaWholeTopic is the partition value that scopes a pause to the topic.
const KafkaWholeTopic int32 = -1

const maxKafkaPartition = 1 << 20

var kafkaTopicPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,249}$`)

// KafkaApplyRequest asks for one exact pause scope.
type KafkaApplyRequest struct {
	Key       string `json:"key"`
	Topic     string `json:"topic"`
	Partition int32  `json:"partition"`
}

// KafkaInspectRequest reads the private state for a key. From/To optionally
// bound the poll counters.
type KafkaInspectRequest struct {
	Key   string    `json:"key"`
	Topic string    `json:"topic"`
	From  time.Time `json:"from"`
	To    time.Time `json:"to"`
}

// KafkaRemoveRequest reverses the pause this process introduced for key.
type KafkaRemoveRequest struct {
	Key   string `json:"key"`
	Topic string `json:"topic"`
}

// KafkaState is the compact private state reported for a key.
type KafkaState struct {
	Topic     string         `json:"topic"`
	Partition int32          `json:"partition"`
	Found     bool           `json:"found"`
	Active    bool           `json:"active"`
	Paused    bool           `json:"paused"`
	Ownership KafkaOwnership `json:"ownership"`
	// TopicPaused is the live whole-topic pause state, whoever paused it.
	TopicPaused bool      `json:"topic_paused"`
	AppliedAt   time.Time `json:"applied_at,omitempty"`
	ClearedAt   time.Time `json:"cleared_at,omitempty"`
	Exercised   int64     `json:"exercised"`
	Affected    int64     `json:"affected"`
}

// KafkaResponse is the private response of the Kafka control actions.
type KafkaResponse struct {
	Created *bool       `json:"created,omitempty"`
	Removed *bool       `json:"removed,omitempty"`
	State   *KafkaState `json:"state,omitempty"`
	Error   *Error      `json:"error,omitempty"`
}

// KafkaFetchControl is what the consumer process supplies. Implementations
// return *Error values for every rejection.
type KafkaFetchControl interface {
	Apply(KafkaApplyRequest) (state KafkaState, created bool, err error)
	Inspect(KafkaInspectRequest) (KafkaState, error)
	Remove(KafkaRemoveRequest) (removed bool, err error)
}

func validKafkaKey(key string) error {
	if !keyPattern.MatchString(key) {
		return fail(ErrKindInvalidSpec, "invalid key")
	}
	lower := strings.ToLower(key)
	for _, m := range secretMarkers {
		if strings.Contains(lower, m) {
			return fail(ErrKindInvalidSpec, "key contains a secret marker")
		}
	}

	return nil
}

func validKafkaTopic(topic string) error {
	if !kafkaTopicPattern.MatchString(topic) {
		return fail(ErrKindInvalidSpec, "invalid topic")
	}

	return nil
}

func (r KafkaApplyRequest) Validate() error {
	if err := validKafkaKey(r.Key); err != nil {
		return err
	}
	if err := validKafkaTopic(r.Topic); err != nil {
		return err
	}
	if r.Partition < KafkaWholeTopic || r.Partition > maxKafkaPartition {
		return fail(ErrKindInvalidSpec, "invalid partition")
	}

	return nil
}

func (r KafkaInspectRequest) Validate() error {
	if err := validKafkaKey(r.Key); err != nil {
		return err
	}

	return validKafkaTopic(r.Topic)
}

func (r KafkaRemoveRequest) Validate() error {
	if err := validKafkaKey(r.Key); err != nil {
		return err
	}

	return validKafkaTopic(r.Topic)
}

// HandlerWithKafka serves the runtime intervention protocol and, when kf is
// non-nil, the three Kafka fetch pause actions on the same loopback control
// transport. With kf nil the Kafka routes do not exist.
func HandlerWithKafka(reg *Registry, kf KafkaFetchControl) http.Handler {
	base := Handler(reg)
	if kf == nil {
		return base
	}

	mux := http.NewServeMux()
	mux.Handle("/", base)
	for _, action := range []string{ActionApply, ActionInspect, ActionRemove} {
		action := action
		mux.HandleFunc("/v1/kafka/"+action, func(w http.ResponseWriter, r *http.Request) {
			serveKafka(kf, action, w, r)
		})
	}

	return mux
}

func serveKafka(kf KafkaFetchControl, action string, w http.ResponseWriter, r *http.Request) {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if ip := net.ParseIP(host); err != nil || ip == nil || !ip.IsLoopback() {
		kreply(w, http.StatusForbidden, KafkaResponse{Error: &Error{Kind: ErrKindMalformed, Detail: "loopback only"}})

		return
	}
	if r.Method != http.MethodPost {
		kreply(w, http.StatusMethodNotAllowed, KafkaResponse{Error: &Error{Kind: ErrKindMalformed, Detail: "POST only"}})

		return
	}

	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	dec.DisallowUnknownFields()

	var (
		apply   KafkaApplyRequest
		inspect KafkaInspectRequest
		remove  KafkaRemoveRequest
		derr    error
		verr    error
	)
	switch action {
	case ActionApply:
		if derr = dec.Decode(&apply); derr == nil {
			verr = apply.Validate()
		}
	case ActionInspect:
		if derr = dec.Decode(&inspect); derr == nil {
			verr = inspect.Validate()
		}
	case ActionRemove:
		if derr = dec.Decode(&remove); derr == nil {
			verr = remove.Validate()
		}
	}
	// Fail closed: nothing is done until the whole body has been read and
	// found to be exactly one well-formed request.
	if derr != nil || dec.More() {
		kreply(w, http.StatusBadRequest, KafkaResponse{Error: &Error{Kind: ErrKindMalformed, Detail: "request body is not valid"}})

		return
	}
	if verr != nil {
		kfail(w, verr)

		return
	}

	switch action {
	case ActionApply:
		st, created, err := kf.Apply(apply)
		if err != nil {
			kfail(w, err)

			return
		}
		kreply(w, http.StatusOK, KafkaResponse{Created: &created, State: &st})
	case ActionInspect:
		st, err := kf.Inspect(inspect)
		if err != nil {
			kfail(w, err)

			return
		}
		kreply(w, http.StatusOK, KafkaResponse{State: &st})
	case ActionRemove:
		removed, err := kf.Remove(remove)
		if err != nil {
			kfail(w, err)

			return
		}
		kreply(w, http.StatusOK, KafkaResponse{Removed: &removed})
	}
}

func kfail(w http.ResponseWriter, err error) {
	var ie *Error
	if !errors.As(err, &ie) {
		ie = &Error{Kind: ErrKindMalformed, Detail: "request rejected"}
	}
	kreply(w, http.StatusBadRequest, KafkaResponse{Error: ie})
}

func kreply(w http.ResponseWriter, status int, resp KafkaResponse) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(resp)
}
