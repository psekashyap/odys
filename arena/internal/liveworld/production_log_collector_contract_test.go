package liveworld

import (
	"context"
	"reflect"
	"testing"
	"time"
)

type d4Found020KubectlRunner struct {
	results []kubectlResult
	errors  []error
	calls   [][]string
}

func (r *d4Found020KubectlRunner) Run(
	_ context.Context,
	args ...string,
) (kubectlResult, error) {
	r.calls = append(
		r.calls,
		append([]string(nil), args...),
	)

	index := len(r.calls) - 1

	var result kubectlResult
	var err error

	if index < len(r.results) {
		result = r.results[index]
	}

	if index < len(r.errors) {
		err = r.errors[index]
	}

	return result, err
}

func d4Found020EpisodeWindow() (
	time.Time,
	time.Time,
) {
	start := time.Date(
		2026, 9, 17,
		12, 0, 0, 0,
		time.UTC,
	)

	return start,
		start.Add(5 * time.Minute)
}

func d4Found020TransportLog(
	at time.Time,
	raw string,
) string {
	return at.Format(time.RFC3339Nano) +
		" " +
		raw +
		"\n"
}

func TestD4Found020KubectlCollectorUsesOnlyArenaNodeAndExactWindow(
	t *testing.T,
) {
	start, end :=
		d4Found020EpisodeWindow()

	early :=
		d4Found020RawLine(
			"request_complete",
		)

	late :=
		d4Found020RawLine(
			"downstream_call",
		)

	outside :=
		d4Found020RawLine(
			"queue_publish",
		)

	runner :=
		&d4Found020KubectlRunner{
			results: []kubectlResult{
				{
					Stdout: []byte(
						`{"items":[` +
							`{"metadata":{"name":"redis-0"},"spec":{"containers":[{"name":"redis"}]}},` +
							`{"metadata":{"name":"orders-b","uid":"uid-orders-b","creationTimestamp":"2026-09-17T11:00:00Z"},"spec":{"containers":[{"name":"arena-node"}]},"status":{"containerStatuses":[{"name":"arena-node","state":{"running":{"startedAt":"2026-09-17T11:00:00Z"}}}]}},` +
							`{"metadata":{"name":"orders-a","uid":"uid-orders-a","creationTimestamp":"2026-09-17T11:00:00Z"},"spec":{"containers":[{"name":"arena-node"}]},"status":{"containerStatuses":[{"name":"arena-node","state":{"running":{"startedAt":"2026-09-17T11:00:00Z"}}}]}}` +
							`]}`,
					),
				},
				{
					Stdout: []byte(
						d4Found020TransportLog(
							start.Add(
								2*time.Minute,
							),
							late,
						),
					),
				},
				{
					Stdout: []byte(
						d4Found020TransportLog(
							start,
							early,
						) +
							d4Found020TransportLog(
								end.Add(
									time.Second,
								),
								outside,
							),
					),
				},
			},
		}

	identity :=
		d4Found020Identity()

	collector :=
		kubectlEpisodeLogCollector{
			runner:      runner,
			contextName: identity.KubectlContext,
		}

	got, err :=
		collector.Collect(
			context.Background(),
			identity,
			start,
			end,
		)

	if err != nil {
		t.Fatalf(
			"Collect: %v",
			err,
		)
	}

	want :=
		[]string{
			early,
			late,
		}

	if !reflect.DeepEqual(
		got.Lines,
		want,
	) {
		t.Fatalf(
			"lines=%v want %v",
			got.Lines,
			want,
		)
	}

	if !reflect.DeepEqual(got.Pods, []string{"uid-orders-a", "uid-orders-b"}) {
		t.Fatalf("collected pods=%v", got.Pods)
	}

	wantCalls :=
		[][]string{
			{
				"get",
				"pods",
				"-n",
				identity.Namespace,
				"-l",
				"arena.aiops/owned=true",
				"--output",
				"json",
			},
			{
				"logs",
				"-n",
				identity.Namespace,
				"orders-a",
				"-c",
				"arena-node",
				"--since-time",
				start.Format(
					time.RFC3339Nano,
				),
				"--timestamps=true",
			},
			{
				"logs",
				"-n",
				identity.Namespace,
				"orders-b",
				"-c",
				"arena-node",
				"--since-time",
				start.Format(
					time.RFC3339Nano,
				),
				"--timestamps=true",
			},
		}

	if !reflect.DeepEqual(
		runner.calls,
		wantCalls,
	) {
		t.Fatalf(
			"kubectl calls=%v want %v",
			runner.calls,
			wantCalls,
		)
	}
}

func TestD4Found020KubectlCollectorRejectsContextMismatchBeforeKubectl(
	t *testing.T,
) {
	start, end :=
		d4Found020EpisodeWindow()

	runner :=
		&d4Found020KubectlRunner{}

	identity :=
		d4Found020Identity()

	collector :=
		kubectlEpisodeLogCollector{
			runner:      runner,
			contextName: "kind-wrong-cluster",
		}

	if _, err :=
		collector.Collect(
			context.Background(),
			identity,
			start,
			end,
		); err == nil {

		t.Fatal(
			"context mismatch was accepted",
		)
	}

	if len(runner.calls) != 0 {
		t.Fatalf(
			"context mismatch reached kubectl calls=%d",
			len(runner.calls),
		)
	}
}

func TestD4Found020KubectlCollectorRejectsMalformedTransportTimestamp(
	t *testing.T,
) {
	start, end :=
		d4Found020EpisodeWindow()

	raw :=
		d4Found020RawLine(
			"request_complete",
		)

	runner :=
		&d4Found020KubectlRunner{
			results: []kubectlResult{
				{
					Stdout: []byte(
						`{"items":[{"metadata":{"name":"orders-a","uid":"uid-orders-a","creationTimestamp":"2026-09-17T11:00:00Z"},"spec":{"containers":[{"name":"arena-node"}]},"status":{"containerStatuses":[{"name":"arena-node","state":{"running":{"startedAt":"2026-09-17T11:00:00Z"}}}]}}]}`,
					),
				},
				{
					Stdout: []byte(
						"not-a-timestamp " +
							raw +
							"\n",
					),
				},
			},
		}

	identity :=
		d4Found020Identity()

	collector :=
		kubectlEpisodeLogCollector{
			runner:      runner,
			contextName: identity.KubectlContext,
		}

	lines, err :=
		collector.Collect(
			context.Background(),
			identity,
			start,
			end,
		)

	if err == nil {
		t.Fatalf(
			"malformed transport timestamp accepted with lines=%v",
			lines,
		)
	}
}

func TestD4Found020KubectlCollectorRejectsZeroRuntimePods(
	t *testing.T,
) {
	start, end :=
		d4Found020EpisodeWindow()

	runner :=
		&d4Found020KubectlRunner{
			results: []kubectlResult{
				{
					Stdout: []byte(
						`{"items":[` +
							`{"metadata":{"name":"redis-0"},"spec":{"containers":[{"name":"redis"}]}},` +
							`{"metadata":{"name":"otel-collector-0"},"spec":{"containers":[{"name":"otel-collector"}]}},` +
							`{"metadata":{"name":"arena-traffic-0"},"spec":{"containers":[{"name":"arena-traffic"}]}}` +
							`]}`,
					),
				},
			},
		}

	identity :=
		d4Found020Identity()

	collector :=
		kubectlEpisodeLogCollector{
			runner:      runner,
			contextName: identity.KubectlContext,
		}

	lines, err :=
		collector.Collect(
			context.Background(),
			identity,
			start,
			end,
		)

	if err == nil {
		t.Fatalf(
			"zero runtime pods accepted with lines=%v",
			lines,
		)
	}

	if len(runner.calls) != 1 {
		t.Fatalf(
			"zero-runtime-pod case made %d kubectl calls want 1",
			len(runner.calls),
		)
	}

	want :=
		[]string{
			"get",
			"pods",
			"-n",
			identity.Namespace,
			"-l",
			"arena.aiops/owned=true",
			"--output",
			"json",
		}

	if !reflect.DeepEqual(
		runner.calls[0],
		want,
	) {
		t.Fatalf(
			"pod discovery call=%v want %v",
			runner.calls[0],
			want,
		)
	}
}
