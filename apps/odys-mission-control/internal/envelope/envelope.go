// Package envelope is the single response envelope of the ODYS API
// (odys.api.v1). Every route answers with exactly one data state, so a panel
// can never show values without declaring where they came from.
package envelope

import (
	"bytes"
	"encoding/json"
	"net/http"
)

// APIVersion identifies the envelope and the route tree.
const APIVersion = "odys.api.v1"

// State is the data state of one response. LIVE is served only by the
// verified live producers of this host (brainplane/approvals.go: the
// connector's hash-chained journal and the approval records, read when the
// request arrives; brainplane/approvaldecisions.go serves a recorded decision
// only as read back through that loader); TestLiveStateOnlyFromLiveProducers pins that no other
// code can name it.
type State string

const (
	StateReplay    State = "REPLAY"
	StateSynthetic State = "SYNTHETIC"
	// StateShadow is a SHADOW model output: computed by a frozen scoring
	// stream that never drives an action, over inputs whose own state the
	// response names.
	StateShadow State = "SHADOW"
	// StateLive is a value this server read, at request time, from a
	// producer running on this host and verified itself (Live).
	StateLive            State = "LIVE"
	StateLiveNotVerified State = "LIVE_NOT_VERIFIED"
	StateUnavailable     State = "UNAVAILABLE"
	StateNotImplemented  State = "NOT_IMPLEMENTED"
)

// States is the closed set a response may carry.
var States = []State{StateReplay, StateSynthetic, StateShadow, StateLive, StateLiveNotVerified, StateUnavailable, StateNotImplemented}

// SourceKind says what kind of artifact backs a response.
type SourceKind string

const (
	SourceSealedArchive    SourceKind = "SEALED_ARCHIVE"
	SourceCommittedRecord  SourceKind = "COMMITTED_RECORD"
	SourceSyntheticFixture SourceKind = "SYNTHETIC_FIXTURE"
	SourceDerived          SourceKind = "DERIVED"
	// SourceSealedRecord: ODYS contract records whose content seals were
	// re-derived and matched (a single record's seal, or a set digest).
	SourceSealedRecord SourceKind = "SEALED_RECORD"
	// SourceLiveJournal: the live state of a producer on this host, read at
	// request time and verified (a hash-chained journal, write-once records
	// bound to their requests).
	SourceLiveJournal SourceKind = "LIVE_JOURNAL"
	SourceNone        SourceKind = "NONE"
)

// Source binds a response to the exact bytes it was computed from.
type Source struct {
	Kind   SourceKind `json:"kind"`
	Schema string     `json:"schema,omitempty"`
	SHA256 string     `json:"sha256,omitempty"`
	// Derivation names the computation for DERIVED values (for example
	// "rate(http_requests_total) over the 15 s capture step").
	Derivation string `json:"derivation,omitempty"`
}

// Envelope is the wire shape of every /api/v1 response.
type Envelope struct {
	APIVersion  string `json:"api_version"`
	State       State  `json:"state"`
	ReasonCode  string `json:"reason_code,omitempty"`
	ContractRef string `json:"contract_ref,omitempty"`
	Source      Source `json:"source"`
	Data        any    `json:"data"`
}

// OK builds a data-bearing envelope. state must be REPLAY, SYNTHETIC or
// SHADOW.
func OK(state State, src Source, data any) Envelope {
	if state != StateReplay && state != StateSynthetic && state != StateShadow {
		panic("envelope: OK requires REPLAY, SYNTHETIC or SHADOW")
	}

	return Envelope{APIVersion: APIVersion, State: state, Source: src, Data: data}
}

// Unavailable builds a value-free envelope for a source that does not exist
// or is not provisioned.
func Unavailable(reason string) Envelope {
	return Envelope{APIVersion: APIVersion, State: StateUnavailable, ReasonCode: reason, Source: Source{Kind: SourceNone}}
}

// NotImplemented builds a value-free envelope for a capability whose
// producer does not exist yet; contract names its schema.
func NotImplemented(contract string) Envelope {
	return Envelope{APIVersion: APIVersion, State: StateNotImplemented, ContractRef: contract, Source: Source{Kind: SourceNone}}
}

// LiveNotVerified builds a value-free envelope for a producer that is
// documented or deployed but has no legitimate current live-status check.
// LiveObserved is a data-bearing LIVE_NOT_VERIFIED answer: records that
// state they were made live (odys-live-v1 live observations), which this
// server cannot verify. It is never LIVE.
func LiveObserved(src Source, data any) Envelope {
	return Envelope{APIVersion: APIVersion, State: StateLiveNotVerified, ReasonCode: "LIVE_AS_STATED_BY_THE_RECORDS", Source: src, Data: data}
}

// LiveOperated is the data-bearing LIVE_NOT_VERIFIED answer of the
// operational records of governed LIVE decisions (odys.live-operation.v1):
// what the governance state that made them states ran and was measured,
// which this server cannot verify. It is never LIVE and never evaluator truth.
func LiveOperated(src Source, data any) Envelope {
	return Envelope{APIVersion: APIVersion, State: StateLiveNotVerified, ReasonCode: "LIVE_OPERATION_AS_STATED_BY_THE_RECORDS", Source: src, Data: data}
}

// Live is the data-bearing LIVE answer: values read when the request
// arrived from a producer running on this host whose integrity this server
// checked itself (the connector journal's hash chain, an approval record's
// binding to its request). Only the live producers may call it (pinned by
// TestLiveStateOnlyFromLiveProducers); src names what was verified.
func Live(src Source, data any) Envelope {
	if data == nil {
		panic("envelope: Live requires data")
	}

	return Envelope{APIVersion: APIVersion, State: StateLive, Source: src, Data: data}
}

func LiveNotVerified(reason string) Envelope {
	return Envelope{APIVersion: APIVersion, State: StateLiveNotVerified, ReasonCode: reason, Source: Source{Kind: SourceNone}}
}

// MaxResponseBytes bounds every envelope; a larger answer is replaced by
// UNAVAILABLE with reason RESOURCE_LIMIT (the client narrows its request).
var MaxResponseBytes = 32 << 20

// ReasonResourceLimit is the reason code of a refused oversized answer.
const ReasonResourceLimit = "RESOURCE_LIMIT"

// Write serializes e with HTML escaping off and the given status.
func Write(w http.ResponseWriter, status int, e Envelope) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(e); err != nil {
		http.Error(w, `{"error":"encode"}`, http.StatusInternalServerError)
		return
	}
	if buf.Len() > MaxResponseBytes {
		buf.Reset()
		e = Unavailable(ReasonResourceLimit)
		_ = enc.Encode(e)
		status = http.StatusOK
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-ODYS-State", string(e.State))
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

// Error is the constant-shape error body. It never echoes request input.
type Error struct {
	APIVersion string `json:"api_version"`
	Error      string `json:"error"`
}

// WriteError writes a constant error body for code.
func WriteError(w http.ResponseWriter, status int, code string) {
	if c := refusals.Load(); c != nil {
		c.Note(code)
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(Error{APIVersion: APIVersion, Error: code})
}
