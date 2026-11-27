package datastore

import (
	"bytes"
	"context"
	"io"
	"os"
	"testing"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/psekashyap/odys/arena/internal/config"
)

func TestMinIOBackendIntegration(
	t *testing.T,
) {
	if os.Getenv(
		"ARENA_MINIO_INTEGRATION",
	) != "1" {
		t.Skip(
			"set ARENA_MINIO_INTEGRATION=1 for live MinIO test",
		)
	}

	cfg := config.Config{
		Datastores: map[string]config.DatastoreConfig{
			"object_main": {
				Kind:         "minio",
				AddrEnv:      "TEST_MINIO_ADDR",
				AccessKeyEnv: "TEST_MINIO_ACCESS_KEY",
				SecretKeyEnv: "TEST_MINIO_SECRET_KEY",
				Bucket:       "arena-i1b2",
				Pool:         4,
			},
		},
	}

	ctx, cancel := context.WithTimeout(
		context.Background(),
		30*time.Second,
	)
	defer cancel()

	backends, err := OpenConfiguredBackends(
		ctx,
		cfg,
	)
	if err != nil {
		t.Fatalf(
			"open configured MinIO backend: %v",
			err,
		)
	}

	defer func() {
		if err := CloseBackends(
			backends,
		); err != nil {
			t.Errorf(
				"close MinIO backend: %v",
				err,
			)
		}
	}()

	backend, ok := backends["object_main"]
	if !ok || backend == nil {
		t.Fatal(
			"object_main backend was not opened",
		)
	}

	if got := backend.Kind(); got != "minio" {
		t.Fatalf(
			"backend kind=%q want minio",
			got,
		)
	}

	// OpenMinIO creates the bucket and seeds this object.
	found, err := backend.Get(
		ctx,
		minIOSeedObject,
	)
	if err != nil {
		t.Fatalf(
			"GET seeded object: %v",
			err,
		)
	}

	if !found {
		t.Fatal(
			"seeded object was not found",
		)
	}

	// Missing-object semantics must be authoritative.
	found, err = backend.Get(
		ctx,
		"arena:i1b2:definitely-missing",
	)
	if err != nil {
		t.Fatalf(
			"GET missing object: %v",
			err,
		)
	}

	if found {
		t.Fatal(
			"missing object incorrectly reported found",
		)
	}

	key := "arena:i1b2:put-get"
	payload := []byte(
		"arena-minio-i1b2-payload",
	)

	if err := backend.Set(
		ctx,
		key,
		payload,
	); err != nil {
		t.Fatalf(
			"PUT object: %v",
			err,
		)
	}

	found, err = backend.Get(
		ctx,
		key,
	)
	if err != nil {
		t.Fatalf(
			"GET written object: %v",
			err,
		)
	}

	if !found {
		t.Fatal(
			"written object was not found",
		)
	}

	// Independent byte-level verification proves Set wrote the
	// intended payload rather than merely creating an object key.
	minioBackend, ok :=
		backend.(*MinIOBackend)

	if !ok {
		t.Fatalf(
			"backend concrete type=%T want *MinIOBackend",
			backend,
		)
	}

	object, err := minioBackend.client.GetObject(
		ctx,
		minioBackend.bucket,
		key,
		minio.GetObjectOptions{},
	)
	if err != nil {
		t.Fatalf(
			"independent GET object: %v",
			err,
		)
	}
	defer func() {
		_ = object.Close()
	}()

	got, err := io.ReadAll(object)
	if err != nil {
		t.Fatalf(
			"read independent GET body: %v",
			err,
		)
	}

	if !bytes.Equal(
		got,
		payload,
	) {
		t.Fatalf(
			"object payload=%q want=%q",
			got,
			payload,
		)
	}
}
