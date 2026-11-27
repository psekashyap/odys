package actuator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

// TestGenericContractSuiteUnverifiedActuators applies the unmodified CP3
// generic suite to the three IMPLEMENTED_UNVERIFIED actuators, with no
// actuator-specific exceptions. Passing proves the contract fits; it does not
// verify any provider call.
func TestGenericContractSuiteUnverifiedActuators(t *testing.T) {
	regs := UnverifiedRegistrations()
	if len(regs) != 3 {
		t.Fatalf("got %d unverified registrations, want 3", len(regs))
	}
	for _, r := range regs {
		r := r
		t.Run(r.Definition.ID, func(t *testing.T) {
			for _, c := range fault.ContractCases(subjectFor(r)) {
				c := c
				t.Run(c.Name, func(t *testing.T) {
					ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
					defer cancel()

					if err := c.Run(ctx); err != nil {
						t.Fatal(err)
					}
				})
			}
		})
	}
}

func TestUnverifiedDeclarations(t *testing.T) {
	wantKind := map[string]provider.Kind{
		ActuatorKafkaConsumerSlowdown:  KindKafka,
		ActuatorRabbitConsumerSlowdown: KindRabbitMQ,
		ActuatorMinIOLatency:           KindMinIO,
	}
	for _, r := range UnverifiedRegistrations() {
		d := r.Definition
		if d.Requirements.Provider != wantKind[d.ID] {
			t.Errorf("%s: provider %s", d.ID, d.Requirements.Provider)
		}
		// The mode must match the real mechanism: a franz-go fetch pause
		// never self-expires, the two arena-node interventions do.
		wantMode := fault.TargetNativeTTL
		if d.ID == ActuatorKafkaConsumerSlowdown {
			wantMode = fault.ControllerReconcile
		}
		if d.RecoveryMode != wantMode {
			t.Errorf("%s: mode %s, want %s", d.ID, d.RecoveryMode, wantMode)
		}
		if !d.Requirements.Operation.Valid() || len(d.Requirements.Params) == 0 || d.RecoveryRationale == "" || d.AffectedSignal == "" {
			t.Errorf("%s: incomplete declaration", d.ID)
		}
		if r.Descriptor().Qualification != fault.ImplementedUnverified {
			t.Errorf("%s: state %s", d.ID, r.Descriptor().Qualification)
		}
		if err := r.Descriptor().Validate(); err != nil {
			t.Errorf("%s: %v", d.ID, err)
		}
	}
	// F1-F6 stay CONTRACT_VERIFIED and separate.
	for _, r := range Registrations() {
		if r.Unverified || r.Descriptor().Qualification != fault.ContractVerified {
			t.Errorf("%s leaked out of CONTRACT_VERIFIED", r.Definition.ID)
		}
	}
}

func TestUnverifiedRegistryStateAndGates(t *testing.T) {
	reg := fault.NewRegistry()
	env := Env{Resolver: provider.NewFake(time.Now), Now: time.Now}
	if err := RegisterAll(reg, env); err != nil {
		t.Fatal(err)
	}
	if err := RegisterUnverified(reg, env); err != nil {
		t.Fatal(err)
	}

	if ids := reg.QualifiedIDs(); len(ids) != 0 {
		t.Fatalf("QUALIFIED ids: %v", ids)
	}
	for _, r := range UnverifiedRegistrations() {
		id := r.Definition.ID
		d, err := reg.Descriptor(id)
		if err != nil || d.Qualification != fault.ImplementedUnverified {
			t.Fatalf("%s: %v %+v", id, err, d)
		}
		if _, err := reg.SelectForEpisode(id); !errors.Is(err, fault.ErrQualificationRejected) {
			t.Errorf("%s: episode selection = %v", id, err)
		}
		if _, err := reg.ResolveForQualification(id); !errors.Is(err, fault.ErrQualificationRejected) {
			t.Errorf("%s: normal qualification gate = %v", id, err)
		}
		if _, err := reg.ResolveForProviderQualification(id, fault.OperatorOptIn{}); err == nil {
			t.Errorf("%s: provider qualification without opt-in", id)
		}
		other := ActuatorKafkaConsumerSlowdown
		if id == other {
			other = ActuatorMinIOLatency
		}
		wrong, err := fault.NewOperatorOptIn("operator", other)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := reg.ResolveForProviderQualification(id, wrong); err == nil {
			t.Errorf("%s: opt-in for another id accepted", id)
		}
		good, err := fault.NewOperatorOptIn("operator", id)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := reg.ResolveForProviderQualification(id, good); err != nil {
			t.Errorf("%s: exact opt-in rejected: %v", id, err)
		}
	}
}

func unverifiedQualEnv(t *testing.T, r Registration, register bool) QualificationEnv {
	t.Helper()

	w := newFakeHandle(t, r)
	reg := fault.NewRegistry()
	if register {
		if err := RegisterUnverified(reg, Env{Resolver: w.f, Now: w.now}); err != nil {
			t.Fatal(err)
		}
	}

	return QualificationEnv{
		Registry: reg, Resolver: w.f, Ref: w.h.Ref(), Now: w.now,
		Traffic: func(_ context.Context, _ Phase) error {
			w.f.Exercise(w.h.Ref(), 5)
			w.clock.add(time.Second)

			return nil
		},
	}
}

// TestProviderQualificationHarnessFakeOnly proves the harness sequence against
// fakes. It never changes any registry state.
func TestProviderQualificationHarnessFakeOnly(t *testing.T) {
	runs := map[string]func(context.Context, fault.OperatorOptIn, QualificationEnv) (QualificationReport, error){
		ActuatorKafkaConsumerSlowdown:  QualifyKafkaConsumerSlowdown,
		ActuatorRabbitConsumerSlowdown: QualifyRabbitConsumerSlowdown,
		ActuatorMinIOLatency:           QualifyMinIOLatency,
	}
	for _, r := range UnverifiedRegistrations() {
		id := r.Definition.ID
		run := runs[id]
		good, _ := fault.NewOperatorOptIn("operator", id)

		if _, err := run(context.Background(), fault.OperatorOptIn{}, unverifiedQualEnv(t, r, true)); err == nil {
			t.Errorf("%s: harness ran without operator opt-in", id)
		}
		if _, err := run(context.Background(), good, unverifiedQualEnv(t, r, false)); err == nil {
			t.Errorf("%s: harness ran unregistered", id)
		}
		env := unverifiedQualEnv(t, r, true)
		rep, err := run(context.Background(), good, env)
		if err != nil || !rep.Passed || len(rep.Steps) != 6 {
			t.Fatalf("%s: %v %+v", id, err, rep)
		}
		if d, _ := env.Registry.Descriptor(id); d.Qualification != fault.ImplementedUnverified {
			t.Errorf("%s: harness changed state to %s", id, d.Qualification)
		}
		// The F1-F6 gate must never run an unverified actuator.
		if _, err := Qualify(context.Background(), id, unverifiedQualEnv(t, r, true)); err == nil {
			t.Errorf("%s: F1-F6 harness accepted an unverified actuator", id)
		}
	}
}

// TestUnverifiedMarkersPresent pins the gate-greppable markers: the exact
// frozen Kafka text and a stable-ID marker for every unverified provider
// block, in the definitions and in the live provider mapping.
func TestUnverifiedMarkersPresent(t *testing.T) {
	kafka := "// UNVERIFIED(F-KAFKA-CONSUMER-SLOWDOWN): provider plumbing implemented but never\n" +
		"// executed against a real broker. Registry-disabled until post-DAY4_FINAL qualification."

	files := map[string][]string{
		"unverified.go":                                {ActuatorKafkaConsumerSlowdown, ActuatorRabbitConsumerSlowdown, ActuatorMinIOLatency},
		"../live/consumer.go":                          {ActuatorRabbitConsumerSlowdown},
		"../live/kafka.go":                             {ActuatorKafkaConsumerSlowdown},
		"../../kafkapause/hub.go":                      {ActuatorKafkaConsumerSlowdown},
		"../../../cmd/arena-node/kafka_transport.go":   {ActuatorKafkaConsumerSlowdown},
		"../../queue/kafka_fetch_pause.go":             {ActuatorKafkaConsumerSlowdown},
		"../../../cmd/arena-node/consumer_slowdown.go": {ActuatorRabbitConsumerSlowdown},
		"../live/objectstore.go":                       {ActuatorMinIOLatency},
	}
	for f, ids := range files {
		b, err := os.ReadFile(filepath.FromSlash(f))
		if err != nil {
			t.Fatal(err)
		}
		for _, id := range ids {
			if !strings.Contains(string(b), "// UNVERIFIED("+id+"): ") {
				t.Errorf("%s lacks UNVERIFIED(%s)", f, id)
			}
		}
		if strings.Contains(f, "unverified.go") && !strings.Contains(string(b), kafka) {
			t.Errorf("%s lacks the exact frozen Kafka marker", f)
		}
	}
}
