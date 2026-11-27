package remediation_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/kubectl"
	"github.com/psekashyap/odys/arena/internal/remediation"
)

type call struct {
	action     remediation.Action
	ns, deploy string
}

type fakeExec struct {
	calls []call
	err   error
}

func (f *fakeExec) Run(_ context.Context, a remediation.Action, ns, d string) error {
	f.calls = append(f.calls, call{a, ns, d})

	return f.err
}

func now() time.Time { return time.Date(2026, 11, 3, 12, 0, 0, 0, time.UTC) }

func TestParseModeIsStrict(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want remediation.Mode
		ok   bool
	}{
		{"true", true, true}, {"false", false, true},
		{"", false, false}, {"TRUE", false, false}, {"True", false, false}, {"1", false, false},
		{"0", false, false}, {"yes", false, false}, {" true", false, false}, {"true\n", false, false},
	} {
		got, err := remediation.ParseMode(tc.in)
		if tc.ok != (err == nil) || got != tc.want {
			t.Errorf("ParseMode(%q) = %v, %v", tc.in, got, err)
		}
		if !tc.ok && !errors.Is(err, remediation.ErrInvalidMode) {
			t.Errorf("ParseMode(%q) error %v is not ErrInvalidMode", tc.in, err)
		}
	}
}

func TestCatalogueCoversEveryActuatorAndHasStableIdentity(t *testing.T) {
	want := map[string]remediation.Action{
		actuator.ActuatorBadDeploy:              remediation.ActionRolloutUndo,
		actuator.ActuatorPodCrash:               remediation.ActionPlatformSelfHeal,
		actuator.ActuatorServiceLatency:         remediation.ActionRestartWorkload,
		actuator.ActuatorErrorRate:              remediation.ActionRestartWorkload,
		actuator.ActuatorKafkaConsumerSlowdown:  remediation.ActionRestartWorkload,
		actuator.ActuatorRabbitConsumerSlowdown: remediation.ActionRestartWorkload,
		actuator.ActuatorRedisLatency:           remediation.ActionNone,
		actuator.ActuatorMinIOLatency:           remediation.ActionNone,
		actuator.ActuatorPostgresLock:           remediation.ActionNone,
	}
	got := map[string]remediation.Action{}
	for _, e := range remediation.Catalogue() {
		got[e.ActuatorID] = e.Action
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("catalogue %v, want %v", got, want)
	}
	if d := remediation.CatalogueDigest(); len(d) != 64 || d != remediation.CatalogueDigest() {
		t.Fatalf("digest %q", d)
	}
	if remediation.CatalogueVersion == "" {
		t.Fatal("no catalogue version")
	}
}

func TestDecide(t *testing.T) {
	for _, tc := range []struct {
		name     string
		mode     remediation.Mode
		observed bool
		id       string
		target   string
		action   remediation.Action
		execute  bool
		reason   remediation.Reason
	}{
		{"mode false bad deploy", false, true, actuator.ActuatorBadDeploy, "svc-003", remediation.ActionNone, false, remediation.ReasonModeDisabled},
		{"mode false latency", false, true, actuator.ActuatorServiceLatency, "svc-003", remediation.ActionNone, false, remediation.ReasonModeDisabled},
		{"mode false unobserved", false, false, actuator.ActuatorErrorRate, "svc-003", remediation.ActionNone, false, remediation.ReasonModeDisabled},
		{"effect not observed", true, false, actuator.ActuatorBadDeploy, "svc-003", remediation.ActionNone, false, remediation.ReasonEffectNotObserved},
		{"bad deploy", true, true, actuator.ActuatorBadDeploy, "svc-003", remediation.ActionRolloutUndo, true, remediation.ReasonSelected},
		{"latency", true, true, actuator.ActuatorServiceLatency, "svc-003", remediation.ActionRestartWorkload, true, remediation.ReasonSelected},
		{"error rate", true, true, actuator.ActuatorErrorRate, "svc-003", remediation.ActionRestartWorkload, true, remediation.ReasonSelected},
		{"kafka consumer", true, true, actuator.ActuatorKafkaConsumerSlowdown, "svc-007", remediation.ActionRestartWorkload, true, remediation.ReasonSelected},
		{"rabbit consumer", true, true, actuator.ActuatorRabbitConsumerSlowdown, "svc-007", remediation.ActionRestartWorkload, true, remediation.ReasonSelected},
		{"pod crash", true, true, actuator.ActuatorPodCrash, "svc-003", remediation.ActionPlatformSelfHeal, false, remediation.ReasonPlatformSelfHeal},
		{"redis", true, true, actuator.ActuatorRedisLatency, "svc-003", remediation.ActionNone, false, remediation.ReasonNotSupported},
		{"minio", true, true, actuator.ActuatorMinIOLatency, "svc-003", remediation.ActionNone, false, remediation.ReasonNotSupported},
		{"pg lock", true, true, actuator.ActuatorPostgresLock, "svc-003", remediation.ActionNone, false, remediation.ReasonNotSupported},
		{"unknown", true, true, "F-UNKNOWN", "svc-003", remediation.ActionNone, false, remediation.ReasonNotSupported},
		{"bad target", true, true, actuator.ActuatorBadDeploy, "svc/../x", remediation.ActionRolloutUndo, false, remediation.ReasonInvalidTarget},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exec := &fakeExec{}
			c, err := remediation.NewController(tc.mode, exec)
			if err != nil {
				t.Fatal(err)
			}
			d := c.Decide(tc.observed, tc.id, tc.target)
			if d.Action != tc.action || d.Execute != tc.execute || d.Reason != tc.reason {
				t.Fatalf("decision %+v", d)
			}
			rec := c.Execute(context.Background(), now, "arena-ep-1", d)
			if tc.execute {
				if rec.RC != 0 || len(exec.calls) != 1 || exec.calls[0] != (call{tc.action, "arena-ep-1", tc.target}) {
					t.Fatalf("record %+v calls %+v", rec, exec.calls)
				}
			} else if rec.RC != 2 || len(exec.calls) != 0 {
				t.Fatalf("a non-selected decision ran: record %+v calls %+v", rec, exec.calls)
			}
			if c.Mode() != tc.mode {
				t.Fatalf("mode changed to %v", c.Mode())
			}
		})
	}
}

func TestModeFalseNeverExecutesEvenAForgedDecision(t *testing.T) {
	exec := &fakeExec{}
	c, err := remediation.NewController(false, exec)
	if err != nil {
		t.Fatal(err)
	}
	forged := remediation.Decision{ActuatorID: actuator.ActuatorBadDeploy, Target: "svc-003", Action: remediation.ActionRolloutUndo, Execute: true}
	if rec := c.Execute(context.Background(), now, "arena-ep-1", forged); rec.RC != 2 || len(exec.calls) != 0 {
		t.Fatalf("mode=false executed: %+v %+v", rec, exec.calls)
	}
	if r := c.NewReport(); r.Mode != false || r.CatalogueDigest != remediation.CatalogueDigest() {
		t.Fatalf("report %+v", r)
	}
}

func TestModeIsImmutable(t *testing.T) {
	typ := reflect.TypeOf(&remediation.Controller{})
	for i := 0; i < typ.NumMethod(); i++ {
		if m := typ.Method(i).Name; strings.HasPrefix(m, "Set") {
			t.Fatalf("Controller exposes a setter %s", m)
		}
	}
	if typ.Elem().NumField() == 0 {
		t.Fatal("unexpected controller shape")
	}
	for i := 0; i < typ.Elem().NumField(); i++ {
		if f := typ.Elem().Field(i); f.IsExported() {
			t.Fatalf("Controller exposes field %s", f.Name)
		}
	}
	if _, err := remediation.NewController(true, nil); err == nil {
		t.Fatal("mode=true without an executor was accepted")
	}
}

func TestExecuteRefusesNonWorldNamespaces(t *testing.T) {
	for _, ns := range []string{"", "default", "kube-system", "arena", "arena-", "arena-UPPER", "monitoring", "arena-a/b", "xarena-ep"} {
		exec := &fakeExec{}
		c, _ := remediation.NewController(true, exec)
		d := c.Decide(true, actuator.ActuatorBadDeploy, "svc-003")
		rec := c.Execute(context.Background(), now, ns, d)
		if rec.RC != 2 || !strings.Contains(rec.Error, "refused") || len(exec.calls) != 0 {
			t.Errorf("namespace %q: record %+v calls %+v", ns, rec, exec.calls)
		}
	}
	exec := &fakeExec{err: errors.New("boom")}
	c, _ := remediation.NewController(true, exec)
	rec := c.Execute(context.Background(), now, "arena-ep-1", c.Decide(true, actuator.ActuatorErrorRate, "svc-003"))
	if rec.RC != 1 || remediation.Outcome(rec) != remediation.OutcomeFailed || rec.StartedAt.IsZero() || rec.FinishedAt.IsZero() {
		t.Fatalf("failed record %+v", rec)
	}
}

type fakeKube struct {
	nsJSON string
	calls  [][]string
}

func (f *fakeKube) Run(_ context.Context, args ...string) (kubectl.Result, error) {
	f.calls = append(f.calls, args)
	if args[0] == "get" {
		return kubectl.Result{Stdout: []byte(f.nsJSON)}, nil
	}

	return kubectl.Result{}, nil
}

const ownedNS = `{"metadata":{"name":"arena-ep-1","uid":"u","labels":{"arena.aiops/owned":"true","app.kubernetes.io/managed-by":"arena-ctl"}}}`

func TestKubectlExecutorAllowlist(t *testing.T) {
	for _, tc := range []struct {
		name   string
		action remediation.Action
		ns     string
		nsJSON string
		want   []string // the mutating call, nil when refused
	}{
		{"undo", remediation.ActionRolloutUndo, "arena-ep-1", ownedNS, []string{"rollout", "undo", "deployment/svc-003", "-n", "arena-ep-1"}},
		{"restart", remediation.ActionRestartWorkload, "arena-ep-1", ownedNS, []string{"rollout", "restart", "deployment/svc-003", "-n", "arena-ep-1"}},
		{"self heal is not a verb", remediation.ActionPlatformSelfHeal, "arena-ep-1", ownedNS, nil},
		{"none is not a verb", remediation.ActionNone, "arena-ep-1", ownedNS, nil},
		{"arbitrary verb", remediation.Action("delete"), "arena-ep-1", ownedNS, nil},
		{"non-arena namespace", remediation.ActionRolloutUndo, "default", ownedNS, nil},
		{"another owned arena world", remediation.ActionRolloutUndo, "arena-ep-2",
			`{"metadata":{"name":"arena-ep-2","labels":{"arena.aiops/owned":"true","app.kubernetes.io/managed-by":"arena-ctl"}}}`, nil},
		{"unowned namespace", remediation.ActionRolloutUndo, "arena-ep-1", `{"metadata":{"name":"arena-ep-1","labels":{}}}`, nil},
		{"missing namespace", remediation.ActionRolloutUndo, "arena-ep-1", "", nil},
		{"deleting namespace", remediation.ActionRolloutUndo, "arena-ep-1",
			`{"metadata":{"name":"arena-ep-1","deletionTimestamp":"x","labels":{"arena.aiops/owned":"true","app.kubernetes.io/managed-by":"arena-ctl"}}}`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := &fakeKube{nsJSON: tc.nsJSON}
			err := remediation.KubectlExecutor{Runner: k, Namespace: "arena-ep-1"}.Run(context.Background(), tc.action, tc.ns, "svc-003")
			var mutating [][]string
			for _, c := range k.calls {
				if c[0] != "get" {
					mutating = append(mutating, c)
				}
			}
			if tc.want == nil {
				if !errors.Is(err, remediation.ErrRefused) || len(mutating) != 0 {
					t.Fatalf("err %v mutating %v", err, mutating)
				}

				return
			}
			if err != nil || len(mutating) != 1 || !reflect.DeepEqual(mutating[0], tc.want) {
				t.Fatalf("err %v calls %v", err, k.calls)
			}
		})
	}
}
