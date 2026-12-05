package brainplane

import (
	"net/http"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/envelope"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/providers"
)

// LiveOperationSchema names the operational records of governed LIVE
// decisions (odysrec/liveops.go loads and verifies them).
const LiveOperationSchema = "odys.live-operation.v1"

// SetLiveOperations attaches the verified operational records to the
// Brain-safe routes. They are only displayed: no route here accepts a write.
func (s *Store) SetLiveOperations(l *providers.LiveOperationSet) { s.liveOps = l }

func (s *Store) serveLiveOperations(w http.ResponseWriter, _ *http.Request) {
	if s.liveOps == nil {
		envelope.Write(w, http.StatusOK, envelope.Unavailable("NOT_CONFIGURED"))
		return
	}
	envelope.Write(w, http.StatusOK, envelope.LiveOperated(envelope.Source{Kind: envelope.SourceCommittedRecord, Schema: LiveOperationSchema}, *s.liveOps))
}
