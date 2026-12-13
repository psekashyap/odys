package main

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/psekashyap/odys/arena/internal/config"
	arenaqueue "github.com/psekashyap/odys/arena/internal/queue"
	amqp "github.com/rabbitmq/amqp091-go"
)

// d4blk1DLQSession is a publish session with the DLQ (poison) capability.
type d4blk1DLQSession struct {
	d4blk1PublishSession

	poisonMu    sync.Mutex
	poisonCalls int
	poisonErr   error
}

func (s *d4blk1DLQSession) PublishPoisonConfirmed(
	context.Context,
	string,
	amqp.Table,
	[]byte,
) error {
	s.poisonMu.Lock()
	defer s.poisonMu.Unlock()

	s.poisonCalls++

	return s.poisonErr
}

func (s *d4blk1DLQSession) poisonCount() int {
	s.poisonMu.Lock()
	defer s.poisonMu.Unlock()

	return s.poisonCalls
}

func d4blk1Poison(session rabbitDLQPublisher) error {
	return session.PublishPoisonConfirmed(
		context.Background(),
		"orders.dlq",
		amqp.Table{"x-poison-reason": "invalid_event_id"},
		[]byte("poison"),
	)
}

func TestD4BLK1RabbitDLQPublishRecoversWithoutReplay(t *testing.T) {
	staleErr := errors.New("synthetic closed RabbitMQ channel")
	stale := &d4blk1DLQSession{poisonErr: staleErr}
	stale.needsReconnect = true
	fresh := &d4blk1DLQSession{}
	opens := 0
	session := newRabbitRecoveringPublishSession(
		stale,
		func(context.Context) (rabbitReconnectablePublishSession, error) {
			opens++
			return fresh, nil
		},
	)

	if err := d4blk1Poison(session); !errors.Is(err, staleErr) {
		t.Fatalf("first DLQ publish err=%v, want the stale failure", err)
	}
	if opens != 1 || stale.poisonCount() != 1 || fresh.poisonCount() != 0 {
		t.Fatalf("opens=%d stale=%d fresh=%d: want one reconnect and no replay", opens, stale.poisonCount(), fresh.poisonCount())
	}
	if err := d4blk1Poison(session); err != nil {
		t.Fatalf("DLQ publish after reconnect: %v", err)
	}
	if fresh.poisonCount() != 1 || stale.poisonCount() != 1 {
		t.Fatalf("stale=%d fresh=%d: the next DLQ publish must use the replacement", stale.poisonCount(), fresh.poisonCount())
	}
}

// One recovering session serves both paths, so an application-publish
// reconnect also moves the DLQ path off the dead session (and vice versa).
func TestD4BLK1RabbitAppAndDLQShareOneRecoveringSession(t *testing.T) {
	stale := &d4blk1DLQSession{}
	stale.err = errors.New("synthetic closed RabbitMQ channel")
	stale.needsReconnect = true
	fresh := &d4blk1DLQSession{}
	session := newRabbitRecoveringPublishSession(
		stale,
		func(context.Context) (rabbitReconnectablePublishSession, error) { return fresh, nil },
	)

	if err := session.PublishConfirmed(context.Background(), "orders", "e1", amqp.Table{}, []byte("x")); err == nil {
		t.Fatal("stale application publish succeeded")
	}
	if err := d4blk1Poison(session); err != nil {
		t.Fatalf("DLQ publish after the application publisher reconnected: %v", err)
	}
	if stale.poisonCount() != 0 || fresh.poisonCount() != 1 {
		t.Fatalf("stale=%d fresh=%d: DLQ still on the dead session", stale.poisonCount(), fresh.poisonCount())
	}
}

func TestD4BLK1RabbitDLQPublishFailureWithoutReconnectNeed(t *testing.T) {
	failure := errors.New("synthetic nack")
	current := &d4blk1DLQSession{poisonErr: failure}
	opens := 0
	session := newRabbitRecoveringPublishSession(
		current,
		func(context.Context) (rabbitReconnectablePublishSession, error) {
			opens++
			return &d4blk1DLQSession{}, nil
		},
	)
	if err := d4blk1Poison(session); !errors.Is(err, failure) || opens != 0 {
		t.Fatalf("err=%v opens=%d: a healthy session must not be replaced", err, opens)
	}

	// A session without the DLQ capability is refused, not silently skipped.
	plain := newRabbitRecoveringPublishSession(&d4blk1PublishSession{}, nil)
	if err := d4blk1Poison(plain); err == nil {
		t.Fatal("poison publish on a session without DLQ capability succeeded")
	}
}

func TestD4BLK1RuntimeWiresDLQThroughRecoveringSession(t *testing.T) {
	var _ rabbitDLQPublisher = (*arenaqueue.AMQPPublishSession)(nil)

	b, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	at := strings.Index(src, "newRabbitRuntimeConsumer(")
	if at < 0 {
		t.Fatal("main.go does not construct the RabbitMQ runtime consumer")
	}
	args := src[at : at+strings.Index(src[at:], ")")]
	if strings.Contains(args, "rabbitResources.publishSession") || !strings.Contains(args, "rabbitPublishSession") {
		t.Fatalf("RabbitMQ consumer DLQ publisher is not the recovering session:\n%s", args)
	}
}

type d4blk1Connection struct {
	closed bool
	err    error
}

func (c *d4blk1Connection) Channel() (*amqp.Channel, error) { return nil, c.err }
func (c *d4blk1Connection) IsClosed() bool                  { return c.closed }

// The consumer has no in-process reconnect. A lost connection must end Run
// with a non-nil, classified error: main turns any consumer error into a
// process exit (and a container restart), whereas a nil return would leave a
// live process with no consumer.
func TestD4BLK1RabbitConsumerConnectionLossEndsRunForRestart(t *testing.T) {
	cfg := config.ConsumerConfig{Queue: "orders", Concurrency: 1}
	handler := func(context.Context, arenaqueue.Message) error { return nil }

	lost := &rabbitRuntimeConsumer{
		connection:  &d4blk1Connection{closed: true, err: amqp.ErrClosed},
		serviceName: "svc",
	}
	err := lost.Run(context.Background(), cfg, handler)
	if !errors.Is(err, errRabbitConsumerConnectionLost) || !errors.Is(err, amqp.ErrClosed) {
		t.Fatalf("Run on a closed connection err=%v, want connection-lost wrapping amqp.ErrClosed", err)
	}

	open := &rabbitRuntimeConsumer{
		connection:  &d4blk1Connection{err: errors.New("channel max reached")},
		serviceName: "svc",
	}
	if err := open.Run(context.Background(), cfg, handler); err == nil || errors.Is(err, errRabbitConsumerConnectionLost) {
		t.Fatalf("channel failure on a live connection err=%v, want a plain error", err)
	}

	streamClosed := errors.New("RabbitMQ delivery stream closed unexpectedly")
	if err := classifyRabbitConsumerExit(context.Background(), &d4blk1Connection{closed: true}, streamClosed); !errors.Is(err, errRabbitConsumerConnectionLost) || !errors.Is(err, streamClosed) {
		t.Fatalf("closed stream on a closed connection classified as %v", err)
	}
	if err := classifyRabbitConsumerExit(context.Background(), &d4blk1Connection{closed: true}, nil); err != nil {
		t.Fatalf("nil consumer exit became %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := classifyRabbitConsumerExit(ctx, &d4blk1Connection{closed: true}, context.Canceled); errors.Is(err, errRabbitConsumerConnectionLost) {
		t.Fatal("shutdown classified as a connection loss")
	}

	if newRabbitRuntimeConsumer(nil, nil, "svc", nil, nil, nil, nil, config.SlotAssignments{}).connection != nil {
		t.Fatal("a nil *amqp.Connection became a non-nil consumer connection")
	}
}
