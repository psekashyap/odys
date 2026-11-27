package datastore

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/telemetry"
)

const (
	b10I4A2Ref = "ds-private-minio-payments"

	b10I4A2Identity = "minio.private.internal:9000"

	b10I4A2Bucket = "bucket-private-payments"
)

type b10I4A2SizedBackend struct {
	getFound bool
	getSize  int64
	getErr   error

	lastGetKey string
	lastSetKey string
	setPayload []byte
}

func (b *b10I4A2SizedBackend) Kind() string {
	return "minio"
}

func (b *b10I4A2SizedBackend) Identity() string {
	return b10I4A2Identity
}

func (b *b10I4A2SizedBackend) Query(
	context.Context,
	int,
) error {
	return errors.New(
		"query unsupported in B10-I4A2 backend",
	)
}

func (b *b10I4A2SizedBackend) Insert(
	context.Context,
	int,
) error {
	return errors.New(
		"insert unsupported in B10-I4A2 backend",
	)
}

func (b *b10I4A2SizedBackend) Get(
	ctx context.Context,
	key string,
) (bool, error) {
	found, _, err := b.GetWithSize(
		ctx,
		key,
	)

	return found, err
}

func (b *b10I4A2SizedBackend) GetWithSize(
	_ context.Context,
	key string,
) (
	bool,
	int64,
	error,
) {
	b.lastGetKey = key

	if b.getErr != nil {
		return false, 0, b.getErr
	}

	return b.getFound, b.getSize, nil
}

func (b *b10I4A2SizedBackend) Set(
	_ context.Context,
	key string,
	value []byte,
) error {
	b.lastSetKey = key

	b.setPayload = append(
		[]byte(nil),
		value...,
	)

	return nil
}

func (b *b10I4A2SizedBackend) Close() error {
	return nil
}

func b10I4A2Config(
	ops []config.DatastoreOp,
) config.Config {
	return config.Config{
		Service: config.ServiceConfig{
			Name:      "svc-b10-minio",
			Role:      "mid",
			Version:   "v1",
			DeploySHA: "sha-b10-i4a2",
		},
		Server: config.ServerConfig{
			Port:          8080,
			MaxConcurrent: 10,
		},
		Endpoints: []config.EndpointConfig{
			{
				Path:      "/work",
				Weight:    1,
				Datastore: ops,
			},
		},
		Datastores: map[string]config.DatastoreConfig{
			b10I4A2Ref: {
				Kind:         "minio",
				AddrEnv:      "B10_MINIO_ADDR",
				AccessKeyEnv: "B10_MINIO_ACCESS_KEY",
				SecretKeyEnv: "B10_MINIO_SECRET_KEY",
				Bucket:       b10I4A2Bucket,
				Pool:         2,
			},
		},
	}
}

func b10I4A2Executor(
	t *testing.T,
	backend *b10I4A2SizedBackend,
	ops []config.DatastoreOp,
) (
	*Executor,
	*telemetry.Metrics,
) {
	t.Helper()

	cfg := b10I4A2Config(ops)

	executor, err := NewExecutor(
		cfg,
		map[string]Backend{
			b10I4A2Ref: backend,
		},
		config.NewSampler(4402),
	)
	if err != nil {
		t.Fatal(err)
	}

	metrics, err :=
		telemetry.NewMetrics(
			cfg.Service.Name,
		)
	if err != nil {
		t.Fatal(err)
	}

	executor.SetMetrics(metrics)

	return executor, metrics
}

func b10I4A2Scrape(
	t *testing.T,
	metrics *telemetry.Metrics,
) string {
	t.Helper()

	req := httptest.NewRequest(
		http.MethodGet,
		"/metrics",
		nil,
	)

	rec := httptest.NewRecorder()

	metrics.Handler().ServeHTTP(
		rec,
		req,
	)

	if rec.Code != http.StatusOK {
		t.Fatalf(
			"metrics status=%d body=%q",
			rec.Code,
			rec.Body.String(),
		)
	}

	return rec.Body.String()
}

func b10I4A2MetricLine(
	body string,
	prefix string,
) string {
	for _, line := range strings.Split(
		body,
		"\n",
	) {
		if strings.HasPrefix(
			line,
			prefix,
		) {
			return line
		}
	}

	return ""
}

func b10I4A2AssertLabels(
	t *testing.T,
	line string,
	op string,
) {
	t.Helper()

	for _, expected := range []string{
		`datastore_slot="d0"`,
		`kind="minio"`,
		`op="` + op + `"`,
		`service="svc-b10-minio"`,
	} {
		if !strings.Contains(
			line,
			expected,
		) {
			t.Fatalf(
				"metric missing %q: %q",
				expected,
				line,
			)
		}
	}
}

func b10I4A2AssertNoPrivateIdentity(
	t *testing.T,
	body string,
	extra ...string,
) {
	t.Helper()

	forbidden := []string{
		b10I4A2Ref,
		b10I4A2Identity,
		b10I4A2Bucket,
	}

	forbidden = append(
		forbidden,
		extra...,
	)

	for _, value := range forbidden {
		if value == "" {
			continue
		}

		if strings.Contains(
			body,
			value,
		) {
			t.Fatalf(
				"metrics leaked private identity %q",
				value,
			)
		}
	}
}

func TestB10I4A2MinIOGetRecordsExactObjectSize(
	t *testing.T,
) {
	backend := &b10I4A2SizedBackend{
		getFound: true,
		getSize:  37,
	}

	executor, metrics :=
		b10I4A2Executor(
			t,
			backend,
			[]config.DatastoreOp{
				{
					Ref: b10I4A2Ref,
					Op:  "get",
					Rows: config.Dist{
						Kind:  "fixed",
						Value: 1,
					},
					CostMs: config.Dist{
						Kind:  "fixed",
						Value: 0,
					},
					HitRatio: 1,
				},
			},
		)

	if err := executor.Execute(
		context.Background(),
		0,
		b10I4A2Config(
			[]config.DatastoreOp{
				{
					Ref: b10I4A2Ref,
					Op:  "get",
					Rows: config.Dist{
						Kind:  "fixed",
						Value: 1,
					},
					CostMs: config.Dist{
						Kind:  "fixed",
						Value: 0,
					},
					HitRatio: 1,
				},
			},
		).Endpoints[0].Datastore,
	); err != nil {
		t.Fatal(err)
	}

	if backend.lastGetKey !=
		minIOSeedObject {
		t.Fatalf(
			"GET key=%q want=%q",
			backend.lastGetKey,
			minIOSeedObject,
		)
	}

	body := b10I4A2Scrape(
		t,
		metrics,
	)

	count := b10I4A2MetricLine(
		body,
		"datastore_object_size_bytes_count{",
	)

	sum := b10I4A2MetricLine(
		body,
		"datastore_object_size_bytes_sum{",
	)

	b10I4A2AssertLabels(
		t,
		count,
		"get",
	)

	b10I4A2AssertLabels(
		t,
		sum,
		"get",
	)

	if !strings.Contains(
		count,
		"} 1",
	) {
		t.Fatalf(
			"GET object-size count=%q want 1",
			count,
		)
	}

	if !strings.Contains(
		sum,
		"} 37",
	) {
		t.Fatalf(
			"GET object-size sum=%q want 37",
			sum,
		)
	}

	b10I4A2AssertNoPrivateIdentity(
		t,
		body,
		backend.lastGetKey,
	)
}

func TestB10I4A2MinIOSetRecordsExactPayloadSize(
	t *testing.T,
) {
	backend :=
		&b10I4A2SizedBackend{}

	ops := []config.DatastoreOp{
		{
			Ref: b10I4A2Ref,
			Op:  "set",
			Rows: config.Dist{
				Kind:  "fixed",
				Value: 1,
			},
			CostMs: config.Dist{
				Kind:  "fixed",
				Value: 0,
			},
		},
	}

	executor, metrics :=
		b10I4A2Executor(
			t,
			backend,
			ops,
		)

	if err := executor.Execute(
		context.Background(),
		0,
		ops,
	); err != nil {
		t.Fatal(err)
	}

	if string(backend.setPayload) != "1" {
		t.Fatalf(
			"SET payload=%q want %q",
			string(backend.setPayload),
			"1",
		)
	}

	if backend.lastSetKey !=
		"arena:set:d0" {
		t.Fatalf(
			"SET key=%q want arena:set:d0",
			backend.lastSetKey,
		)
	}

	body := b10I4A2Scrape(
		t,
		metrics,
	)

	count := b10I4A2MetricLine(
		body,
		"datastore_object_size_bytes_count{",
	)

	sum := b10I4A2MetricLine(
		body,
		"datastore_object_size_bytes_sum{",
	)

	b10I4A2AssertLabels(
		t,
		count,
		"set",
	)

	b10I4A2AssertLabels(
		t,
		sum,
		"set",
	)

	if !strings.Contains(
		count,
		"} 1",
	) {
		t.Fatalf(
			"SET object-size count=%q want 1",
			count,
		)
	}

	if !strings.Contains(
		sum,
		"} 1",
	) {
		t.Fatalf(
			"SET object-size sum=%q want 1",
			sum,
		)
	}

	b10I4A2AssertNoPrivateIdentity(
		t,
		body,
		backend.lastSetKey,
	)
}

func TestB10I4A2ZeroLengthObjectStillRecordsSample(
	t *testing.T,
) {
	backend := &b10I4A2SizedBackend{
		getFound: true,
		getSize:  0,
	}

	ops := []config.DatastoreOp{
		{
			Ref: b10I4A2Ref,
			Op:  "get",
			Rows: config.Dist{
				Kind:  "fixed",
				Value: 1,
			},
			CostMs: config.Dist{
				Kind:  "fixed",
				Value: 0,
			},
			HitRatio: 1,
		},
	}

	executor, metrics :=
		b10I4A2Executor(
			t,
			backend,
			ops,
		)

	if err := executor.Execute(
		context.Background(),
		0,
		ops,
	); err != nil {
		t.Fatal(err)
	}

	body := b10I4A2Scrape(
		t,
		metrics,
	)

	count := b10I4A2MetricLine(
		body,
		"datastore_object_size_bytes_count{",
	)

	sum := b10I4A2MetricLine(
		body,
		"datastore_object_size_bytes_sum{",
	)

	if !strings.Contains(
		count,
		"} 1",
	) {
		t.Fatalf(
			"zero-byte GET count=%q want 1",
			count,
		)
	}

	if !strings.Contains(
		sum,
		"} 0",
	) {
		t.Fatalf(
			"zero-byte GET sum=%q want 0",
			sum,
		)
	}

	b10I4A2AssertNoPrivateIdentity(
		t,
		body,
		backend.lastGetKey,
	)
}

func TestB10I4A2MissingObjectEmitsNoSizeSample(
	t *testing.T,
) {
	backend := &b10I4A2SizedBackend{
		getFound: false,
		getSize:  0,
	}

	ops := []config.DatastoreOp{
		{
			Ref: b10I4A2Ref,
			Op:  "get",
			Rows: config.Dist{
				Kind:  "fixed",
				Value: 1,
			},
			CostMs: config.Dist{
				Kind:  "fixed",
				Value: 0,
			},
			HitRatio: 1,
		},
	}

	executor, metrics :=
		b10I4A2Executor(
			t,
			backend,
			ops,
		)

	if err := executor.Execute(
		context.Background(),
		0,
		ops,
	); err != nil {
		t.Fatal(err)
	}

	body := b10I4A2Scrape(
		t,
		metrics,
	)

	if strings.Contains(
		body,
		"datastore_object_size_bytes_count{",
	) {
		t.Fatalf(
			"missing object unexpectedly emitted size sample:\n%s",
			body,
		)
	}

	b10I4A2AssertNoPrivateIdentity(
		t,
		body,
		backend.lastGetKey,
	)
}

func TestB10I4A2FailedGetEmitsNoSizeSample(
	t *testing.T,
) {
	backend := &b10I4A2SizedBackend{
		getErr: errors.New(
			"synthetic private MinIO read failure",
		),
	}

	ops := []config.DatastoreOp{
		{
			Ref: b10I4A2Ref,
			Op:  "get",
			Rows: config.Dist{
				Kind:  "fixed",
				Value: 1,
			},
			CostMs: config.Dist{
				Kind:  "fixed",
				Value: 0,
			},
			HitRatio: 1,
		},
	}

	executor, metrics :=
		b10I4A2Executor(
			t,
			backend,
			ops,
		)

	err := executor.Execute(
		context.Background(),
		0,
		ops,
	)

	if err == nil {
		t.Fatal(
			"failed MinIO GET unexpectedly succeeded",
		)
	}

	body := b10I4A2Scrape(
		t,
		metrics,
	)

	if strings.Contains(
		body,
		"datastore_object_size_bytes_count{",
	) {
		t.Fatalf(
			"failed GET unexpectedly emitted size sample:\n%s",
			body,
		)
	}

	b10I4A2AssertNoPrivateIdentity(
		t,
		body,
		backend.lastGetKey,
	)
}
