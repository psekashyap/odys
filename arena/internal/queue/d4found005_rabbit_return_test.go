package queue

import (
	"errors"
	"os"
	"strings"
	"testing"

	amqp "github.com/rabbitmq/amqp091-go"
)

func d4Found005Return(
	queue string,
	eventID string,
) amqp.Return {
	return amqp.Return{
		ReplyCode:  amqp.NoRoute,
		ReplyText:  "NO_ROUTE",
		RoutingKey: queue,
		MessageId:  eventID,
		Headers: amqp.Table{
			rabbitEventIDHeader: eventID,
		},
	}
}

func TestD4Found005MandatoryReturnOverridesPositiveConfirm(
	t *testing.T,
) {
	t.Parallel()

	const (
		queue   = "orders-events.dlq"
		eventID = "evt-returned"
	)

	returns := make(chan amqp.Return, 1)
	returns <- d4Found005Return(
		queue,
		eventID,
	)

	session := &AMQPPublishSession{
		returns: returns,
		declared: map[string]struct{}{
			queue: {},
		},
	}

	err := session.settleConfirmedPublish(
		true,
		queue,
		eventID,
	)

	if !errors.Is(
		err,
		errRabbitMandatoryPublishReturned,
	) {
		t.Fatalf(
			"settlement error=%v want mandatory-return failure",
			err,
		)
	}

	if _, ok := session.declared[queue]; ok {
		t.Fatal(
			"returned queue remained cached as declared",
		)
	}

	if session.terminalErr != nil {
		t.Fatalf(
			"correlated mandatory return poisoned reusable session: %v",
			session.terminalErr,
		)
	}
}

func TestD4Found005PositiveConfirmWithoutReturnSucceeds(
	t *testing.T,
) {
	t.Parallel()

	returns := make(chan amqp.Return, 1)

	session := &AMQPPublishSession{
		returns:  returns,
		declared: make(map[string]struct{}),
	}

	if err := session.settleConfirmedPublish(
		true,
		"orders-events",
		"evt-routed",
	); err != nil {
		t.Fatalf(
			"routed confirmed publish failed: %v",
			err,
		)
	}
}

func TestD4Found005ReturnedPublishMustMatchActiveEvent(
	t *testing.T,
) {
	t.Parallel()

	returns := make(chan amqp.Return, 1)
	returns <- d4Found005Return(
		"orders-events",
		"evt-other",
	)

	session := &AMQPPublishSession{
		returns:  returns,
		declared: make(map[string]struct{}),
	}

	err := session.settleConfirmedPublish(
		true,
		"orders-events",
		"evt-active",
	)

	if !errors.Is(
		err,
		errRabbitReturnCorrelation,
	) {
		t.Fatalf(
			"mismatched return error=%v want correlation failure",
			err,
		)
	}

	if !errors.Is(
		session.terminalErr,
		errRabbitPublishSettlementIndeterminate,
	) {
		t.Fatalf(
			"mismatched return terminal state=%v",
			session.terminalErr,
		)
	}
}

func TestD4Found005StaleReturnFailsBeforeNextPublish(
	t *testing.T,
) {
	t.Parallel()

	returns := make(chan amqp.Return, 1)
	returns <- d4Found005Return(
		"orders-events",
		"evt-stale",
	)

	session := &AMQPPublishSession{
		returns:  returns,
		declared: make(map[string]struct{}),
	}

	err := session.ensureReturnStateClean()

	if !errors.Is(
		err,
		errRabbitReturnCorrelation,
	) {
		t.Fatalf(
			"stale-return error=%v want correlation failure",
			err,
		)
	}
}

func TestD4Found005ClosedReturnListenerFailsClosed(
	t *testing.T,
) {
	t.Parallel()

	returns := make(chan amqp.Return, 1)
	close(returns)

	session := &AMQPPublishSession{
		returns:  returns,
		declared: make(map[string]struct{}),
	}

	err := session.ensureReturnStateClean()

	if !errors.Is(
		err,
		errRabbitPublishSettlementIndeterminate,
	) {
		t.Fatalf(
			"closed-listener error=%v want indeterminate settlement",
			err,
		)
	}
}

func TestD4Found005SourceSettlementOrderingContract(
	t *testing.T,
) {
	t.Parallel()

	raw, err := os.ReadFile(
		"rabbitmq.go",
	)
	if err != nil {
		t.Fatal(err)
	}

	source := string(raw)

	required := []string{
		"NotifyReturn(",
		"make(chan amqp.Return, 1)",
		"PublishWithDeferredConfirmWithContext(",
		"confirmation.WaitContext(ctx)",
		"settleConfirmedPublish(",
		"s.mu.Lock()",
	}

	for _, needle := range required {
		if !strings.Contains(
			source,
			needle,
		) {
			t.Fatalf(
				"Rabbit settlement source missing %q",
				needle,
			)
		}
	}

	waitIndex := strings.Index(
		source,
		"confirmation.WaitContext(ctx)",
	)

	settleIndex := strings.LastIndex(
		source,
		"settleConfirmedPublish(",
	)

	if waitIndex < 0 ||
		settleIndex < 0 ||
		settleIndex <= waitIndex {
		t.Fatal(
			"mandatory return is not checked after publisher confirmation",
		)
	}

	if strings.Count(
		source,
		"NotifyReturn(",
	) != 1 {
		t.Fatalf(
			"NotifyReturn registrations=%d want=1",
			strings.Count(
				source,
				"NotifyReturn(",
			),
		)
	}
}
