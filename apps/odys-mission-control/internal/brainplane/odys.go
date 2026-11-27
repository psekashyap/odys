package brainplane

import (
	"net/http"
	"regexp"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/envelope"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/providers"
)

// ODYS record routes: verified records of the shared ODYS contracts and the
// sealed Factory BrainViews they cite, from the store's ODYSSource
// (internal/odysrec when a server is started with --odys-records or
// --replay-index; otherwise UNAVAILABLE NOT_CONFIGURED). Each answer
// carries the least trusted data state of its content: REPLAY, SHADOW or
// SYNTHETIC. The evaluator server mounts these routes too, behind its
// session.

// ODYSRoutes are the ODYS record routes and the contract each answers.
var ODYSRoutes = []Capability{
	{"odys/index", "odys.records.index"},
	{"odys/decisions", "odys.decision.v2"},
	{"odys/observability", "odys.model.score.v1"},
	{"odys/replays", "arena.brainview.v1"},
	{"odys/sequences", "odys.decision.sequence.v1"},
	{"odys/governance", "odys.governance.verdict.v1"},
}

var episodeRoute = regexp.MustCompile(`^(ep-[0-9a-f]{20}|d9fx-[0-9a-f]{16}(-[a-z0-9]{1,16})?|d9rc-[0-9a-f]{16}(-[a-z0-9-]{1,24})?)$`)

var decisionIDRoute = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:+-]{0,127}$`)

func (s *Store) odysSource() providers.ODYSSource {
	if s.providers.ODYS == nil {
		return providers.NoODYSRecords()
	}

	return s.providers.ODYS
}

func writeODYS(w http.ResponseWriter, a providers.ODYSAnswer) {
	if a.Absent != nil {
		envelope.Write(w, http.StatusOK, envelope.Unavailable(a.Absent.Reason))
		return
	}
	var st envelope.State
	src := envelope.Source{Kind: envelope.SourceSealedRecord, Schema: a.Contract, SHA256: a.Digest}
	switch a.State {
	case providers.DataReplay:
		st = envelope.StateReplay
	case providers.DataShadow:
		st = envelope.StateShadow
	case providers.DataSynthetic:
		st, src.Kind = envelope.StateSynthetic, envelope.SourceSyntheticFixture
	default:
		// a state this server cannot name is never served
		envelope.Write(w, http.StatusOK, envelope.Unavailable("DATA_STATE_UNSUPPORTED"))
		return
	}
	envelope.Write(w, http.StatusOK, envelope.OK(st, src, a.Data))
}

func (s *Store) registerODYS(mux *http.ServeMux) {
	answers := map[string]func(r *http.Request) providers.ODYSAnswer{
		"odys/index":         func(r *http.Request) providers.ODYSAnswer { return s.odysSource().Index(r.Context()) },
		"odys/decisions":     func(r *http.Request) providers.ODYSAnswer { return s.odysSource().Decisions(r.Context()) },
		"odys/observability": func(r *http.Request) providers.ODYSAnswer { return s.odysSource().Observability(r.Context()) },
		"odys/replays":       func(r *http.Request) providers.ODYSAnswer { return s.odysSource().Replays(r.Context()) },
		"odys/sequences":     func(r *http.Request) providers.ODYSAnswer { return s.odysSource().Sequences(r.Context()) },
		"odys/governance":    func(r *http.Request) providers.ODYSAnswer { return s.odysSource().Governance(r.Context()) },
	}
	for _, c := range ODYSRoutes {
		f := answers[c.Route]
		mux.HandleFunc("GET /api/v1/brain/"+c.Route, func(w http.ResponseWriter, r *http.Request) { writeODYS(w, f(r)) })
	}
	mux.HandleFunc("GET /api/v1/brain/odys/decisions/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if !decisionIDRoute.MatchString(id) {
			badParam(w)
			return
		}
		a, ok := s.odysSource().Decision(r.Context(), id)
		if !ok {
			envelope.WriteError(w, http.StatusNotFound, "not_found")
			return
		}
		writeODYS(w, a)
	})
	mux.HandleFunc("GET /api/v1/brain/odys/sequences/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if !decisionIDRoute.MatchString(id) {
			badParam(w)
			return
		}
		a, ok := s.odysSource().Sequence(r.Context(), id)
		if !ok {
			envelope.WriteError(w, http.StatusNotFound, "not_found")
			return
		}
		writeODYS(w, a)
	})
	mux.HandleFunc("GET /api/v1/brain/odys/replays/{episode}/world", func(w http.ResponseWriter, r *http.Request) {
		ep := r.PathValue("episode")
		if !episodeRoute.MatchString(ep) {
			badParam(w)
			return
		}
		a, ok := s.odysSource().World(r.Context(), ep)
		if !ok {
			envelope.WriteError(w, http.StatusNotFound, "not_found")
			return
		}
		writeODYS(w, a)
	})
}
