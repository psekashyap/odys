package liveworld

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

type d4Found019FakeQuerier struct {
	series []episodeTelemetrySeries
	err    error
}

func (q d4Found019FakeQuerier) QueryRange(
	_ context.Context,
	_ prometheusRangeRequest,
) ([]episodeTelemetrySeries, error) {
	if q.err != nil {
		return nil, q.err
	}

	out := make(
		[]episodeTelemetrySeries,
		len(q.series),
	)

	copy(
		out,
		q.series,
	)

	return out, nil
}

type d4Found019RecordingRecorder struct {
	calls     int
	artifacts []episodeTelemetryArtifact
	err       error
}

func (r *d4Found019RecordingRecorder) Record(
	_ context.Context,
	artifact episodeTelemetryArtifact,
) error {
	r.calls++

	r.artifacts = append(
		r.artifacts,
		artifact,
	)

	return r.err
}

func d4Found019Identity() episodeTelemetryIdentity {
	return episodeTelemetryIdentity{
		EpisodeID: "episode-001",

		WorldBundleSHA256: strings.Repeat("a", 64),

		MaterializedBundleSHA256: strings.Repeat("b", 64),

		ExecutionBundleSHA256: strings.Repeat("c", 64),

		Namespace: "arena-episode-001",

		KubectlContext: "kind-arena-test",

		KubernetesCluster: "arena-test",

		KubeSystemUID: "11111111-1111-1111-1111-111111111111",
	}
}

func d4Found019Artifact() episodeTelemetryArtifact {
	return episodeTelemetryArtifact{
		SchemaVersion: episodeTelemetrySchemaVersion,

		CapturePhase: EpisodeCaptureFinal,

		Identity: d4Found019Identity(),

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

		CaptureStatus: "telemetry_complete",

		Series: []episodeTelemetrySeries{
			{
				Labels: map[string]string{
					"__name__": "http_requests_total",
					"service":  "orders",
					"status":   "500",
				},

				Samples: []episodeTelemetrySample{
					{
						Timestamp: "1000.000",
						Value:     "42",
					},
					{
						Timestamp: "1030.000",
						Value:     "3",
					},
				},
			},
		},
	}
}

func TestD4Found019PrometheusRangePreservesRawSamplesAndGaps(
	t *testing.T,
) {
	var requestSeen bool

	server := httptest.NewServer(
		http.HandlerFunc(
			func(
				w http.ResponseWriter,
				r *http.Request,
			) {
				requestSeen = true

				if r.URL.Path !=
					"/api/v1/query_range" {

					t.Errorf(
						"path=%q want /api/v1/query_range",
						r.URL.Path,
					)
				}

				if got :=
					r.URL.Query().Get(
						"query",
					); got !=
					"http_requests_total" {

					t.Errorf(
						"query=%q want http_requests_total",
						got,
					)
				}

				w.Header().Set(
					"Content-Type",
					"application/json",
				)

				_, _ = w.Write(
					[]byte(
						`{
							"status":"success",
							"data":{
								"resultType":"matrix",
								"result":[
									{
										"metric":{
											"__name__":"http_requests_total",
											"service":"orders",
											"status":"500"
										},
										"values":[
											[1000.000,"42"],
											[1030.000,"3"]
										]
									}
								]
							}
						}`,
					),
				)
			},
		),
	)
	defer server.Close()

	client := prometheusRangeClient{
		baseURL: server.URL,
		client:  server.Client(),
	}

	series, err := client.QueryRange(
		context.Background(),
		prometheusRangeRequest{
			Query: "http_requests_total",

			Start: time.Unix(
				990,
				0,
			).UTC(),

			End: time.Unix(
				1040,
				0,
			).UTC(),

			Step: 15 * time.Second,
		},
	)

	if err != nil {
		t.Fatalf(
			"QueryRange: %v",
			err,
		)
	}

	if !requestSeen {
		t.Fatal(
			"Prometheus request was not observed",
		)
	}

	if len(series) != 1 {
		t.Fatalf(
			"series count=%d want 1",
			len(series),
		)
	}

	wantLabels := map[string]string{
		"__name__": "http_requests_total",
		"service":  "orders",
		"status":   "500",
	}

	if !reflect.DeepEqual(
		series[0].Labels,
		wantLabels,
	) {
		t.Fatalf(
			"labels=%v want %v",
			series[0].Labels,
			wantLabels,
		)
	}

	// The requested 15-second cadence has no sample at 1015.
	// The retention layer must preserve the gap rather than
	// interpolating or manufacturing a value.
	if len(series[0].Samples) != 2 {
		t.Fatalf(
			"samples=%d want exactly returned 2",
			len(series[0].Samples),
		)
	}

	if got :=
		series[0].Samples[0]; got.Timestamp !=
		"1000.000" ||
		got.Value != "42" {

		t.Fatalf(
			"first raw sample=%+v",
			got,
		)
	}

	// 42 -> 3 deliberately looks like a counter reset.
	// Raw retention must keep the cumulative values exactly;
	// it must not turn them into rate/increase features.
	if got :=
		series[0].Samples[1]; got.Timestamp !=
		"1030.000" ||
		got.Value != "3" {

		t.Fatalf(
			"second raw sample=%+v",
			got,
		)
	}
}

func TestD4Found019PrometheusRangeRejectsInvalidSamples(
	t *testing.T,
) {
	tests := []struct {
		name   string
		values string
	}{
		{
			name:   "nan",
			values: `[[1000.0,"NaN"]]`,
		},
		{
			name:   "positive_infinity",
			values: `[[1000.0,"+Inf"]]`,
		},
		{
			name:   "negative_infinity",
			values: `[[1000.0,"-Inf"]]`,
		},
		{
			name:   "malformed_timestamp",
			values: `[["not-a-timestamp","1"]]`,
		},
		{
			name:   "malformed_value",
			values: `[[1000.0,"not-a-number"]]`,
		},
	}

	for _, tc := range tests {
		tc := tc

		t.Run(
			tc.name,
			func(t *testing.T) {
				server := httptest.NewServer(
					http.HandlerFunc(
						func(
							w http.ResponseWriter,
							_ *http.Request,
						) {
							_, _ = w.Write(
								[]byte(
									`{
										"status":"success",
										"data":{
											"resultType":"matrix",
											"result":[
												{
													"metric":{
														"__name__":"queue_retry_total",
														"service":"worker"
													},
													"values":` +
										tc.values +
										`
												}
											]
										}
									}`,
								),
							)
						},
					),
				)
				defer server.Close()

				client :=
					prometheusRangeClient{
						baseURL: server.URL,
						client:  server.Client(),
					}

				_, err := client.QueryRange(
					context.Background(),
					prometheusRangeRequest{
						Query: "queue_retry_total",

						Start: time.Unix(
							990,
							0,
						).UTC(),

						End: time.Unix(
							1010,
							0,
						).UTC(),

						Step: 15 *
							time.Second,
					},
				)

				if err == nil {
					t.Fatalf(
						"invalid sample %s accepted",
						tc.name,
					)
				}
			},
		)
	}
}

func TestD4Found019TelemetryRecorderIsCreateOnceAndCollisionSafe(
	t *testing.T,
) {
	root := t.TempDir()

	recorder := fileEpisodeTelemetryRecorder{
		root: root,
	}

	artifact := d4Found019Artifact()

	if err := recorder.Record(
		context.Background(),
		artifact,
	); err != nil {
		t.Fatalf(
			"first Record: %v",
			err,
		)
	}

	path := filepath.Join(
		root,
		"episodes",
		v7ArtifactName(t, artifact.Identity.EpisodeID, artifact.CapturePhase, "telemetry"),
	)

	firstBytes, err :=
		os.ReadFile(path)

	if err != nil {
		t.Fatalf(
			"read first telemetry artifact: %v",
			err,
		)
	}

	// Exact retry is allowed to be idempotent.
	if err := recorder.Record(
		context.Background(),
		artifact,
	); err != nil {
		t.Fatalf(
			"idempotent Record: %v",
			err,
		)
	}

	conflict :=
		d4Found019Artifact()

	conflict.Series[0].
		Samples[0].
		Value = "999"

	if err := recorder.Record(
		context.Background(),
		conflict,
	); err == nil {
		t.Fatal(
			"same episode identity accepted different telemetry bytes",
		)
	}

	afterConflict, err :=
		os.ReadFile(path)

	if err != nil {
		t.Fatalf(
			"read telemetry artifact after collision: %v",
			err,
		)
	}

	if !bytes.Equal(
		firstBytes,
		afterConflict,
	) {
		t.Fatal(
			"collision changed durable telemetry artifact",
		)
	}
}

func TestD4Found019TelemetryRecorderRejectsSymlinkRedirect(
	t *testing.T,
) {
	root := t.TempDir()

	episodes := filepath.Join(
		root,
		"episodes",
	)

	if err := os.Mkdir(
		episodes,
		0o700,
	); err != nil {
		t.Fatalf(
			"mkdir episodes: %v",
			err,
		)
	}

	external := filepath.Join(
		t.TempDir(),
		"external.json",
	)

	const sentinel = "external-sentinel\n"

	if err := os.WriteFile(
		external,
		[]byte(sentinel),
		0o600,
	); err != nil {
		t.Fatalf(
			"write external target: %v",
			err,
		)
	}

	link := filepath.Join(
		episodes,
		v7ArtifactName(t, "episode-001", EpisodeCaptureFinal, "telemetry"),
	)

	if err := os.Symlink(
		external,
		link,
	); err != nil {
		t.Fatalf(
			"create hostile symlink: %v",
			err,
		)
	}

	err := (fileEpisodeTelemetryRecorder{
		root: root,
	}).Record(
		context.Background(),
		d4Found019Artifact(),
	)

	if err == nil {
		t.Fatal(
			"preexisting telemetry symlink unexpectedly accepted",
		)
	}

	got, err := os.ReadFile(
		external,
	)

	if err != nil {
		t.Fatalf(
			"read external target: %v",
			err,
		)
	}

	if string(got) != sentinel {
		t.Fatalf(
			"external target changed: %q",
			string(got),
		)
	}
}

func TestD4Found019FinalizerRecordsIncompleteWithoutLeakingQueryError(
	t *testing.T,
) {
	const secret = "D4FOUND019-RAW-PROMETHEUS-ERROR-MUST-NOT-LEAK"

	recorder :=
		&d4Found019RecordingRecorder{}

	finalizer := episodeFinalizer{
		querier: d4Found019FakeQuerier{
			err: errors.New(
				secret,
			),
		},

		recorder: recorder,
	}

	request := episodeFinalizeRequest{
		CapturePhase: EpisodeCaptureFinal,

		Identity: d4Found019Identity(),

		Query: "http_requests_total",

		Start: time.Unix(
			1000,
			0,
		).UTC(),

		End: time.Unix(
			1100,
			0,
		).UTC(),

		Step: 15 * time.Second,
	}

	artifact, err :=
		finalizer.Finalize(
			context.Background(),
			request,
		)

	if err == nil {
		t.Fatal(
			"telemetry capture failure returned nil error",
		)
	}

	if !errors.Is(
		err,
		ErrTelemetryIncomplete,
	) {
		t.Fatalf(
			"error=%v want ErrTelemetryIncomplete",
			err,
		)
	}

	if strings.Contains(
		err.Error(),
		secret,
	) {
		t.Fatal(
			"raw Prometheus error leaked through finalization boundary",
		)
	}

	if recorder.calls != 1 {
		t.Fatalf(
			"recorder calls=%d want 1",
			recorder.calls,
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
		"telemetry_incomplete" {

		t.Fatalf(
			"capture status=%q want telemetry_incomplete",
			recorded.CaptureStatus,
		)
	}

	if recorded.IncompleteReason !=
		"query_failed" {

		t.Fatalf(
			"incomplete reason=%q want query_failed",
			recorded.IncompleteReason,
		)
	}

	if len(recorded.Series) != 0 {
		t.Fatalf(
			"incomplete artifact retained %d unqualified series",
			len(recorded.Series),
		)
	}

	if artifact.CaptureStatus !=
		recorded.CaptureStatus {

		t.Fatalf(
			"returned status=%q recorded=%q",
			artifact.CaptureStatus,
			recorded.CaptureStatus,
		)
	}
}
