package kafkapause

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/intervention"
	"github.com/psekashyap/odys/arena/internal/queue"
)

type tclock struct{ t time.Time }

func (c *tclock) now() time.Time { return c.t }

type rig struct {
	hub    *Hub
	pauser *queue.KafkaFetchPauser
	spy    *queue.FakeKafkaFetchClient
	clk    *tclock
}

func newRig() *rig {
	spy := queue.NewFakeKafkaFetchClient()
	clk := &tclock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	p := queue.NewKafkaFetchPauser(spy, clk.now)
	h := NewHub()
	h.Register("orders", p)

	return &rig{hub: h, pauser: p, spy: spy, clk: clk}
}

func apply(key, topic string, part int32) intervention.KafkaApplyRequest {
	return intervention.KafkaApplyRequest{Key: key, Topic: topic, Partition: part}
}

func kind(err error) intervention.ErrorKind {
	var ie *intervention.Error
	if errors.As(err, &ie) {
		return ie.Kind
	}

	return ""
}

// 1: duplicate apply = one owned mutation.
func TestDuplicateApplyIsOneOwnedMutation(t *testing.T) {
	r := newRig()
	st, created, err := r.hub.Apply(apply("k1", "orders", -1))
	if err != nil || !created || st.Ownership != intervention.KafkaOwned || !st.Paused || !st.Active {
		t.Fatalf("apply: %v %v %+v", created, err, st)
	}
	st2, created2, err := r.hub.Apply(apply("k1", "orders", -1))
	if err != nil || created2 || st2.Ownership != intervention.KafkaOwned {
		t.Fatalf("duplicate apply: %v %v %+v", created2, err, st2)
	}
	if n := r.spy.Count("PauseFetchTopics"); n != 1 {
		t.Fatalf("PauseFetchTopics called %d times", n)
	}
}

// 2, 3: same key with a different scope is rejected without mutation.
func TestSameKeyDifferentScopeRejected(t *testing.T) {
	r := newRig()
	r.hub.Register("events", r.pauser) // a second topic served by the same client
	if _, _, err := r.hub.Apply(apply("k1", "orders", -1)); err != nil {
		t.Fatal(err)
	}
	before := r.spy.Mutations()

	if _, _, err := r.hub.Apply(apply("k1", "events", -1)); kind(err) != intervention.ErrKindKeyConflict {
		t.Fatalf("different topic scope: %v", err)
	}
	if _, _, err := r.hub.Apply(apply("k1", "orders", 2)); kind(err) != intervention.ErrKindKeyConflict {
		t.Fatalf("different partition scope: %v", err)
	}
	if r.spy.Mutations() != before || r.spy.TopicPaused("events") || r.spy.PartitionPaused("orders", 2) {
		t.Fatal("a rejected apply mutated the client")
	}
}

// 4, 5: a pre-existing pause is NOT_OWNED: no Pause call, no Resume call.
func TestPreexistingPausesAreNotOwnedAndNeverResumed(t *testing.T) {
	for _, part := range []int32{-1, 3} {
		r := newRig()
		if part == -1 {
			r.spy.PauseFetchTopics("orders")
		} else {
			r.spy.PauseFetchPartitions(map[string][]int32{"orders": {3}})
		}
		before := r.spy.Mutations()

		st, created, err := r.hub.Apply(apply("k1", "orders", part))
		if err != nil || !created || st.Ownership != intervention.KafkaNotOwned || !st.Paused {
			t.Fatalf("part %d: %v %v %+v", part, created, err, st)
		}
		if r.spy.Mutations() != before {
			t.Fatalf("part %d: PauseFetch* was called for an already paused target", part)
		}
		if removed, err := r.hub.Remove(intervention.KafkaRemoveRequest{Key: "k1", Topic: "orders"}); err != nil || removed {
			t.Fatalf("part %d: remove: %v %v", part, removed, err)
		}
		if r.spy.Mutations() != before || r.spy.Count("ResumeFetchTopics")+r.spy.Count("ResumeFetchPartitions") != 0 {
			t.Fatalf("part %d: recovery resumed a pause it did not introduce", part)
		}
		if part == -1 && !r.spy.TopicPaused("orders") || part != -1 && !r.spy.PartitionPaused("orders", 3) {
			t.Fatalf("part %d: pre-existing pause lost", part)
		}
	}
}

// 6, 7, 8: partition-scoped apply pauses only that partition; recovery
// resumes only it; unrelated pauses stay.
func TestPartitionScopedApplyAndRecovery(t *testing.T) {
	r := newRig()
	r.spy.PauseFetchPartitions(map[string][]int32{"orders": {9}})
	r.spy.PauseFetchTopics("audit")

	st, _, err := r.hub.Apply(apply("k1", "orders", 4))
	if err != nil || st.Ownership != intervention.KafkaOwned || st.Partition != 4 {
		t.Fatalf("%v %+v", err, st)
	}
	if !r.spy.PartitionPaused("orders", 4) || r.spy.TopicPaused("orders") || r.spy.PartitionPaused("orders", 5) {
		t.Fatal("apply broadened the requested partition scope")
	}
	if r.spy.Count("PauseFetchTopics") != 1 { // only the fixture's own audit pause
		t.Fatal("a partition apply issued a topic pause")
	}

	if removed, err := r.hub.Remove(intervention.KafkaRemoveRequest{Key: "k1", Topic: "orders"}); err != nil || !removed {
		t.Fatalf("remove: %v %v", removed, err)
	}
	if r.spy.PartitionPaused("orders", 4) {
		t.Fatal("owned partition not resumed")
	}
	if !r.spy.PartitionPaused("orders", 9) || !r.spy.TopicPaused("audit") {
		t.Fatal("unrelated pauses were resumed")
	}
	if r.spy.Count("ResumeFetchTopics") != 0 {
		t.Fatal("a partition recovery issued a topic resume")
	}
}

// 9: a whole-topic pause never overrides an unsafe pre-existing partition state.
func TestWholeTopicRefusedNextToPartitionPause(t *testing.T) {
	r := newRig()
	r.spy.Quirk = true
	r.spy.PauseFetchPartitions(map[string][]int32{"orders": {9}})
	before := r.spy.Mutations()

	if _, _, err := r.hub.Apply(apply("k1", "orders", -1)); kind(err) != intervention.ErrKindIrreversible {
		t.Fatalf("got %v", err)
	}
	if r.spy.Mutations() != before || r.spy.TopicPaused("orders") {
		t.Fatal("an irreversible pause was applied")
	}
}

// 10: duplicate remove is safe; unknown key is a no-op.
func TestDuplicateRemoveIsSafe(t *testing.T) {
	r := newRig()
	if _, _, err := r.hub.Apply(apply("k1", "orders", -1)); err != nil {
		t.Fatal(err)
	}
	rm := intervention.KafkaRemoveRequest{Key: "k1", Topic: "orders"}
	if removed, err := r.hub.Remove(rm); err != nil || !removed {
		t.Fatal(removed, err)
	}
	if removed, err := r.hub.Remove(rm); err != nil || removed {
		t.Fatalf("duplicate remove: %v %v", removed, err)
	}
	if removed, err := r.hub.Remove(intervention.KafkaRemoveRequest{Key: "never", Topic: "orders"}); err != nil || removed {
		t.Fatalf("unknown key: %v %v", removed, err)
	}
	if n := r.spy.Count("ResumeFetchTopics"); n != 1 {
		t.Fatalf("ResumeFetchTopics called %d times", n)
	}
	st, err := r.hub.Inspect(intervention.KafkaInspectRequest{Key: "k1", Topic: "orders"})
	if err != nil || st.Ownership != intervention.KafkaRemoved || st.Paused || st.Active {
		t.Fatalf("%v %+v", err, st)
	}
}

// 11: a resume that fails verification keeps recovery pending and retryable,
// and is never reported as recovered.
func TestResumeVerificationFailureKeepsRecoveryPending(t *testing.T) {
	r := newRig()
	if _, _, err := r.hub.Apply(apply("k1", "orders", -1)); err != nil {
		t.Fatal(err)
	}
	r.spy.Stuck = true
	rm := intervention.KafkaRemoveRequest{Key: "k1", Topic: "orders"}
	if removed, err := r.hub.Remove(rm); kind(err) != intervention.ErrKindNotVerified || removed {
		t.Fatalf("got %v %v", removed, err)
	}
	st, _ := r.hub.Inspect(intervention.KafkaInspectRequest{Key: "k1", Topic: "orders"})
	if !st.Active || !st.Paused || st.Ownership != intervention.KafkaOwned {
		t.Fatalf("ownership dropped before verification: %+v", st)
	}
	r.spy.Stuck = false
	if removed, err := r.hub.Remove(rm); err != nil || !removed {
		t.Fatalf("retry: %v %v", removed, err)
	}
}

func TestNoConsumerSessionFailsClosed(t *testing.T) {
	r := newRig()
	if _, _, err := r.hub.Apply(apply("k1", "unknown-topic", -1)); kind(err) != intervention.ErrKindNoConsumer {
		t.Fatalf("got %v", err)
	}
	r.hub.Unregister("orders", r.pauser)
	if _, err := r.hub.Inspect(intervention.KafkaInspectRequest{Key: "k1", Topic: "orders"}); kind(err) != intervention.ErrKindNoConsumer {
		t.Fatalf("got %v", err)
	}
	// A replaced session never unregisters its successor.
	r.hub.Register("orders", r.pauser)
	other := queue.NewKafkaFetchPauser(queue.NewFakeKafkaFetchClient(), r.clk.now)
	r.hub.Register("orders", other)
	r.hub.Unregister("orders", r.pauser)
	if _, err := r.hub.Inspect(intervention.KafkaInspectRequest{Key: "k1", Topic: "orders"}); err != nil {
		t.Fatalf("successor was unregistered: %v", err)
	}
}

// A key never applied on this process reports ABSENT, counts polls as
// exercised, and a live topic pause blocks recovery verification.
func TestAbsentKeyStateAndSampling(t *testing.T) {
	r := newRig()
	start := r.clk.t
	r.clk.t = start.Add(time.Second)
	r.pauser.NotePollEntered()
	r.pauser.NotePollReturned()

	req := intervention.KafkaInspectRequest{Key: "gone", Topic: "orders", From: start, To: start.Add(time.Minute)}
	st, err := r.hub.Inspect(req)
	if err != nil || st.Found || st.Ownership != intervention.KafkaAbsent || st.Exercised != 1 || st.Affected != 0 {
		t.Fatalf("%v %+v", err, st)
	}
	r.spy.PauseFetchTopics("orders") // someone else pauses the fresh client
	st, _ = r.hub.Inspect(req)
	if !st.TopicPaused || st.Exercised != 0 {
		t.Fatalf("a paused target must not verify recovery: %+v", st)
	}
}

// ---- control protocol over the real HTTP handler ----

func serve(t *testing.T, r *rig) *intervention.Client {
	t.Helper()

	srv := httptest.NewServer(intervention.HandlerWithKafka(intervention.NewRegistry(r.clk.now), r.hub))
	t.Cleanup(srv.Close)

	return &intervention.Client{Addr: srv.Listener.Addr().String(), HTTP: srv.Client()}
}

func post(t *testing.T, c *intervention.Client, action, body string) (intervention.KafkaResponse, error) {
	t.Helper()

	return c.DoKafka(context.Background(), action, []byte(body))
}

func TestControlProtocolApplyInspectRemove(t *testing.T) {
	r := newRig()
	c := serve(t, r)

	resp, err := post(t, c, "apply", `{"key":"ep1/f","topic":"orders","partition":-1}`)
	if err != nil || resp.Created == nil || !*resp.Created || resp.State == nil || resp.State.Ownership != intervention.KafkaOwned {
		t.Fatalf("apply: %v %+v", err, resp)
	}
	resp, err = post(t, c, "inspect", `{"key":"ep1/f","topic":"orders"}`)
	if err != nil || resp.State == nil || !resp.State.Paused || resp.State.Ownership != intervention.KafkaOwned {
		t.Fatalf("inspect: %v %+v", err, resp)
	}
	resp, err = post(t, c, "remove", `{"key":"ep1/f","topic":"orders"}`)
	if err != nil || resp.Removed == nil || !*resp.Removed {
		t.Fatalf("remove: %v %+v", err, resp)
	}
	resp, err = post(t, c, "remove", `{"key":"ep1/f","topic":"orders"}`)
	if err != nil || resp.Removed == nil || *resp.Removed {
		t.Fatalf("duplicate remove: %v %+v", err, resp)
	}
}

func TestControlProtocolRejections(t *testing.T) {
	r := newRig()
	c := serve(t, r)

	bad := []struct{ name, action, body string }{
		{"malformed json", "apply", `{"key":`},
		{"trailing content", "apply", `{"key":"k","topic":"orders","partition":-1}{}`},
		{"missing key", "apply", `{"topic":"orders","partition":-1}`},
		{"empty key", "apply", `{"key":"","topic":"orders","partition":-1}`},
		{"secret-marker key", "apply", `{"key":"my-password","topic":"orders","partition":-1}`},
		{"invalid topic", "apply", `{"key":"k","topic":"a b","partition":-1}`},
		{"address as topic", "apply", `{"key":"k","topic":"broker:9092","partition":-1}`},
		{"empty topic", "apply", `{"key":"k","topic":"","partition":-1}`},
		{"partition below -1", "apply", `{"key":"k","topic":"orders","partition":-2}`},
		{"partition too large", "apply", `{"key":"k","topic":"orders","partition":99999999}`},
		{"unknown secret field", "apply", `{"key":"k","topic":"orders","partition":-1,"password":"x"}`},
		{"unknown sasl field", "apply", `{"key":"k","topic":"orders","partition":-1,"sasl_user":"x"}`},
		{"unknown broker field", "apply", `{"key":"k","topic":"orders","partition":-1,"brokers":"b:9092"}`},
		{"inspect missing key", "inspect", `{"topic":"orders"}`},
		{"remove missing topic", "remove", `{"key":"k"}`},
	}
	for _, tc := range bad {
		if _, err := post(t, c, tc.action, tc.body); err == nil {
			t.Errorf("%s accepted", tc.name)
		}
	}
	if r.spy.Mutations() != 0 {
		t.Fatalf("a rejected request mutated the client: %v", r.spy.Calls())
	}

	// Unsupported sub-operations: rejected by the client, and there is no
	// route for them on the server.
	if _, err := post(t, c, "pause", `{}`); kind(err) != intervention.ErrKindUnsupported {
		t.Fatalf("unsupported action: %v", err)
	}
	srv := httptest.NewServer(intervention.HandlerWithKafka(intervention.NewRegistry(nil), r.hub))
	defer srv.Close()
	for _, path := range []string{"/v1/kafka/pause", "/v1/kafka/resume", "/v1/kafka/PauseFetchTopics", "/v1/kafka/"} {
		res, err := http.Post(srv.URL+path, "application/json", strings.NewReader(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusNotFound {
			t.Errorf("%s status %d, want 404", path, res.StatusCode)
		}
	}
	// GET is refused.
	res, err := http.Get(srv.URL + "/v1/kafka/apply")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("GET status %d", res.StatusCode)
	}

	// Same key, different scope over the wire.
	r.hub.Register("events", r.pauser)
	if _, err := post(t, c, "apply", `{"key":"k9","topic":"orders","partition":-1}`); err != nil {
		t.Fatal(err)
	}
	if _, err := post(t, c, "apply", `{"key":"k9","topic":"events","partition":-1}`); kind(err) != intervention.ErrKindKeyConflict {
		t.Fatalf("same key different scope: %v", err)
	}
}

func TestControlProtocolIsLoopbackOnly(t *testing.T) {
	r := newRig()
	h := intervention.HandlerWithKafka(intervention.NewRegistry(nil), r.hub)

	req := httptest.NewRequest(http.MethodPost, "/v1/kafka/apply", strings.NewReader(`{"key":"k","topic":"orders","partition":-1}`))
	req.RemoteAddr = "10.1.2.3:4444"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden || r.spy.Mutations() != 0 {
		t.Fatalf("non-loopback caller: %d %v", rec.Code, r.spy.Calls())
	}

	// The client refuses a non-loopback address outright.
	c := intervention.Client{Addr: "10.1.2.3:17071"}
	if _, err := c.DoKafka(context.Background(), "apply", []byte(`{}`)); err == nil {
		t.Fatal("client accepted a non-loopback address")
	}
}

// Disabled control fails closed: no listener, no Kafka routes, the client is
// told the listener is disabled.
func TestDisabledControlFailsClosed(t *testing.T) {
	r := newRig()

	stop, addr, err := intervention.ListenWith(intervention.ControlConfig{}, intervention.NewRegistry(nil), r.hub)
	if err != nil || stop != nil || addr != "" {
		t.Fatalf("disabled control started a listener: %v %q %v", stop != nil, addr, err)
	}

	// Without a Kafka control the Kafka routes do not exist.
	srv := httptest.NewServer(intervention.HandlerWithKafka(intervention.NewRegistry(nil), nil))
	defer srv.Close()
	c := &intervention.Client{Addr: srv.Listener.Addr().String(), HTTP: srv.Client()}
	if _, err := c.DoKafka(context.Background(), "apply", []byte(`{"key":"k","topic":"orders","partition":-1}`)); err == nil {
		t.Fatal("kafka route existed without a kafka control")
	}
	if r.spy.Mutations() != 0 {
		t.Fatal("mutated")
	}

	// Nothing listening at all: disabled.
	dead := intervention.Client{Addr: "127.0.0.1:1"}
	if _, err := dead.DoKafka(context.Background(), "apply", []byte(`{}`)); kind(err) != intervention.ErrKindDisabled {
		t.Fatalf("got %v", err)
	}
}

// The response is private and compact: it carries ownership and scope, and no
// field that could hold a credential or a broker address.
func TestPrivateStateCarriesNoSecretBearingFields(t *testing.T) {
	r := newRig()
	c := serve(t, r)
	resp, err := post(t, c, "apply", `{"key":"k1","topic":"orders","partition":-1}`)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(resp)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	st, _ := m["state"].(map[string]any)
	for name := range st {
		l := strings.ToLower(name)
		for _, banned := range []string{"password", "secret", "token", "sasl", "broker", "addr", "tls", "credential"} {
			if strings.Contains(l, banned) {
				t.Errorf("state field %q looks secret-bearing", name)
			}
		}
	}
	if st["ownership"] != "OWNED" || st["topic"] != "orders" {
		t.Fatalf("state %v", st)
	}
	_ = bytes.MinRead
}

// 21, 22, 23, 24: no offset/commit/group/topic/broker mutation, no second
// client, and no telemetry or fault identity in any Kafka pause source file.
func TestKafkaPauseSourcesAreInertToOffsetsGroupsAndTelemetry(t *testing.T) {
	files := []string{
		"hub.go",
		"../intervention/kafka_control.go",
		"../queue/kafka_fetch_pause.go",
		"../fault/live/kafka.go",
	}
	forbidden := []string{
		"CommitRecords", "CommitOffsets", "CommitMarkedOffsets", "MarkCommit", "SetOffsets", "AddConsume", "kadm",
		"CreateTopics", "DeleteTopics", "AlterConfigs", "DeleteGroup", "LeaveGroup", "ForceRebalance", "NewClient", "kgo.New",
		"github.com/twmb/franz-go", "SASL", "tls.",
		// telemetry in code form
		"log.", "slog.", "otel.", "attribute.", "trace.", "metric.", "fmt.Print", "os.Stderr", "os.Stdout",
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(b), "\n") {
			code := line
			if i := strings.Index(code, "//"); i >= 0 {
				code = code[:i]
			}
			for _, x := range forbidden {
				if strings.Contains(code, x) {
					t.Errorf("%s: %q in %q", f, x, strings.TrimSpace(line))
				}
			}
		}
	}
}
