package brainplane

import (
	"net/http"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/envelope"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/providers"
)

// SelfTelemetrySchema names ODYS's own telemetry record (odysrec/selftelemetry.go
// loads and verifies it): how ODYS itself ran, never the world, never an
// input of the Brain.
const SelfTelemetrySchema = "odys.self-telemetry.v1"

// selfTelemetryEmpty is the data state of an explicit empty record (the
// collect read no episode; odysrec.SelfTelemetryEmpty).
const selfTelemetryEmpty = "NONE"

type selfTelemetry struct {
	rec   providers.SelfTelemetry
	state string // the data state the record states (REPLAY, SYNTHETIC, LIVE, or NONE for no episode)
}

// SetSelfTelemetry attaches a verified self-telemetry record and the data
// state it states. It is only displayed.
func (s *Store) SetSelfTelemetry(t providers.SelfTelemetry, dataState string) {
	s.selfTel = &selfTelemetry{rec: t, state: dataState}
}

// serveSelfTelemetry answers in the record's own data state: REPLAY or
// SYNTHETIC as stated, a record that states LIVE as LIVE_NOT_VERIFIED (this
// server cannot verify that anything ran live), and an empty record (no
// episode was read) as UNAVAILABLE NO_EPISODES, with no values.
func (s *Store) serveSelfTelemetry(w http.ResponseWriter, _ *http.Request) {
	if s.selfTel == nil {
		envelope.Write(w, http.StatusOK, envelope.Unavailable("NOT_CONFIGURED"))
		return
	}
	if s.selfTel.state == selfTelemetryEmpty {
		envelope.Write(w, http.StatusOK, envelope.Unavailable("NO_EPISODES"))
		return
	}
	src := envelope.Source{Kind: envelope.SourceCommittedRecord, Schema: SelfTelemetrySchema, SHA256: s.selfTel.rec.FileSHA256}
	switch s.selfTel.state {
	case string(envelope.StateReplay):
		envelope.Write(w, http.StatusOK, envelope.OK(envelope.StateReplay, src, s.selfTel.rec))
	case string(envelope.StateSynthetic):
		envelope.Write(w, http.StatusOK, envelope.OK(envelope.StateSynthetic, src, s.selfTel.rec))
	default:
		envelope.Write(w, http.StatusOK, envelope.LiveObserved(src, s.selfTel.rec))
	}
}
