package main

import (
	"context"
	"errors"
	"testing"

	"github.com/psekashyap/odys/arena/internal/config"
	arenaqueue "github.com/psekashyap/odys/arena/internal/queue"
)

type fakeConsumerContinuation struct {
	calledPath string
	err        error
}

func (f *fakeConsumerContinuation) Continue(
	_ context.Context,
	path string,
) error {
	f.calledPath = path
	return f.err
}

func TestConsumerRuntimeHandlerContinuesConfiguredEndpoint(t *testing.T) {
	continuation := &fakeConsumerContinuation{}

	handler := consumerRuntimeHandler(
		config.NewSampler(9910),
		config.ConsumerConfig{
			Queue:        "queue-001",
			Concurrency:  1,
			ContinuePath: "/work",
			Work: config.WorkConfig{
				CPUMs: config.Dist{
					Kind:  "fixed",
					Value: 0,
				},
				AllocKB: config.Dist{
					Kind:  "fixed",
					Value: 0,
				},
			},
		},
		continuation,
	)

	err := handler(
		context.Background(),
		arenaqueue.Message{
			EventID: "event-1",
		},
	)
	if err != nil {
		t.Fatalf(
			"consumer runtime handler failed: %v",
			err,
		)
	}

	if continuation.calledPath != "/work" {
		t.Fatalf(
			"continued path=%q want=/work",
			continuation.calledPath,
		)
	}
}

func TestConsumerRuntimeHandlerPreservesLegacyEmptyContinuation(t *testing.T) {
	continuation := &fakeConsumerContinuation{}

	handler := consumerRuntimeHandler(
		config.NewSampler(9911),
		config.ConsumerConfig{
			Queue:       "queue-001",
			Concurrency: 1,
			Work: config.WorkConfig{
				CPUMs: config.Dist{
					Kind:  "fixed",
					Value: 0,
				},
				AllocKB: config.Dist{
					Kind:  "fixed",
					Value: 0,
				},
			},
		},
		continuation,
	)

	if err := handler(
		context.Background(),
		arenaqueue.Message{},
	); err != nil {
		t.Fatalf(
			"legacy consumer handler failed: %v",
			err,
		)
	}

	if continuation.calledPath != "" {
		t.Fatalf(
			"legacy consumer unexpectedly continued %q",
			continuation.calledPath,
		)
	}
}

func TestConsumerRuntimeHandlerPropagatesContinuationFailure(t *testing.T) {
	want := errors.New("required downstream failed")

	continuation := &fakeConsumerContinuation{
		err: want,
	}

	handler := consumerRuntimeHandler(
		config.NewSampler(9912),
		config.ConsumerConfig{
			Queue:        "queue-001",
			Concurrency:  1,
			ContinuePath: "/work",
			Work: config.WorkConfig{
				CPUMs: config.Dist{
					Kind:  "fixed",
					Value: 0,
				},
				AllocKB: config.Dist{
					Kind:  "fixed",
					Value: 0,
				},
			},
		},
		continuation,
	)

	err := handler(
		context.Background(),
		arenaqueue.Message{},
	)

	if !errors.Is(err, want) {
		t.Fatalf(
			"error=%v want continuation failure %v",
			err,
			want,
		)
	}
}
