package liveworld

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type d4Found020LogCollector struct {
	lines []string
	err   error
}

func (c d4Found020LogCollector) Collect(
	_ context.Context,
	_ episodeTelemetryIdentity,
	_ time.Time,
	_ time.Time,
) (episodeLogCollection, error) {
	return episodeLogCollection{Lines: append(
		[]string(nil),
		c.lines...,
	)}, c.err
}

type d4Found020LogRecorder struct {
	artifacts []episodeLogArtifact
	err       error
}

func (r *d4Found020LogRecorder) Record(
	_ context.Context,
	artifact episodeLogArtifact,
) error {
	r.artifacts = append(
		r.artifacts,
		artifact,
	)

	return r.err
}

func d4Found020RawLine(
	event string,
) string {
	return `{"event":"` +
		event +
		`","service":"orders","role":"api","version":"v1","deploy_sha":"` +
		strings.Repeat("d", 64) +
		`","request_id":"req-001","trace_id":"0123456789abcdef0123456789abcdef","span_id":"0123456789abcdef","order_id":"order-001","event_id":"event-001","decision_id":""}`
}

func d4Found020Identity() episodeTelemetryIdentity {
	return episodeTelemetryIdentity{
		EpisodeID: "episode-020",

		WorldBundleSHA256: strings.Repeat("a", 64),

		MaterializedBundleSHA256: strings.Repeat("b", 64),

		ExecutionBundleSHA256: strings.Repeat("c", 64),

		Namespace: "arena-episode-020",

		KubectlContext: "kind-arena-test",

		KubernetesCluster: "arena-test",

		KubeSystemUID: "22222222-2222-2222-2222-222222222222",
	}
}

func d4Found020Artifact(
	lines []string,
) episodeLogArtifact {
	return episodeLogArtifact{
		SchemaVersion: episodeLogSchemaVersion,

		CapturePhase: EpisodeCaptureFinal,

		Identity: d4Found020Identity(),

		WindowStart: time.Date(
			2026,
			9,
			17,
			12,
			0,
			0,
			0,
			time.UTC,
		),

		WindowEnd: time.Date(
			2026,
			9,
			17,
			12,
			5,
			0,
			0,
			time.UTC,
		),

		CaptureStatus: "logs_complete",

		RawLines: append(
			[]string(nil),
			lines...,
		),
	}
}

func TestD4Found020RawLogValidationPreservesExactLinesAndOrder(
	t *testing.T,
) {
	lines := []string{
		d4Found020RawLine(
			"request_complete",
		),
		` { "event" : "queue_consume" , "service" : "worker" , "role" : "consumer" , "version" : "v1" , "deploy_sha" : "" , "request_id" : "" , "trace_id" : "" , "span_id" : "" , "order_id" : "" , "event_id" : "event-002" , "decision_id" : "" , "queue_slot" : "primary" , "outcome" : "ok" } `,
	}

	before :=
		append(
			[]string(nil),
			lines...,
		)

	if err :=
		validateEpisodeLogLines(
			lines,
		); err != nil {

		t.Fatalf(
			"validateEpisodeLogLines: %v",
			err,
		)
	}

	if len(lines) != len(before) {
		t.Fatalf(
			"line count=%d want %d",
			len(lines),
			len(before),
		)
	}

	for index := range before {
		if lines[index] != before[index] {
			t.Fatalf(
				"raw line %d mutated:\ngot:  %q\nwant: %q",
				index,
				lines[index],
				before[index],
			)
		}
	}
}

func TestD4Found020RawLogValidationRejectsMalformedSchemaAndTruthLabels(
	t *testing.T,
) {
	valid :=
		d4Found020RawLine(
			"request_complete",
		)

	withEpisodeID :=
		strings.TrimSuffix(
			valid,
			"}",
		) +
			`,"episode_id":"episode-020"}`

	withFaultID :=
		strings.TrimSuffix(
			valid,
			"}",
		) +
			`,"fault_id":"latency-spike"}`

	missingRequestID :=
		strings.Replace(
			valid,
			`,"request_id":"req-001"`,
			"",
			1,
		)

	nonStringRequestID :=
		strings.Replace(
			valid,
			`"request_id":"req-001"`,
			`"request_id":7`,
			1,
		)

	cases := []struct {
		name string
		line string
	}{
		{
			name: "empty_line",

			line: "",
		},
		{
			name: "malformed_json",

			line: `{"event":`,
		},
		{
			name: "non_object_json",

			line: `["not","a","log","record"]`,
		},
		{
			name: "missing_required_correlation_field",

			line: missingRequestID,
		},
		{
			name: "non_string_required_field",

			line: nonStringRequestID,
		},
		{
			name: "forbidden_episode_truth_label",

			line: withEpisodeID,
		},
		{
			name: "forbidden_fault_truth_label",

			line: withFaultID,
		},
	}

	for _, testCase := range cases {
		t.Run(
			testCase.name,
			func(t *testing.T) {
				err :=
					validateEpisodeLogLines(
						[]string{
							testCase.line,
						},
					)

				if err == nil {
					t.Fatalf(
						"validation unexpectedly accepted %q",
						testCase.line,
					)
				}
			},
		)
	}
}

func TestD4Found020EpisodeLogRecorderIsCreateOnceAndCollisionSafe(
	t *testing.T,
) {
	root := t.TempDir()

	episodesDir :=
		filepath.Join(
			root,
			"episodes",
		)

	if err := os.Mkdir(
		episodesDir,
		0o700,
	); err != nil {
		t.Fatalf(
			"mkdir episodes: %v",
			err,
		)
	}

	recorder :=
		fileEpisodeLogRecorder{
			root: root,
		}

	artifact :=
		d4Found020Artifact(
			[]string{
				d4Found020RawLine(
					"request_complete",
				),
			},
		)

	if err := recorder.Record(
		context.Background(),
		artifact,
	); err != nil {
		t.Fatalf(
			"initial Record: %v",
			err,
		)
	}

	if err := recorder.Record(
		context.Background(),
		artifact,
	); err != nil {
		t.Fatalf(
			"exact replay must be idempotent: %v",
			err,
		)
	}

	collision := artifact

	collision.RawLines =
		append(
			[]string(nil),
			artifact.RawLines...,
		)

	collision.RawLines[0] =
		d4Found020RawLine(
			"downstream_call",
		)

	if err := recorder.Record(
		context.Background(),
		collision,
	); err == nil {
		t.Fatal(
			"same episode identity with different bytes was accepted",
		)
	}
}

func TestD4Found020EpisodeLogRecorderRejectsSymlinkRedirect(
	t *testing.T,
) {
	root := t.TempDir()

	episodesDir :=
		filepath.Join(
			root,
			"episodes",
		)

	if err := os.Mkdir(
		episodesDir,
		0o700,
	); err != nil {
		t.Fatalf(
			"mkdir episodes: %v",
			err,
		)
	}

	outside :=
		filepath.Join(
			t.TempDir(),
			"outside.json",
		)

	const sentinel = "D4FOUND020-OUTSIDE-MUST-NOT-CHANGE"

	if err := os.WriteFile(
		outside,
		[]byte(sentinel),
		0o600,
	); err != nil {
		t.Fatalf(
			"write outside sentinel: %v",
			err,
		)
	}

	link :=
		filepath.Join(
			episodesDir,
			v7ArtifactName(t, "episode-020", EpisodeCaptureFinal, "logs"),
		)

	if err := os.Symlink(
		outside,
		link,
	); err != nil {
		t.Fatalf(
			"create hostile symlink: %v",
			err,
		)
	}

	recorder :=
		fileEpisodeLogRecorder{
			root: root,
		}

	err :=
		recorder.Record(
			context.Background(),
			d4Found020Artifact(
				[]string{
					d4Found020RawLine(
						"request_complete",
					),
				},
			),
		)

	if err == nil {
		t.Fatal(
			"recorder followed or replaced hostile final symlink",
		)
	}

	got, readErr :=
		os.ReadFile(
			outside,
		)

	if readErr != nil {
		t.Fatalf(
			"read outside sentinel: %v",
			readErr,
		)
	}

	if string(got) != sentinel {
		t.Fatalf(
			"outside target changed: got %q want %q",
			string(got),
			sentinel,
		)
	}
}

func TestD4Found020LogFinalizerPreservesCollectedRawLines(
	t *testing.T,
) {
	lines := []string{
		d4Found020RawLine(
			"request_complete",
		),
		d4Found020RawLine(
			"downstream_call",
		),
	}

	collector :=
		d4Found020LogCollector{
			lines: append(
				[]string(nil),
				lines...,
			),
		}

	recorder :=
		&d4Found020LogRecorder{}

	start :=
		time.Date(
			2026,
			9,
			17,
			12,
			0,
			0,
			0,
			time.UTC,
		)

	end :=
		time.Date(
			2026,
			9,
			17,
			12,
			5,
			0,
			0,
			time.UTC,
		)

	finalizer :=
		episodeLogFinalizer{
			collector: collector,

			recorder: recorder,
		}

	artifact, err :=
		finalizer.Finalize(
			context.Background(),
			episodeLogFinalizeRequest{
				Identity: d4Found020Identity(),

				Start: start,

				End: end,
			},
		)

	if err != nil {
		t.Fatalf(
			"Finalize: %v",
			err,
		)
	}

	if artifact.CaptureStatus !=
		"logs_complete" {

		t.Fatalf(
			"capture status=%q want logs_complete",
			artifact.CaptureStatus,
		)
	}

	if len(artifact.RawLines) !=
		len(lines) {

		t.Fatalf(
			"raw line count=%d want %d",
			len(artifact.RawLines),
			len(lines),
		)
	}

	for i := range lines {
		if artifact.RawLines[i] !=
			lines[i] {

			t.Fatalf(
				"raw line[%d]=%q want exact %q",
				i,
				artifact.RawLines[i],
				lines[i],
			)
		}
	}

	if len(recorder.artifacts) != 1 {
		t.Fatalf(
			"recorded artifacts=%d want 1",
			len(recorder.artifacts),
		)
	}

	recorded :=
		recorder.artifacts[0]

	if recorded.CaptureStatus !=
		"logs_complete" {

		t.Fatalf(
			"recorded status=%q want logs_complete",
			recorded.CaptureStatus,
		)
	}

	if len(recorded.RawLines) !=
		len(lines) {

		t.Fatalf(
			"recorded raw line count=%d want %d",
			len(recorded.RawLines),
			len(lines),
		)
	}

	for i := range lines {
		if recorded.RawLines[i] !=
			lines[i] {

			t.Fatalf(
				"recorded line[%d]=%q want exact %q",
				i,
				recorded.RawLines[i],
				lines[i],
			)
		}
	}
}

func TestD4Found020LogFinalizerRecordsIncompleteWithoutLeakingCollectorError(
	t *testing.T,
) {
	const secret = "D4FOUND020-COLLECTOR-SECRET-MUST-NOT-LEAK"

	collector :=
		d4Found020LogCollector{
			lines: []string{
				d4Found020RawLine(
					"request_complete",
				),
			},

			err: errors.New(
				secret,
			),
		}

	recorder :=
		&d4Found020LogRecorder{}

	finalizer :=
		episodeLogFinalizer{
			collector: collector,

			recorder: recorder,
		}

	artifact, err :=
		finalizer.Finalize(
			context.Background(),
			episodeLogFinalizeRequest{
				Identity: d4Found020Identity(),

				Start: time.Date(
					2026,
					9,
					17,
					12,
					0,
					0,
					0,
					time.UTC,
				),

				End: time.Date(
					2026,
					9,
					17,
					12,
					5,
					0,
					0,
					time.UTC,
				),
			},
		)

	if !errors.Is(
		err,
		ErrEpisodeLogsIncomplete,
	) {
		t.Fatalf(
			"error=%v want ErrEpisodeLogsIncomplete",
			err,
		)
	}

	if strings.Contains(
		err.Error(),
		secret,
	) {
		t.Fatal(
			"raw collector error leaked through finalizer",
		)
	}

	if artifact.CaptureStatus !=
		"logs_incomplete" {

		t.Fatalf(
			"capture status=%q want logs_incomplete",
			artifact.CaptureStatus,
		)
	}

	if artifact.Reason !=
		"collection_failed" {

		t.Fatalf(
			"reason=%q want collection_failed",
			artifact.Reason,
		)
	}

	if len(artifact.RawLines) != 0 {
		t.Fatalf(
			"incomplete artifact retained %d unqualified raw lines",
			len(artifact.RawLines),
		)
	}

	if len(recorder.artifacts) != 1 {
		t.Fatalf(
			"recorded artifacts=%d want 1",
			len(recorder.artifacts),
		)
	}

	recorded :=
		recorder.artifacts[0]

	if recorded.CaptureStatus !=
		"logs_incomplete" {

		t.Fatalf(
			"recorded status=%q want logs_incomplete",
			recorded.CaptureStatus,
		)
	}

	if recorded.Reason !=
		"collection_failed" {

		t.Fatalf(
			"recorded reason=%q want collection_failed",
			recorded.Reason,
		)
	}

	if len(recorded.RawLines) != 0 {
		t.Fatalf(
			"recorded incomplete artifact retained %d raw lines",
			len(recorded.RawLines),
		)
	}
}
