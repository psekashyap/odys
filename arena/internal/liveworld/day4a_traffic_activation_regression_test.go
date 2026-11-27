package liveworld

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/readiness"

	"github.com/psekashyap/odys/arena/internal/materialize"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

func day4ATrafficPlanFixture(
	t *testing.T,
) deployPlan {
	t.Helper()

	namespace := "arena-day4a-traffic"

	source := worldgen.Bundle{
		World: worldgen.WorldSpec{
			EntryServices: []string{
				"svc-001",
			},
		},
	}

	result := materialize.Result{
		Namespace: namespace,
		Files: map[string][]byte{
			"manifests/namespace.yaml": []byte(
				"apiVersion: v1\n" +
					"kind: Namespace\n" +
					"metadata:\n" +
					"  name: " + namespace + "\n",
			),

			"manifests/services/svc-001/deployment.yaml": []byte(
				"apiVersion: apps/v1\n" +
					"kind: Deployment\n" +
					"metadata:\n" +
					"  name: svc-001\n" +
					"  namespace: " + namespace + "\n",
			),

			"manifests/traffic/configmap.yaml": []byte(
				"apiVersion: v1\n" +
					"kind: ConfigMap\n" +
					"metadata:\n" +
					"  name: arena-traffic-config\n" +
					"  namespace: " + namespace + "\n",
			),

			"manifests/traffic/deployment.yaml": []byte(
				"apiVersion: apps/v1\n" +
					"kind: Deployment\n" +
					"metadata:\n" +
					"  name: arena-traffic\n" +
					"  namespace: " + namespace + "\n",
			),
		},
	}

	plan, err := buildDeployPlan(
		source,
		result,
	)
	if err != nil {
		t.Fatalf(
			"buildDeployPlan: %v",
			err,
		)
	}

	return plan
}

func TestDay4ATrafficIsSeparatedFromBaselineDeployPlan(
	t *testing.T,
) {
	t.Parallel()

	plan := day4ATrafficPlanFixture(t)

	if bytes.Contains(
		plan.BaselineManifestBytes,
		[]byte("arena-traffic"),
	) {
		t.Fatal(
			"baseline apply stream contains traffic",
		)
	}

	if !bytes.Contains(
		plan.TrafficManifestBytes,
		[]byte("arena-traffic-config"),
	) {
		t.Fatal(
			"traffic phase lost traffic ConfigMap",
		)
	}

	if !bytes.Contains(
		plan.TrafficManifestBytes,
		[]byte("name: arena-traffic"),
	) {
		t.Fatal(
			"traffic phase lost arena-traffic Deployment",
		)
	}

	if !reflect.DeepEqual(
		plan.BaselineWorld.ExpectedWorkloads,
		[]string{"svc-001"},
	) {
		t.Fatalf(
			"baseline workloads=%v want [svc-001]",
			plan.BaselineWorld.ExpectedWorkloads,
		)
	}

	if !reflect.DeepEqual(
		plan.CompleteWorld.ExpectedWorkloads,
		[]string{
			"arena-traffic",
			"svc-001",
		},
	) {
		t.Fatalf(
			"complete workloads=%v want [arena-traffic svc-001]",
			plan.CompleteWorld.ExpectedWorkloads,
		)
	}
}

func TestDay4ADeployPlanRequiresExplicitActivationPhases(
	t *testing.T,
) {
	t.Parallel()

	plan := day4ATrafficPlanFixture(t)
	value := reflect.ValueOf(plan)

	requiredFields := []string{
		"BaselineManifestBytes",
		"TrafficManifestBytes",
		"BaselineWorld",
		"CompleteWorld",
	}

	for _, name := range requiredFields {
		if !value.FieldByName(name).IsValid() {
			t.Fatalf(
				"deployPlan missing phased field %s",
				name,
			)
		}
	}
}

func TestDay4ADeployBackendRequiresExplicitTrafficActivation(
	t *testing.T,
) {
	t.Parallel()

	backendType := reflect.TypeOf(
		(*DeployBackend)(nil),
	).Elem()

	requiredMethods := []string{
		"Prepare",
		"ActivateTraffic",
	}

	for _, name := range requiredMethods {
		if _, ok := backendType.MethodByName(name); !ok {
			t.Fatalf(
				"DeployBackend missing phased method %s",
				name,
			)
		}
	}
}

type day4ATrafficLifecycleBackend struct {
	events          *[]string
	prepared        PreparedDeployment
	prepareCalls    int
	activationCalls int
}

func (b *day4ATrafficLifecycleBackend) Prepare(
	_ context.Context,
	_ []string,
) (PreparedDeployment, error) {
	b.prepareCalls++

	*b.events = append(
		*b.events,
		"baseline-apply",
	)

	return clonePreparedDeployment(
		b.prepared,
	), nil
}

func (b *day4ATrafficLifecycleBackend) ActivateTraffic(
	_ context.Context,
	_ PreparedDeployment,
) error {
	b.activationCalls++

	*b.events = append(
		*b.events,
		"traffic-apply",
	)

	return nil
}

type day4ATrafficLifecycleChecker struct {
	events    *[]string
	forceFail bool
}

func (c *day4ATrafficLifecycleChecker) CheckWorld(
	_ context.Context,
	world DeployedWorld,
) (readiness.KubernetesStatus, error) {
	if len(world.ExpectedWorkloads) == 1 {
		*c.events = append(
			*c.events,
			"kube-baseline",
		)
	} else {
		*c.events = append(
			*c.events,
			"kube-complete",
		)
	}

	status := readiness.KubernetesStatus{
		// The production checker always verifies Service routes (D6-PCR-03).
		RoutesVerified: true,
		ExpectedWorkloads: len(
			world.ExpectedWorkloads,
		),
	}

	if c.forceFail {
		status.FailedWorkloads =
			status.ExpectedWorkloads

		return status, nil
	}

	status.ReadyWorkloads =
		status.ExpectedWorkloads

	return status, nil
}

type day4ATrafficLifecycleResolver struct {
	baseURL string
}

func (r day4ATrafficLifecycleResolver) Resolve(
	_ context.Context,
	_ string,
	_ string,
) (string, func(), error) {
	return r.baseURL, func() {}, nil
}

func day4ATrafficPreparedFixture() PreparedDeployment {
	return PreparedDeployment{
		BaselineWorld: DeployedWorld{
			Namespace: "arena-phased",
			EntryServices: []string{
				"svc-001",
			},
			ExpectedWorkloads: []string{
				"svc-001",
			},
		},
		CompleteWorld: DeployedWorld{
			Namespace: "arena-phased",
			EntryServices: []string{
				"svc-001",
			},
			ExpectedWorkloads: []string{
				"arena-traffic",
				"svc-001",
			},
		},
	}
}

func TestDay4ATrafficActivatesOnlyAfterBaselineReadiness(
	t *testing.T,
) {
	events := []string{}

	server := httptest.NewServer(
		http.HandlerFunc(func(
			writer http.ResponseWriter,
			_ *http.Request,
		) {
			events = append(
				events,
				"semantic",
			)

			writer.WriteHeader(
				http.StatusOK,
			)
		}),
	)
	defer server.Close()

	backend := &day4ATrafficLifecycleBackend{
		events:   &events,
		prepared: day4ATrafficPreparedFixture(),
	}

	deps := Dependencies{
		DeployBackend: backend,

		KubernetesChecker: &day4ATrafficLifecycleChecker{
			events: &events,
		},

		ServiceURLResolver: day4ATrafficLifecycleResolver{
			baseURL: server.URL,
		},

		HTTPClient: server.Client(),

		ReadinessOptions: readiness.Options{
			Timeout:      5 * time.Second,
			PollInterval: time.Millisecond,
			ProbeTimeout: 500 * time.Millisecond,
		},
	}

	var stdout bytes.Buffer
	var stderr bytes.Buffer

	code := run(
		context.Background(),
		[]string{
			"deploy",
			"--test-sentinel",
		},
		deps,
		&stdout,
		&stderr,
	)

	if code != 0 {
		t.Fatalf(
			"deploy exit=%d stderr=%q",
			code,
			stderr.String(),
		)
	}

	if backend.prepareCalls != 1 {
		t.Fatalf(
			"prepare calls=%d want 1",
			backend.prepareCalls,
		)
	}

	if backend.activationCalls != 1 {
		t.Fatalf(
			"activation calls=%d want 1",
			backend.activationCalls,
		)
	}

	want := []string{
		"baseline-apply",
		"kube-baseline",
		"semantic",
		"traffic-apply",
		"kube-complete",
		"semantic",
	}

	if !reflect.DeepEqual(
		events,
		want,
	) {
		t.Fatalf(
			"lifecycle=%v\nwant=%v",
			events,
			want,
		)
	}
}

func TestDay4AReadinessFailureNeverActivatesTraffic(
	t *testing.T,
) {
	events := []string{}

	server := httptest.NewServer(
		http.HandlerFunc(func(
			writer http.ResponseWriter,
			_ *http.Request,
		) {
			writer.WriteHeader(
				http.StatusOK,
			)
		}),
	)
	defer server.Close()

	backend := &day4ATrafficLifecycleBackend{
		events:   &events,
		prepared: day4ATrafficPreparedFixture(),
	}

	deps := Dependencies{
		DeployBackend: backend,

		KubernetesChecker: &day4ATrafficLifecycleChecker{
			events:    &events,
			forceFail: true,
		},

		ServiceURLResolver: day4ATrafficLifecycleResolver{
			baseURL: server.URL,
		},

		HTTPClient: server.Client(),

		ReadinessOptions: readiness.Options{
			Timeout:      12 * time.Millisecond,
			PollInterval: time.Millisecond,
			ProbeTimeout: 2 * time.Millisecond,
		},
	}

	var stdout bytes.Buffer
	var stderr bytes.Buffer

	code := run(
		context.Background(),
		[]string{
			"deploy",
			"--test-sentinel",
		},
		deps,
		&stdout,
		&stderr,
	)

	if code == 0 {
		t.Fatalf(
			"failed baseline readiness unexpectedly succeeded; stdout=%q",
			stdout.String(),
		)
	}

	if backend.prepareCalls != 1 {
		t.Fatalf(
			"prepare calls=%d want 1",
			backend.prepareCalls,
		)
	}

	if backend.activationCalls != 0 {
		t.Fatalf(
			"traffic activated %d times after baseline readiness failure",
			backend.activationCalls,
		)
	}

	for _, event := range events {
		if event == "traffic-apply" {
			t.Fatal(
				"traffic applied before baseline readiness",
			)
		}
	}
}

func TestDay4ADeployRequiresAsyncQualificationDependency(
	t *testing.T,
) {
	t.Parallel()

	dependenciesType := reflect.TypeOf(
		Dependencies{},
	)

	if _, ok := dependenciesType.FieldByName(
		"AsyncVerifier",
	); !ok {
		t.Fatal(
			"Dependencies missing AsyncVerifier; deploy cannot qualify async work before traffic activation",
		)
	}
}

type day4ARejectingAsyncVerifier struct {
	calls  int
	events *[]string
}

func (v *day4ARejectingAsyncVerifier) Verify(
	_ context.Context,
	_ PreparedDeployment,
) error {
	v.calls++
	*v.events = append(
		*v.events,
		"async-qualification",
	)

	return readiness.ErrReadinessTimeout
}

func TestDay4AAsyncQualificationBlocksTrafficActivation(
	t *testing.T,
) {
	events := []string{}

	server := httptest.NewServer(
		http.HandlerFunc(func(
			writer http.ResponseWriter,
			_ *http.Request,
		) {
			events = append(
				events,
				"semantic",
			)
			writer.WriteHeader(
				http.StatusOK,
			)
		}),
	)
	defer server.Close()

	backend := &day4ATrafficLifecycleBackend{
		events:   &events,
		prepared: day4ATrafficPreparedFixture(),
	}

	asyncVerifier := &day4ARejectingAsyncVerifier{
		events: &events,
	}

	deps := Dependencies{
		DeployBackend: backend,
		AsyncVerifier: asyncVerifier,
		KubernetesChecker: &day4ATrafficLifecycleChecker{
			events: &events,
		},
		ServiceURLResolver: day4ATrafficLifecycleResolver{
			baseURL: server.URL,
		},
		HTTPClient: server.Client(),
		ReadinessOptions: readiness.Options{
			Timeout:      5 * time.Second,
			PollInterval: time.Millisecond,
			ProbeTimeout: 500 * time.Millisecond,
		},
	}

	var stdout bytes.Buffer
	var stderr bytes.Buffer

	code := run(
		context.Background(),
		[]string{
			"deploy",
			"--test-sentinel",
		},
		deps,
		&stdout,
		&stderr,
	)

	if code == 0 {
		t.Fatalf(
			"deploy succeeded despite async qualification failure; events=%v",
			events,
		)
	}

	if asyncVerifier.calls != 1 {
		t.Fatalf(
			"async verifier calls=%d want 1; events=%v",
			asyncVerifier.calls,
			events,
		)
	}

	if backend.activationCalls != 0 {
		t.Fatalf(
			"traffic activation calls=%d want 0; events=%v",
			backend.activationCalls,
			events,
		)
	}
}

func TestDay4APreparedDeploymentCarriesPrivateAsyncExpectations(
	t *testing.T,
) {
	t.Parallel()

	preparedType := reflect.TypeOf(
		PreparedDeployment{},
	)

	field, ok := preparedType.FieldByName(
		"asyncExpectations",
	)
	if !ok {
		t.Fatal(
			"PreparedDeployment missing private async expectations",
		)
	}

	if field.PkgPath == "" {
		t.Fatal(
			"asyncExpectations must remain unexported evaluator-private deploy truth",
		)
	}
}

func TestDay4ADeployPlanDerivesDeterministicAsyncExpectations(
	t *testing.T,
) {
	t.Parallel()

	namespace := "arena-day4a-async-plan"

	source := worldgen.Bundle{
		World: worldgen.WorldSpec{
			EntryServices: []string{
				"svc-001",
			},
			Queues: []worldgen.QueueSpec{
				{
					Name:            "queue-003",
					Producer:        "svc-006",
					Consumer:        "svc-015",
					BackingResource: "ds-002",
				},
				{
					Name:            "queue-001",
					Producer:        "svc-020",
					Consumer:        "svc-017",
					BackingResource: "ds-002",
				},
				{
					Name:            "queue-002",
					Producer:        "svc-022",
					Consumer:        "svc-001",
					BackingResource: "ds-002",
				},
			},
		},
	}

	result := materialize.Result{
		Namespace: namespace,
		Files: map[string][]byte{
			"manifests/namespace.yaml": []byte(
				"apiVersion: v1\n" +
					"kind: Namespace\n" +
					"metadata:\n" +
					"  name: " + namespace + "\n",
			),
			"manifests/services/svc-001/deployment.yaml": []byte(
				"apiVersion: apps/v1\n" +
					"kind: Deployment\n" +
					"metadata:\n" +
					"  name: svc-001\n" +
					"  namespace: " + namespace + "\n",
			),
		},
	}

	plan, err := buildDeployPlan(
		source,
		result,
	)
	if err != nil {
		t.Fatalf(
			"buildDeployPlan: %v",
			err,
		)
	}

	want := []asyncExpectation{
		{
			Queue:           "queue-001",
			Consumer:        "svc-017",
			Producer:        "svc-020",
			BackingResource: "ds-002",
		},
		{
			Queue:           "queue-002",
			Consumer:        "svc-001",
			Producer:        "svc-022",
			BackingResource: "ds-002",
		},
		{
			Queue:           "queue-003",
			Consumer:        "svc-015",
			Producer:        "svc-006",
			BackingResource: "ds-002",
		},
	}

	if !reflect.DeepEqual(
		plan.asyncExpectations,
		want,
	) {
		t.Fatalf(
			"async expectations=%+v want %+v",
			plan.asyncExpectations,
			want,
		)
	}
}

func TestDay4AAsyncTopologyFailsClosedWithoutVerifier(
	t *testing.T,
) {
	events := []string{}

	server := httptest.NewServer(
		http.HandlerFunc(func(
			writer http.ResponseWriter,
			_ *http.Request,
		) {
			events = append(
				events,
				"semantic",
			)
			writer.WriteHeader(
				http.StatusOK,
			)
		}),
	)
	defer server.Close()

	prepared := day4ATrafficPreparedFixture()
	prepared.asyncExpectations = []asyncExpectation{
		{
			Queue:           "queue-001",
			Consumer:        "svc-017",
			BackingResource: "ds-002",
		},
	}

	backend := &day4ATrafficLifecycleBackend{
		events:   &events,
		prepared: prepared,
	}

	deps := Dependencies{
		DeployBackend: backend,
		KubernetesChecker: &day4ATrafficLifecycleChecker{
			events: &events,
		},
		ServiceURLResolver: day4ATrafficLifecycleResolver{
			baseURL: server.URL,
		},
		HTTPClient: server.Client(),
		ReadinessOptions: readiness.Options{
			Timeout:      5 * time.Second,
			PollInterval: time.Millisecond,
			ProbeTimeout: 500 * time.Millisecond,
		},
	}

	var stdout bytes.Buffer
	var stderr bytes.Buffer

	code := run(
		context.Background(),
		[]string{
			"deploy",
			"--test-sentinel",
		},
		deps,
		&stdout,
		&stderr,
	)

	if code == 0 {
		t.Fatalf(
			"deploy succeeded with async topology but no verifier; events=%v",
			events,
		)
	}

	if backend.activationCalls != 0 {
		t.Fatalf(
			"traffic activation calls=%d want 0; events=%v",
			backend.activationCalls,
			events,
		)
	}
}
