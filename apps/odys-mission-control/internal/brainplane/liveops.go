package brainplane

import (
	"errors"
	"net/http"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/envelope"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/providers"
)

// LiveOperationSchema names the operational records of governed LIVE
// decisions (odysrec/liveops.go loads and verifies them).
const LiveOperationSchema = "odys.live-operation.v1"

// LiveOperationsSource answers the current verified operational records.
// A source that re-reads them while an episode runs (the brain server's
// producer) answers ErrLiveOperationsNotYet until its first verified read.
type LiveOperationsSource interface {
	Current() (*providers.LiveOperationSet, error)
}

// ErrLiveOperationsNotYet: the records have not been produced and verified yet.
var ErrLiveOperationsNotYet = errors.New("the live operations have not been read yet")

type staticOperations struct{ set *providers.LiveOperationSet }

func (s staticOperations) Current() (*providers.LiveOperationSet, error) { return s.set, nil }

// SetLiveOperations attaches the verified operational records to the
// Brain-safe routes. They are only displayed: no route here accepts a write.
func (s *Store) SetLiveOperations(l *providers.LiveOperationSet) {
	if l == nil {
		s.liveOps = nil
		return
	}
	s.liveOps = staticOperations{l}
}

// SetLiveOperationsSource attaches a source that is read on every request.
func (s *Store) SetLiveOperationsSource(src LiveOperationsSource) { s.liveOps = src }

func (s *Store) serveLiveOperations(w http.ResponseWriter, _ *http.Request) {
	if s.liveOps == nil {
		envelope.Write(w, http.StatusOK, envelope.Unavailable("NOT_CONFIGURED"))
		return
	}
	set, err := s.liveOps.Current()
	switch {
	case errors.Is(err, ErrLiveOperationsNotYet):
		envelope.Write(w, http.StatusOK, envelope.Unavailable("LIVE_OPERATIONS_NOT_READ_YET"))
		return
	case err != nil || set == nil:
		envelope.Write(w, http.StatusOK, envelope.Unavailable("LIVE_OPERATIONS_UNREADABLE"))
		return
	}
	envelope.Write(w, http.StatusOK, envelope.LiveOperated(envelope.Source{Kind: envelope.SourceCommittedRecord, Schema: LiveOperationSchema}, *set))
}
