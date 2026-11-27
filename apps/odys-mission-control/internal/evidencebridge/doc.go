// Package evidencebridge is a Brain-safe, read-only client of the released
// ODYS Brain HTTP API (odys.brainsafe.evidence-adapter.v1).
//
// It reads, over the local HTTPS front or a loopback listener, the summary,
// topology, metrics and the first page of logs and spans of one episode, and
// accepts them only when every response carries the ODYS envelope with the
// sealed source digest the caller pinned, the Brain-safe schema, a known
// source kind and a state it maps explicitly:
//
//	REPLAY    (SEALED_ARCHIVE)   -> SCIENTIFIC_REPLAY
//	SYNTHETIC (SYNTHETIC_FIXTURE)-> SIMULATION, only when AllowSimulation is set
//	anything else                -> refused, naming the state and reason code
//
// A fourth vocabulary word, a live sandbox state, is deliberately not emitted
// here: it belongs to a separately qualified source and action policy that
// does not exist. The adapter therefore never produces it.
//
// What this package is not: it is not an exporter, not a verifier of
// releases or approvals, not a signing authority, not a producer of any
// model, incident, decision or evaluation record, and not an executor. It
// cannot open Day 9 sources, evaluator truth or files; it holds no
// credential and sends none (the Brain refuses credentials anyway); it uses
// its own transport, never the environment's proxy, follows no redirect, and
// bounds every response. It depends on the standard library only.
package evidencebridge
