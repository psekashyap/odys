package main

import (
	"os"
	"strings"
	"testing"
)

func TestB09K6CKafkaTopicAutoCreationIsConsumerScoped(
	t *testing.T,
) {
	raw, err := os.ReadFile(
		"kafka_transport.go",
	)
	if err != nil {
		t.Fatalf(
			"read kafka_transport.go: %v",
			err,
		)
	}

	source := string(raw)

	const option = "kgo.AllowAutoTopicCreation()"

	if count := strings.Count(
		source,
		option,
	); count != 2 {
		t.Fatalf(
			"AllowAutoTopicCreation count=%d want=2",
			count,
		)
	}

	producerStart := strings.Index(
		source,
		"func openKafkaQueue(",
	)
	if producerStart < 0 {
		t.Fatal(
			"openKafkaQueue not found",
		)
	}

	producerEndRelative := strings.Index(
		source[producerStart:],
		"\ntype kafkaQueueOpener",
	)
	if producerEndRelative < 0 {
		t.Fatal(
			"openKafkaQueue boundary not found",
		)
	}

	producerEnd :=
		producerStart + producerEndRelative

	producerBody :=
		source[producerStart:producerEnd]

	if strings.Contains(
		producerBody,
		option,
	) {
		t.Fatal(
			"publisher client must not enable Kafka topic auto-creation",
		)
	}

	consumerStart := strings.Index(
		source,
		"func (r *kafkaRuntimeConsumer) Run(",
	)
	if consumerStart < 0 {
		t.Fatal(
			"kafkaRuntimeConsumer.Run not found",
		)
	}

	consumerEnd := len(source)

	if relative := strings.Index(
		source[consumerStart+1:],
		"\nfunc ",
	); relative >= 0 {
		consumerEnd =
			consumerStart + 1 + relative
	}

	body :=
		source[consumerStart:consumerEnd]

	required := []string{
		"kgo.ConsumeTopics(",
		"cfg.Queue",
		option,
		"kgo.ConsumerGroup(",
		"kgo.DisableAutoCommit()",
		"kgo.BlockRebalanceOnPoll()",
	}

	for _, token := range required {
		if !strings.Contains(
			body,
			token,
		) {
			t.Fatalf(
				"Kafka runtime consumer lacks %q",
				token,
			)
		}
	}

	consume := strings.Index(
		body,
		"kgo.ConsumeTopics(",
	)

	autoCreate := strings.Index(
		body,
		option,
	)

	group := strings.Index(
		body,
		"kgo.ConsumerGroup(",
	)

	if consume < 0 ||
		autoCreate <= consume ||
		group <= autoCreate {
		t.Fatal(
			"Kafka topic auto-create is not scoped between configured topic and consumer group",
		)
	}
}
