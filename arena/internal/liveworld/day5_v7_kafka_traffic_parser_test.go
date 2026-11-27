package liveworld

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// DB5-004 / T4. kafka-consumer-groups.sh writes tool diagnostics on the same
// stream as its describe table. V6's parser took any line with seven or more
// fields as a data row, so the audit's live run read
//
//	Error: Executing consumer group command failed due to ...
//
// as a row whose GROUP column was "Error:", mismatched it against the
// expected group and failed one of two deployments of the same world. The
// parser now classifies each line, retries the transient tool errors and
// still fails closed on everything else.

// The exact shape the hostile audit saw.
const v7KafkaTransientErrorLine = "Error: Executing consumer group command failed due to " +
	"org.apache.kafka.common.errors.TimeoutException: Timed out waiting for a node assignment. " +
	"Call: describeGroups"

const v7KafkaHeader = "GROUP           TOPIC           PARTITION  CURRENT-OFFSET  LOG-END-OFFSET  LAG  CONSUMER-ID     HOST        CLIENT-ID"

func v7KafkaRow(group, topic string, partition, current, end int) string {
	lag := end - current
	return group + " " + topic + " " +
		itoa(partition) + " " + itoa(current) + " " + itoa(end) + " " + itoa(lag) +
		" consumer-1-abc /10.0.0.1 consumer-1"
}

func itoa(n int) string { return strconv.Itoa(n) }

func TestV7KafkaParserClassifiesToolOutput(t *testing.T) {
	const group, topic = "svc-004", "queue-001"

	for name, tc := range map[string]struct {
		raw        string
		wantErr    bool
		transient  bool
		partitions int
	}{
		"a plain describe table": {
			raw:        v7KafkaHeader + "\n" + v7KafkaRow(group, topic, 0, 10, 12),
			partitions: 1,
		},
		"rows of other topics are skipped": {
			raw: v7KafkaHeader + "\n" +
				v7KafkaRow(group, "queue-other", 0, 1, 1) + "\n" +
				v7KafkaRow(group, topic, 0, 10, 12),
			partitions: 1,
		},
		"a benign no-active-members notice": {
			raw:        "Consumer group '" + group + "' has no active members.\n" + v7KafkaHeader + "\n" + v7KafkaRow(group, topic, 0, 10, 12),
			partitions: 1,
		},
		"a rebalance notice": {
			raw:        "Warning: Consumer group '" + group + "' is rebalancing.\n" + v7KafkaHeader + "\n" + v7KafkaRow(group, topic, 0, 10, 12),
			partitions: 1,
		},
		"the audit's transient tool error": {
			raw:       v7KafkaTransientErrorLine,
			wantErr:   true,
			transient: true,
		},
		"a transient error above a table": {
			raw:       v7KafkaTransientErrorLine + "\n" + v7KafkaHeader + "\n" + v7KafkaRow(group, topic, 0, 10, 12),
			wantErr:   true,
			transient: true,
		},
		"a terminal tool error": {
			raw:     "Error: Executing consumer group command failed due to org.apache.kafka.common.errors.AuthorizationException: not authorized",
			wantErr: true,
		},
		"a java stack trace": {
			raw:     "java.lang.RuntimeException: boom\n\tat kafka.admin.ConsumerGroupCommand.main(ConsumerGroupCommand.scala:60)",
			wantErr: true,
		},
		"output this parser does not understand": {
			raw:     "totally unexpected output with many fields a b c d e f g",
			wantErr: true,
		},
		"a row of another group": {
			raw:     v7KafkaHeader + "\n" + v7KafkaRow("svc-999", topic, 0, 10, 12),
			wantErr: true,
		},
		"no rows for the topic at all": {
			raw:     v7KafkaHeader,
			wantErr: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := parseKafkaTrafficObservation([]byte(tc.raw), group, topic)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("output was accepted as data: %+v", got)
				}
				if errors.Is(err, errKafkaTransient) != tc.transient {
					t.Fatalf("transient=%v, want %v (err %v)", errors.Is(err, errKafkaTransient), tc.transient, err)
				}
				// Whatever the classification, nothing is invented.
				if got.Partitions != 0 || got.Lag != 0 {
					t.Fatalf("a refused parse produced data: %+v", got)
				}

				return
			}
			if err != nil {
				t.Fatalf("valid output refused: %v", err)
			}
			if got.Partitions != tc.partitions {
				t.Fatalf("partitions=%d want %d", got.Partitions, tc.partitions)
			}
		})
	}
}

// TestV7KafkaErrorLineIsNeverAGroupName is the precise V6 regression: the
// error line must not be read as a row whose group column is "Error:".
func TestV7KafkaErrorLineIsNeverAGroupName(t *testing.T) {
	_, err := parseKafkaTrafficObservation([]byte(v7KafkaTransientErrorLine), "svc-004", "queue-001")
	if err == nil {
		t.Fatal("the tool error was parsed as data")
	}
	if strings.Contains(err.Error(), `group="Error:"`) {
		t.Fatalf("the error line was still read as a group name: %v", err)
	}
	if !errors.Is(err, errKafkaTransient) {
		t.Fatalf("a timed-out describe is transient, got %v", err)
	}
}

// v7KafkaRunner replays scripted kubectl outputs.
type v7KafkaRunner struct {
	mu      sync.Mutex
	outputs []string
	calls   int
}

func (r *v7KafkaRunner) Run(_ context.Context, args ...string) (kubectlResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.outputs[len(r.outputs)-1]
	if r.calls < len(r.outputs) {
		out = r.outputs[r.calls]
	}
	r.calls++

	return kubectlResult{Stdout: []byte(out)}, nil
}

func (r *v7KafkaRunner) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.calls
}

// v7ObserveKafkaGroup is one queue's traffic observation through the
// batched path (D6-PCR-01): one bounded describe of the broker's groups,
// under the same transient-retry budget, then the per-group parser.
func v7ObserveKafkaGroup(
	v kubectlTrafficQualificationVerifier,
	ctx context.Context,
	namespace string,
	pod string,
	expectation asyncExpectation,
) (kafkaTrafficObservation, error) {
	rows, err := v.describeKafkaTrafficGroups(ctx, namespace, pod)
	if err != nil {
		return kafkaTrafficObservation{}, err
	}

	return observeKafkaTrafficQueue(rows, expectation)
}

func TestV7KafkaObservationRetriesTransientToolErrors(t *testing.T) {
	const group, topic = "svc-004", "queue-001"
	table := v7KafkaHeader + "\n" + v7KafkaRow(group, topic, 0, 10, 12)

	runner := &v7KafkaRunner{outputs: []string{v7KafkaTransientErrorLine, v7KafkaTransientErrorLine, table}}
	v := kubectlTrafficQualificationVerifier{runner: runner}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	got, err := v7ObserveKafkaGroup(v, ctx, "arena-ep-1", "kafka-0",
		asyncExpectation{Queue: topic, Consumer: group, BackingResource: "kafka"})
	if err != nil {
		t.Fatalf("a transient tool error was not retried away: %v", err)
	}
	if got.Partitions != 1 || got.Lag != 2 {
		t.Fatalf("observation %+v", got)
	}
	if runner.count() != 3 {
		t.Fatalf("%d describe calls, want 3", runner.count())
	}
}

func TestV7KafkaObservationFailsClosedOnPersistentErrors(t *testing.T) {
	for name, output := range map[string]string{
		"persistently transient": v7KafkaTransientErrorLine,
		"terminal":               "Error: Executing consumer group command failed due to org.apache.kafka.common.errors.AuthorizationException: nope",
	} {
		t.Run(name, func(t *testing.T) {
			runner := &v7KafkaRunner{outputs: []string{output}}
			v := kubectlTrafficQualificationVerifier{runner: runner}

			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()

			if _, err := v7ObserveKafkaGroup(v, ctx, "arena-ep-1", "kafka-0",
				asyncExpectation{Queue: "queue-001", Consumer: "svc-004", BackingResource: "kafka"}); err == nil {
				t.Fatal("a failing describe was accepted")
			}
			if name == "terminal" && runner.count() != 1 {
				t.Fatalf("a terminal error was retried %d times", runner.count())
			}
			if name == "persistently transient" && runner.count() != kafkaTrafficDescribeAttempts {
				t.Fatalf("%d attempts, want %d", runner.count(), kafkaTrafficDescribeAttempts)
			}
		})
	}
}

func TestV7KafkaObservationStopsOnCancellation(t *testing.T) {
	runner := &v7KafkaRunner{outputs: []string{v7KafkaTransientErrorLine}}
	v := kubectlTrafficQualificationVerifier{runner: runner}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := v7ObserveKafkaGroup(v, ctx, "arena-ep-1", "kafka-0",
		asyncExpectation{Queue: "queue-001", Consumer: "svc-004", BackingResource: "kafka"}); err == nil {
		t.Fatal("a cancelled observation succeeded")
	}
}
