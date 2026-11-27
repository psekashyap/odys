package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
	arenaqueue "github.com/psekashyap/odys/arena/internal/queue"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
)

const (
	kafkaLiveEnv    = "ARENA_KAFKA_LIVE"
	kafkaK2TopicEnv = "ARENA_KAFKA_K2_TOPIC"
	kafkaK2Group    = "svc-k2b-kafka-worker"
)

func TestB06K2BLiveArenaKafkaGroupPartitionCommit(
	t *testing.T,
) {
	if os.Getenv(kafkaLiveEnv) != "1" {
		t.Skip(
			"set ARENA_KAFKA_LIVE=1 for real Kafka qualification",
		)
	}

	topic := strings.TrimSpace(
		os.Getenv(kafkaK2TopicEnv),
	)
	if topic == "" {
		t.Fatalf(
			"%s is required in explicit Kafka live mode",
			kafkaK2TopicEnv,
		)
	}

	testCtx, cancelTest :=
		context.WithTimeout(
			context.Background(),
			30*time.Second,
		)
	defer cancelTest()

	resources, err :=
		openKafkaQueueWithStartupRetry(
			testCtx,
			os.Getenv,
		)
	if err != nil {
		t.Fatalf(
			"open real Kafka: %v",
			err,
		)
	}
	defer func() {
		_ = resources.Close()
	}()

	assignment := make(
		chan []int32,
		1,
	)

	consumerClient, err := kgo.NewClient(
		kgo.SeedBrokers(
			resources.brokers...,
		),
		kgo.ConsumeTopics(
			topic,
		),
		kgo.ConsumerGroup(
			kafkaK2Group,
		),
		kgo.DisableAutoCommit(),
		kgo.BlockRebalanceOnPoll(),
		kgo.ConsumeResetOffset(
			kgo.NewOffset().AtEnd(),
		),
		kgo.OnPartitionsAssigned(
			func(
				_ context.Context,
				_ *kgo.Client,
				assigned map[string][]int32,
			) {
				partitions := append(
					[]int32(nil),
					assigned[topic]...,
				)

				select {
				case assignment <- partitions:
				default:
				}
			},
		),
	)
	if err != nil {
		t.Fatalf(
			"create real Kafka group client: %v",
			err,
		)
	}
	defer consumerClient.CloseAllowingRebalance()

	session, err :=
		arenaqueue.NewKafkaConsumeSession(
			consumerClient,
		)
	if err != nil {
		t.Fatalf(
			"create real Kafka consume session: %v",
			err,
		)
	}

	tracer := otel.Tracer(
		"arena/day4b/kafka-k2b",
	)

	propagator :=
		propagation.TraceContext{}

	publisher :=
		arenaqueue.NewKafkaPublisherWithTelemetry(
			resources.publishSession,
			tracer,
			propagator,
		)

	runner :=
		arenaqueue.NewKafkaConsumerRunnerWithTelemetry(
			session,
			resources.publishSession,
			kafkaK2Group,
			tracer,
			propagator,
		)

	consumerCtx, cancelConsumer :=
		context.WithCancel(
			testCtx,
		)
	defer cancelConsumer()

	received := make(
		chan arenaqueue.Message,
		1,
	)

	consumerDone := make(
		chan error,
		1,
	)

	go func() {
		consumerDone <- runner.Run(
			consumerCtx,
			config.ConsumerConfig{
				Queue:       topic,
				Concurrency: 1,
				OnError: config.OnErrConfig{
					Retry: 1,
					DLQ:   true,
				},
			},
			func(
				_ context.Context,
				message arenaqueue.Message,
			) error {
				select {
				case received <- message:
				case <-consumerCtx.Done():
					return consumerCtx.Err()
				}

				return nil
			},
		)
	}()

	var assigned []int32

	select {
	case assigned = <-assignment:

	case <-time.After(
		10 * time.Second,
	):
		t.Fatal(
			"Kafka consumer group did not receive partition assignment",
		)
	}

	if len(assigned) != 1 ||
		assigned[0] != 0 {
		t.Fatalf(
			"Kafka assignment=%v want partition 0 only",
			assigned,
		)
	}

	memberID, generation :=
		consumerClient.GroupMetadata()

	if strings.TrimSpace(memberID) == "" {
		t.Fatal(
			"Kafka group joined without member id",
		)
	}

	if generation < 0 {
		t.Fatalf(
			"Kafka group generation=%d want >=0",
			generation,
		)
	}

	payload := []byte(
		"arena-day4b-k2b-real",
	)

	result := publisher.PublishEvent(
		testCtx,
		"q0",
		config.CallConfig{
			Kind: "async_publish",
			Target: "queue:" +
				topic,
		},
		payload,
	)

	if !result.OK {
		t.Fatalf(
			"real Arena Kafka publish failed: %v",
			result.Err,
		)
	}

	var message arenaqueue.Message

	select {
	case message = <-received:

	case <-time.After(
		10 * time.Second,
	):
		t.Fatal(
			"real Arena Kafka record was not consumed",
		)
	}

	if message.EventID !=
		result.EventID {
		t.Fatalf(
			"consumer event_id=%q publisher event_id=%q",
			message.EventID,
			result.EventID,
		)
	}

	if !bytes.Equal(
		message.Payload,
		payload,
	) {
		t.Fatalf(
			"consumer payload=%q want=%q",
			message.Payload,
			payload,
		)
	}

	var (
		partition int
		offset    int64
	)

	if _, err := fmt.Sscanf(
		message.ID,
		"%d:%d",
		&partition,
		&offset,
	); err != nil {
		t.Fatalf(
			"parse Kafka message id %q: %v",
			message.ID,
			err,
		)
	}

	if partition != 0 {
		t.Fatalf(
			"consumed partition=%d want=0",
			partition,
		)
	}

	expectedCommit :=
		offset + 1

	commitDeadline :=
		time.Now().Add(
			5 * time.Second,
		)

	commitObserved := false

	for time.Now().Before(
		commitDeadline,
	) {
		committed :=
			consumerClient.CommittedOffsets()

		if topicOffsets, ok :=
			committed[topic]; ok {
			if committedOffset, ok :=
				topicOffsets[0]; ok &&
				committedOffset.Offset ==
					expectedCommit {
				commitObserved = true
				break
			}
		}

		time.Sleep(
			50 * time.Millisecond,
		)
	}

	if !commitObserved {
		t.Fatalf(
			"Kafka committed offset did not reach %d",
			expectedCommit,
		)
	}

	t.Logf(
		"K2B_GROUP_ASSIGNMENT=PASS group=%s member=%s generation=%d partition=0",
		kafkaK2Group,
		memberID,
		generation,
	)

	t.Logf(
		"K2B_ARENA_ROUNDTRIP=PASS event_id=%s offset=%d",
		result.EventID,
		offset,
	)

	t.Logf(
		"K2B_COMMITTED_OFFSET=PASS committed=%d",
		expectedCommit,
	)

	cancelConsumer()

	select {
	case err := <-consumerDone:
		if err != nil {
			t.Fatalf(
				"Kafka consumer shutdown failed: %v",
				err,
			)
		}

	case <-time.After(
		5 * time.Second,
	):
		t.Fatal(
			"Kafka consumer did not stop after cancellation",
		)
	}
}
