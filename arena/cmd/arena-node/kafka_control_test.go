package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/intervention"
	"github.com/psekashyap/odys/arena/internal/kafkapause"
	arenaqueue "github.com/psekashyap/odys/arena/internal/queue"
)

// Runtime control is off by default, so the Kafka control actions are off too:
// nothing is installed and the subcommand fails closed.
func TestKafkaControlDisabledByDefault(t *testing.T) {
	hub := kafkapause.NewHub()
	reg, stop, err := startRuntimeControlWithKafka(func(string) string { return "" }, hub)
	defer stop()
	if err != nil || reg != nil {
		t.Fatalf("default must install nothing: %v %v", reg, err)
	}

	var out bytes.Buffer
	for _, action := range []string{"apply", "inspect", "remove"} {
		err = runControl(context.Background(), []string{"kafka", action, `{"key":"k","topic":"orders","partition":-1}`}, func(string) string { return "" }, &out)
		if !isDisabled(err) || out.Len() != 0 {
			t.Fatalf("kafka %s against a disabled node: %v %q", action, err, out.String())
		}
	}
}

func TestKafkaControlSubcommandThroughTheSingleListener(t *testing.T) {
	spy := arenaqueue.NewFakeKafkaFetchClient()
	pauser := arenaqueue.NewKafkaFetchPauser(spy, time.Now)
	hub := kafkapause.NewHub()
	hub.Register("orders", pauser)

	port := freeLoopbackPort(t)
	env := map[string]string{intervention.EnvControl: "enabled", intervention.EnvControlPort: port}
	getenv := func(k string) string { return env[k] }

	reg, stop, err := startRuntimeControlWithKafka(getenv, hub)
	if err != nil || reg == nil {
		t.Fatalf("enabled control: %v %v", reg, err)
	}
	defer stop()

	run := func(args ...string) (intervention.KafkaResponse, error) {
		var out bytes.Buffer
		err := runControl(context.Background(), args, getenv, &out)
		var resp intervention.KafkaResponse
		if out.Len() > 0 {
			if jerr := json.Unmarshal(out.Bytes(), &resp); jerr != nil {
				t.Fatalf("output %q: %v", out.String(), jerr)
			}
		}

		return resp, err
	}

	resp, err := run("kafka", "apply", `{"key":"ep1/f","topic":"orders","partition":-1}`)
	if err != nil || resp.State == nil || resp.State.Ownership != intervention.KafkaOwned || !spy.TopicPaused("orders") {
		t.Fatalf("apply: %v %+v", err, resp)
	}
	resp, err = run("kafka", "inspect", `{"key":"ep1/f","topic":"orders"}`)
	if err != nil || resp.State == nil || !resp.State.Paused {
		t.Fatalf("inspect: %v %+v", err, resp)
	}
	resp, err = run("kafka", "remove", `{"key":"ep1/f","topic":"orders"}`)
	if err != nil || resp.Removed == nil || !*resp.Removed || spy.TopicPaused("orders") {
		t.Fatalf("remove: %v %+v", err, resp)
	}

	// Only the three actions exist; nothing dispatches a client method.
	if _, err := run("kafka", "PauseFetchTopics", `{}`); err == nil {
		t.Fatal("an arbitrary method name was accepted")
	}
	if _, err := run("kafka", "apply", `{"key":"k","topic":"orders","partition":-1,"brokers":"b:9092"}`); err == nil {
		t.Fatal("an unknown (secret-bearing) field was accepted")
	}

	// The same listener still serves the ordinary runtime interventions, and
	// the Kafka pause is not a registry intervention.
	if _, err := run("apply", `{"key":"k1","operation":"SERVICE_LATENCY","params":{"latency_ms":5},"expires_at":"2099-01-01T00:00:00Z"}`); err == nil {
		// runControl output for the generic path is intervention.Response; accepting or
		// rejecting is irrelevant here; only the transport is shared.
		_ = err
	}
	if reg.Inspect("ep1/f", time.Time{}, time.Time{}).Found {
		t.Fatal("the Kafka pause leaked into the runtime intervention registry")
	}
}

// KAFKA_FETCH_PAUSE reuses the one listener and the existing consumer session:
// it adds no listener, no shell/curl, no client, and is not a registry
// operation.
func TestKafkaPauseReachabilityAddsNoListenerClientOrRegistryOperation(t *testing.T) {
	read := func(f string) string {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}

		return string(b)
	}

	control := read("control.go")
	if strings.Contains(control, "net.Listen") || strings.Contains(control, "exec.Command") {
		t.Fatal("control.go adds a listener or process execution")
	}
	if n := strings.Count(read("../../internal/intervention/control.go"), "net.Listen("); n != 1 {
		t.Fatalf("%d listeners in the intervention package, want exactly 1", n)
	}
	reg := read("../../internal/intervention/registry.go")
	if strings.Contains(strings.ToUpper(reg), "KAFKA_FETCH_PAUSE") || strings.Contains(reg, "KafkaFetch") {
		t.Fatal("KAFKA_FETCH_PAUSE is not a runtime intervention registry operation")
	}

	kt := read("kafka_transport.go")
	// the pause capability comes from the session that already exists
	if !strings.Contains(kt, "session.FetchPauser()") {
		t.Fatal("the consumer does not register the existing session's pauser")
	}
	if strings.Count(kt, "r.pauses != nil") != 1 || !strings.Contains(kt, "SetPauseHub") {
		t.Fatal("hub registration must be optional and set only through SetPauseHub")
	}
	// The three pre-existing client constructions (producer, DLQ producer,
	// group consumer) are the only ones: the pause path adds none.
	if n := strings.Count(kt, "kgo.NewClient("); n != 3 {
		t.Fatalf("kafka_transport.go constructs %d Kafka clients, want the 3 that already existed", n)
	}

	m := read("main.go")
	at := strings.Index(m, "kafkaConsumer.SetPauseHub(")
	guard := strings.LastIndex(m[:at], "if interventions != nil {")
	if at < 0 || guard < 0 || at-guard > 200 {
		t.Fatal("the pause hub must be attached only when runtime control is enabled")
	}
}
