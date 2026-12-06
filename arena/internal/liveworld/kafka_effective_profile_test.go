package liveworld

import (
	"reflect"
	"testing"

	"github.com/psekashyap/odys/arena/internal/materialize"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

func k5AKafkaWorld() worldgen.WorldSpec {
	return worldgen.WorldSpec{
		AsyncTransport: &worldgen.AsyncTransportRealization{
			Provider:     "kafka",
			ResourceName: "mq-kafka-001",
		},
	}
}

func TestB09K5ADefaultExecutionProfileRemainsKafkaFree(
	t *testing.T,
) {
	resources :=
		defaultExecutionResourceProfile()

	if resources.Kafka != nil {
		t.Fatal(
			"ordinary default execution profile acquired Kafka resources",
		)
	}
}

func TestB09K5AKafkaWorldGetsPinnedDefaultProfile(
	t *testing.T,
) {
	profile :=
		gate07DeployRequest().Profile

	if profile.KafkaImage != "" {
		t.Fatal(
			"legacy fixture unexpectedly contains Kafka image",
		)
	}

	if profile.Resources.Kafka != nil {
		t.Fatal(
			"legacy fixture unexpectedly contains Kafka resources",
		)
	}

	effective, err :=
		effectiveDeploymentProfileForWorld(
			k5AKafkaWorld(),
			profile,
		)

	if err != nil {
		t.Fatal(err)
	}

	if effective.KafkaImage !=
		currentKafkaImage {
		t.Fatalf(
			"Kafka image=%q want=%q",
			effective.KafkaImage,
			currentKafkaImage,
		)
	}

	if effective.Resources.Kafka == nil {
		t.Fatal(
			"Kafka resources were not injected",
		)
	}

	want :=
		defaultKafkaResourceRequest()

	if !reflect.DeepEqual(
		*effective.Resources.Kafka,
		want,
	) {
		t.Fatalf(
			"Kafka resources=%+v want=%+v",
			*effective.Resources.Kafka,
			want,
		)
	}

	if profile.KafkaImage != "" ||
		profile.Resources.Kafka != nil {
		t.Fatal(
			"effective Kafka profile mutated caller profile",
		)
	}
}

func TestB09K5APreconfiguredKafkaProfileIsPreserved(
	t *testing.T,
) {
	profile :=
		gate07DeployRequest().Profile

	custom :=
		materialize.PodResourceRequest{
			CPUMilli:  750,
			MemoryMiB: 1536,
		}

	profile.KafkaImage =
		currentKafkaImage

	profile.Resources.Kafka =
		&custom

	effective, err :=
		effectiveDeploymentProfileForWorld(
			k5AKafkaWorld(),
			profile,
		)

	if err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(
		effective,
		profile,
	) {
		t.Fatal(
			"fully configured Kafka profile was rewritten",
		)
	}
}

func TestB09K5APartialKafkaProfileFailsClosed(
	t *testing.T,
) {
	world :=
		k5AKafkaWorld()

	profile :=
		gate07DeployRequest().Profile

	profile.KafkaImage =
		currentKafkaImage

	if _, err :=
		effectiveDeploymentProfileForWorld(
			world,
			profile,
		); err == nil {
		t.Fatal(
			"Kafka image without resources was accepted",
		)
	}

	profile =
		gate07DeployRequest().Profile

	resources :=
		defaultKafkaResourceRequest()

	profile.Resources.Kafka =
		&resources

	if _, err :=
		effectiveDeploymentProfileForWorld(
			world,
			profile,
		); err == nil {
		t.Fatal(
			"Kafka resources without image were accepted",
		)
	}
}

func TestB09K5ARabbitAndLegacyEffectiveProfileRegression(
	t *testing.T,
) {
	profile :=
		gate07DeployRequest().Profile

	legacy, err :=
		effectiveDeploymentProfileForWorld(
			worldgen.WorldSpec{},
			profile,
		)

	if err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(
		legacy,
		profile,
	) {
		t.Fatal(
			"legacy world profile changed during Kafka K5-A",
		)
	}

	rabbitWorld := worldgen.WorldSpec{
		AsyncTransport: &worldgen.AsyncTransportRealization{
			Provider:     "rabbitmq",
			ResourceName: "mq-rabbit-001",
		},
	}

	rabbit, err :=
		effectiveDeploymentProfileForWorld(
			rabbitWorld,
			profile,
		)

	if err != nil {
		t.Fatal(err)
	}

	if rabbit.RabbitMQImage !=
		currentRabbitMQImage ||
		rabbit.Resources.RabbitMQ == nil {
		t.Fatal(
			"Rabbit effective-profile behavior regressed",
		)
	}

	if rabbit.KafkaImage != "" ||
		rabbit.Resources.Kafka != nil {
		t.Fatal(
			"Rabbit world acquired Kafka profile fields",
		)
	}
}
