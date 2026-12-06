package main

import (
	"os"
	"strings"
	"testing"
)

func TestH5KafkaDLQAutoCreationIsLazyDedicatedAndWired(
	t *testing.T,
) {
	raw, err := os.ReadFile(
		"kafka_transport.go",
	)
	if err != nil {
		t.Fatal(err)
	}

	source := string(raw)

	const option = "kgo.AllowAutoTopicCreation()"

	dlqStart := strings.Index(
		source,
		"func openKafkaDLQPublisher(",
	)
	if dlqStart < 0 {
		t.Fatal(
			"openKafkaDLQPublisher not found",
		)
	}

	dlqEnd := len(source)

	if relative := strings.Index(
		source[dlqStart+1:],
		"\nfunc ",
	); relative >= 0 {
		dlqEnd =
			dlqStart + 1 + relative
	}

	dlqBody :=
		source[dlqStart:dlqEnd]

	if got := strings.Count(
		dlqBody,
		option,
	); got != 1 {
		t.Fatalf(
			"DLQ publisher auto-create count=%d want=1",
			got,
		)
	}

	for _, required := range []string{
		"Kafka DLQ publisher",
		"arenaqueue.NewKafkaPublishSession(",
		"kgo.SeedBrokers(",
	} {
		if !strings.Contains(
			dlqBody,
			required,
		) {
			t.Fatalf(
				"DLQ publisher lacks %q",
				required,
			)
		}
	}

	mainRaw, err := os.ReadFile(
		"main.go",
	)
	if err != nil {
		t.Fatal(err)
	}

	mainSource := string(mainRaw)

	callStart := strings.Index(
		mainSource,
		"newKafkaRuntimeConsumer(",
	)
	if callStart < 0 {
		t.Fatal(
			"newKafkaRuntimeConsumer call not found",
		)
	}

	callEnd := callStart + 1400

	if callEnd > len(mainSource) {
		callEnd = len(mainSource)
	}

	callBody :=
		mainSource[callStart:callEnd]

	if !strings.Contains(
		callBody,
		"kafkaResources.dlqPublishSession,",
	) {
		t.Fatal(
			"Kafka runtime consumer is not wired to " +
				"the dedicated DLQ publish session",
		)
	}

	if strings.Contains(
		callBody,
		"kafkaResources.publishSession,",
	) {
		t.Fatal(
			"Kafka runtime consumer still receives " +
				"the ordinary publish session",
		)
	}

	if !strings.Contains(
		mainSource,
		"kafkaResources.publishSession",
	) {
		t.Fatal(
			"ordinary Kafka publisher session disappeared",
		)
	}
}
