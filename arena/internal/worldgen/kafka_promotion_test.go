package worldgen

import (
	"reflect"
	"testing"
)

const (
	k7KafkaPolicySHA256  = "d65c2d854f5b18d1fd4f83341989604ba95d74d2167a00b711a9f2c2c6419770"
	b11MinIOPolicySHA256 = "e8ad6ae552b3c84f40b01377bead5fe7aa9eb4bc453ec26d07b70aa14de20625"
)

func TestB09K7KafkaPromotionRemainsValidAfterMinIOPromotion(
	t *testing.T,
) {
	policy, err := currentProviderPolicy()
	if err != nil {
		t.Fatal(err)
	}

	if policy.CatalogueVersion != "v2.2-day4b" {
		t.Fatalf(
			"catalogue version=%q want v2.2-day4b",
			policy.CatalogueVersion,
		)
	}

	if got := ProviderPolicySHA256(); got != b11MinIOPolicySHA256 {
		t.Fatalf(
			"provider policy sha=%s want %s",
			got,
			b11MinIOPolicySHA256,
		)
	}

	if ProviderPolicySHA256() ==
		k7KafkaPolicySHA256 {
		t.Fatal(
			"MinIO promotion did not change post-Kafka canonical identity",
		)
	}

	wantAsync := []string{
		"kafka",
		"rabbitmq",
		"redis_streams",
	}

	if got :=
		policy.AllowedProviders["async_transport"]; !reflect.DeepEqual(
		got,
		wantAsync,
	) {
		t.Fatalf(
			"allowed async providers=%v want %v",
			got,
			wantAsync,
		)
	}

	kafka :=
		policy.QualificationSnapshot["kafka"]

	if kafka.Status != "qualified" {
		t.Fatalf(
			"Kafka status=%q want qualified",
			kafka.Status,
		)
	}

	wantKafkaGates := []string{
		"connectivity",
		"healthy_baseline",
		"operations",
		"propagation",
		"telemetry",
	}

	if !reflect.DeepEqual(
		kafka.RequiredQualification,
		wantKafkaGates,
	) {
		t.Fatalf(
			"Kafka required qualification=%v want %v",
			kafka.RequiredQualification,
			wantKafkaGates,
		)
	}

	for _, gate := range kafka.RequiredQualification {
		if kafka.Qualification[gate] != "green" {
			t.Fatalf(
				"Kafka qualification %s=%q want green",
				gate,
				kafka.Qualification[gate],
			)
		}
	}

	if err := ProviderAllowedForCapability(
		"async_transport",
		"kafka",
	); err != nil {
		t.Fatalf(
			"qualified Kafka rejected: %v",
			err,
		)
	}

	rabbit :=
		policy.QualificationSnapshot["rabbitmq"]

	if rabbit.Status != "qualified" {
		t.Fatalf(
			"Rabbit status=%q want qualified",
			rabbit.Status,
		)
	}

	if err := ProviderAllowedForCapability(
		"async_transport",
		"rabbitmq",
	); err != nil {
		t.Fatalf(
			"qualified Rabbit rejected: %v",
			err,
		)
	}

	minio :=
		policy.QualificationSnapshot["minio"]

	if minio.Status != "qualified" {
		t.Fatalf(
			"MinIO status=%q want qualified",
			minio.Status,
		)
	}

	wantMinIOGates := []string{
		"connectivity",
		"healthy_baseline",
		"operations",
		"telemetry",
	}

	if !reflect.DeepEqual(
		minio.RequiredQualification,
		wantMinIOGates,
	) {
		t.Fatalf(
			"MinIO required qualification=%v want=%v",
			minio.RequiredQualification,
			wantMinIOGates,
		)
	}

	for _, gate := range minio.RequiredQualification {
		if minio.Qualification[gate] != "green" {
			t.Fatalf(
				"MinIO qualification %s=%q want green",
				gate,
				minio.Qualification[gate],
			)
		}
	}

	if err := ProviderAllowedForCapability(
		"object_store",
		"minio",
	); err != nil {
		t.Fatalf(
			"qualified MinIO rejected: %v",
			err,
		)
	}
}
