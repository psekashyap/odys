package brainplane

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/providers"
)

func TestLiveOperationsServedAsLiveNotVerifiedAndReadOnly(t *testing.T) {
	s := &Store{}
	mux := http.NewServeMux()
	s.Register(mux)
	get := func(method string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(method, "/api/v1/brain/odys/live-operations", nil))
		return rec
	}
	if b := get("GET").Body.String(); !strings.Contains(b, `"state":"UNAVAILABLE"`) || !strings.Contains(b, "NOT_CONFIGURED") {
		t.Fatalf("unconfigured: %s", b)
	}
	ok := true
	s.SetLiveOperations(&providers.LiveOperationSet{Statement: "s", Operations: []providers.LiveOperation{{Seq: 1, OperationRef: "dec-1",
		Execution: providers.LiveOpExecution{State: "ANSWERED", Executed: &ok}}}, Refusals: []providers.LiveOpRefusal{}})
	rec := get("GET")
	var env struct {
		State      string `json:"state"`
		ReasonCode string `json:"reason_code"`
		Source     struct {
			Kind   string `json:"kind"`
			Schema string `json:"schema"`
		} `json:"source"`
		Data providers.LiveOperationSet `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil || env.State != "LIVE_NOT_VERIFIED" ||
		env.ReasonCode != "LIVE_OPERATION_AS_STATED_BY_THE_RECORDS" || env.Source.Schema != "odys.live-operation.v1" ||
		len(env.Data.Operations) != 1 {
		t.Fatalf("served %s", rec.Body.String())
	}
	for _, st := range liveStates(t, rec.Body.Bytes()) {
		if st == "LIVE" {
			t.Fatalf("a LIVE state was served: %s", rec.Body.String())
		}
	}
	for _, m := range []string{"POST", "PUT", "DELETE", "PATCH"} {
		if c := get(m).Code; c != http.StatusMethodNotAllowed && c != http.StatusNotFound {
			t.Fatalf("%s answered %d: the operations route is read-only", m, c)
		}
	}
}
