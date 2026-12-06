package liveworld

import (
	"reflect"
	"testing"

	"github.com/psekashyap/odys/arena/internal/materialize"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

func TestB05R6DARedisWorldPreservesDeploymentProfileExactly(
	t *testing.T,
) {
	profile := gate07DeployRequest().Profile

	world := worldgen.WorldSpec{}

	effective, err :=
		effectiveDeploymentProfileForWorld(
			world,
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
			"Redis/legacy world changed deployment profile",
		)
	}
}

func TestB05R6DARabbitWorldGetsPinnedDefaultProfile(
	t *testing.T,
) {
	profile := gate07DeployRequest().Profile

	if profile.RabbitMQImage != "" {
		t.Fatal(
			"legacy fixture unexpectedly contains Rabbit image",
		)
	}

	if profile.Resources.RabbitMQ != nil {
		t.Fatal(
			"legacy fixture unexpectedly contains Rabbit resources",
		)
	}

	world := worldgen.WorldSpec{
		AsyncTransport: &worldgen.AsyncTransportRealization{
			Provider:     "rabbitmq",
			ResourceName: "mq-rabbit-001",
		},
	}

	effective, err :=
		effectiveDeploymentProfileForWorld(
			world,
			profile,
		)
	if err != nil {
		t.Fatal(err)
	}

	if effective.RabbitMQImage !=
		currentRabbitMQImage {
		t.Fatalf(
			"Rabbit image=%q want=%q",
			effective.RabbitMQImage,
			currentRabbitMQImage,
		)
	}

	if effective.Resources.RabbitMQ == nil {
		t.Fatal(
			"Rabbit resources were not injected",
		)
	}

	want :=
		defaultRabbitMQResourceRequest()

	if !reflect.DeepEqual(
		*effective.Resources.RabbitMQ,
		want,
	) {
		t.Fatalf(
			"Rabbit resources=%+v want=%+v",
			*effective.Resources.RabbitMQ,
			want,
		)
	}

	// Input profile must not be mutated.
	if profile.RabbitMQImage != "" ||
		profile.Resources.RabbitMQ != nil {
		t.Fatal(
			"effective profile helper mutated caller profile",
		)
	}
}

func TestB05R6DAPreconfiguredRabbitProfileIsPreserved(
	t *testing.T,
) {
	profile := gate07DeployRequest().Profile

	custom := materialize.PodResourceRequest{
		CPUMilli:  300,
		MemoryMiB: 640,
	}

	profile.RabbitMQImage =
		currentRabbitMQImage
	profile.Resources.RabbitMQ =
		&custom

	world := worldgen.WorldSpec{
		AsyncTransport: &worldgen.AsyncTransportRealization{
			Provider:     "rabbitmq",
			ResourceName: "mq-rabbit-001",
		},
	}

	effective, err :=
		effectiveDeploymentProfileForWorld(
			world,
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
			"fully configured Rabbit profile was rewritten",
		)
	}
}

func TestB05R6DAPartialRabbitProfileFailsClosed(
	t *testing.T,
) {
	world := worldgen.WorldSpec{
		AsyncTransport: &worldgen.AsyncTransportRealization{
			Provider:     "rabbitmq",
			ResourceName: "mq-rabbit-001",
		},
	}

	profile := gate07DeployRequest().Profile
	profile.RabbitMQImage =
		currentRabbitMQImage

	if _, err :=
		effectiveDeploymentProfileForWorld(
			world,
			profile,
		); err == nil {
		t.Fatal(
			"Rabbit image without resources was accepted",
		)
	}

	profile =
		gate07DeployRequest().Profile

	resources :=
		defaultRabbitMQResourceRequest()

	profile.Resources.RabbitMQ =
		&resources

	if _, err :=
		effectiveDeploymentProfileForWorld(
			world,
			profile,
		); err == nil {
		t.Fatal(
			"Rabbit resources without image were accepted",
		)
	}
}
