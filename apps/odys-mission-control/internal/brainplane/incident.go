package brainplane

import (
	"net/http"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/envelope"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/providers"
)

// IncidentReportSchema names the incident reports of sealed decisions
// (odysrec/incident.go loads and verifies them).
const IncidentReportSchema = "odys.incident-report.v1"

// SetIncidentReports attaches the verified incident reports (--incident-reports).
// They are only displayed: no route here accepts a write. Brain server only:
// the evaluator server does not mount this route.
func (s *Store) SetIncidentReports(r *providers.IncidentReports) { s.incident = r }

// serveIncidentReport answers the incident report of one verified decision,
// in that decision's data state, only when the report was written from that
// decision (its decision_sha256 is the served decision's seal).
func (s *Store) serveIncidentReport(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !decisionIDRoute.MatchString(id) {
		badParam(w)
		return
	}
	if s.incident == nil {
		envelope.Write(w, http.StatusOK, envelope.Unavailable("NOT_CONFIGURED"))
		return
	}
	d, ok := s.odysSource().Decision(r.Context(), id)
	if !ok {
		envelope.WriteError(w, http.StatusNotFound, "not_found")
		return
	}
	if d.Absent != nil {
		writeODYS(w, d)
		return
	}
	rep, ok := s.incident.Reports[id]
	if !ok {
		envelope.Write(w, http.StatusOK, envelope.Unavailable("NO_INCIDENT_REPORT"))
		return
	}
	if rep.DecisionSHA256 != d.Digest {
		envelope.Write(w, http.StatusOK, envelope.Unavailable("REPORT_NOT_BOUND_TO_DECISION"))
		return
	}
	writeODYS(w, providers.ODYSAnswer{State: d.State, Contract: IncidentReportSchema, Digest: rep.ContentSHA256, Data: rep})
}
