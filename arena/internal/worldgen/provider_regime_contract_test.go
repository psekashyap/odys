package worldgen

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestD4Found017EveryGeneratedRegimeKeepsAllAdmittedAsyncProvidersFeasible(
	t *testing.T,
) {
	policy, err := currentProviderPolicy()
	if err != nil {
		t.Fatalf("load provider policy: %v", err)
	}

	want := append(
		[]string(nil),
		policy.AllowedProviders["async_transport"]...,
	)

	if len(want) < 3 {
		t.Fatalf(
			"async provider policy unexpectedly has %d candidates: %v",
			len(want),
			want,
		)
	}

	// large_dense is excluded: under generation config v3 its mandatory
	// reachability chain alone exceeds the per-hop timeout headroom, so every
	// large_dense draft fails closed (TestD6RC02LargeDenseFailsClosed).
	for _, regime := range []string{
		"small_sparse",
		"small_dense",
		"medium_mixed",
		"large_sparse",
	} {
		_, bundle := d6FirstGenerated(
			t,
			baseGenerationInput(0, regime),
			nil,
		)

		if len(bundle.World.Queues) == 0 {
			t.Fatalf(
				"regime=%s unexpectedly generated no async queues",
				regime,
			)
		}

		got, err := capacityFeasibleAsyncProviders(
			policy,
			bundle.World.Queues,
			bundle.World.Services,
		)
		if err != nil {
			t.Fatalf(
				"evaluate regime=%s feasibility: %v",
				regime,
				err,
			)
		}

		if !reflect.DeepEqual(got, want) {
			t.Fatalf(
				"regime=%s provider feasibility=%v want every admitted provider=%v",
				regime,
				got,
				want,
			)
		}
	}
}

type d4found017AsyncCandidateDocument struct {
	Provider string `json:"provider"`
	Feasible bool   `json:"feasible"`

	RabbitMQ *RabbitMQCapacityReport `json:"rabbitmq,omitempty"`
	Kafka    *KafkaCapacityReport    `json:"kafka,omitempty"`
}

type d4found017AsyncAuditDocument struct {
	SelectedProvider string                             `json:"selected_provider"`
	Candidates       []d4found017AsyncCandidateDocument `json:"candidates"`
}

type d4found017ProviderCapacityDocument struct {
	AsyncTransport *d4found017AsyncAuditDocument `json:"async_transport"`
}

func TestD4Found017ProviderCapacityArtifactRecordsEveryAsyncCandidate(
	t *testing.T,
) {
	policy, err := currentProviderPolicy()
	if err != nil {
		t.Fatalf("load provider policy: %v", err)
	}

	_, bundle := d6FirstGenerated(
		t,
		baseGenerationInput(0, "small_sparse"),
		func(b Bundle) bool { return b.World.AsyncTransport != nil },
	)

	if bundle.World.AsyncTransport == nil {
		t.Fatal("audit world unexpectedly has no async transport")
	}

	raw, ok := bundle.Files["private/provider_capacity.json"]
	if !ok {
		t.Fatal("private/provider_capacity.json missing")
	}

	var document d4found017ProviderCapacityDocument

	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatalf("decode provider capacity artifact: %v", err)
	}

	if document.AsyncTransport == nil {
		t.Fatal(
			"private/provider_capacity.json omits async_transport candidate audit",
		)
	}

	if document.AsyncTransport.SelectedProvider !=
		bundle.World.AsyncTransport.Provider {
		t.Fatalf(
			"selected_provider=%q want realized provider=%q",
			document.AsyncTransport.SelectedProvider,
			bundle.World.AsyncTransport.Provider,
		)
	}

	want := policy.AllowedProviders["async_transport"]

	if len(document.AsyncTransport.Candidates) != len(want) {
		t.Fatalf(
			"candidate reports=%d want=%d candidates=%v",
			len(document.AsyncTransport.Candidates),
			len(want),
			want,
		)
	}

	for index, provider := range want {
		candidate :=
			document.AsyncTransport.Candidates[index]

		if candidate.Provider != provider {
			t.Fatalf(
				"candidate[%d].provider=%q want=%q",
				index,
				candidate.Provider,
				provider,
			)
		}

		if !candidate.Feasible {
			t.Fatalf(
				"small_sparse candidate %q unexpectedly infeasible",
				provider,
			)
		}

		switch provider {
		case "redis_streams":
			if candidate.RabbitMQ != nil ||
				candidate.Kafka != nil {
				t.Fatalf(
					"redis candidate carries broker report: %#v",
					candidate,
				)
			}

		case "rabbitmq":
			if candidate.RabbitMQ == nil {
				t.Fatal(
					"rabbitmq candidate omitted complete RabbitMQ report",
				)
			}
			if candidate.RabbitMQ.Provider != "rabbitmq" {
				t.Fatalf(
					"rabbitmq candidate report provider=%q",
					candidate.RabbitMQ.Provider,
				)
			}

		case "kafka":
			if candidate.Kafka == nil {
				t.Fatal(
					"kafka candidate omitted complete Kafka report",
				)
			}
			if candidate.Kafka.Provider != "kafka" {
				t.Fatalf(
					"kafka candidate report provider=%q",
					candidate.Kafka.Provider,
				)
			}

		default:
			t.Fatalf(
				"unexpected async provider %q",
				provider,
			)
		}
	}
}

func TestD4Found017PrivateProviderRequestCanRealizeEveryProviderAcrossRegimes(
	t *testing.T,
) {
	inputType := reflect.TypeOf(
		GenerationInput{},
	)

	field, exists :=
		inputType.FieldByName(
			"RequestedAsyncProvider",
		)

	if !exists {
		t.Fatal(
			"GenerationInput lacks private RequestedAsyncProvider control",
		)
	}

	if field.Type.Kind() != reflect.String {
		t.Fatalf(
			"RequestedAsyncProvider kind=%s want string",
			field.Type.Kind(),
		)
	}

	if field.Tag.Get("json") != "-" {
		t.Fatalf(
			"RequestedAsyncProvider json tag=%q want %q",
			field.Tag.Get("json"),
			"-",
		)
	}

	policy, err := currentProviderPolicy()
	if err != nil {
		t.Fatalf("load provider policy: %v", err)
	}

	// large_dense is excluded: under generation config v3 its mandatory
	// reachability chain alone exceeds the per-hop timeout headroom, so every
	// large_dense draft fails closed (TestD6RC02LargeDenseFailsClosed).
	for _, regime := range []string{
		"small_sparse",
		"small_dense",
		"medium_mixed",
		"large_sparse",
	} {
		for _, provider := range policy.AllowedProviders["async_transport"] {

			input :=
				baseGenerationInput(
					0,
					regime,
				)

			value :=
				reflect.ValueOf(
					&input,
				).Elem().FieldByName(
					"RequestedAsyncProvider",
				)

			if !value.IsValid() ||
				!value.CanSet() {
				t.Fatalf(
					"RequestedAsyncProvider is not settable",
				)
			}

			value.SetString(provider)

			_, bundle := d6FirstGenerated(
				t,
				input,
				nil,
			)

			raw, ok :=
				bundle.Files["private/provider_capacity.json"]

			if !ok {
				t.Fatalf(
					"regime=%s requested_provider=%s missing provider capacity artifact",
					regime,
					provider,
				)
			}

			var document d4found017ProviderCapacityDocument

			if err := json.Unmarshal(
				raw,
				&document,
			); err != nil {
				t.Fatalf(
					"regime=%s requested_provider=%s decode provider capacity artifact: %v",
					regime,
					provider,
					err,
				)
			}

			if document.AsyncTransport == nil {
				t.Fatalf(
					"regime=%s requested_provider=%s provider capacity audit omitted async transport",
					regime,
					provider,
				)
			}

			if document.AsyncTransport.SelectedProvider != provider {
				t.Fatalf(
					"regime=%s requested_provider=%s selected_provider=%s",
					regime,
					provider,
					document.AsyncTransport.SelectedProvider,
				)
			}
		}
	}
}
