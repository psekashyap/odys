package datastore

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

const minIOSeedObject = "arena:seed:hit"

type MinIOBackend struct {
	client   *minio.Client
	identity string
	bucket   string
}

func OpenMinIO(
	ctx context.Context,
	endpoint string,
	accessKey string,
	secretKey string,
	bucket string,
	poolSize int,
) (*MinIOBackend, error) {
	endpoint = strings.TrimSpace(endpoint)
	accessKey = strings.TrimSpace(accessKey)
	secretKey = strings.TrimSpace(secretKey)
	bucket = strings.TrimSpace(bucket)

	if endpoint == "" {
		return nil, fmt.Errorf(
			"minio endpoint is empty",
		)
	}

	if accessKey == "" {
		return nil, fmt.Errorf(
			"minio access key is empty",
		)
	}

	if secretKey == "" {
		return nil, fmt.Errorf(
			"minio secret key is empty",
		)
	}

	if bucket == "" {
		return nil, fmt.Errorf(
			"minio bucket is empty",
		)
	}

	if poolSize <= 0 {
		return nil, fmt.Errorf(
			"minio pool size must be > 0",
		)
	}

	baseTransport, ok :=
		http.DefaultTransport.(*http.Transport)

	if !ok {
		return nil, fmt.Errorf(
			"default HTTP transport has unexpected type",
		)
	}

	transport := baseTransport.Clone()

	transport.MaxIdleConns = poolSize
	transport.MaxIdleConnsPerHost = poolSize

	client, err := minio.New(
		endpoint,
		&minio.Options{
			Creds: credentials.NewStaticV4(
				accessKey,
				secretKey,
				"",
			),
			Secure:    false,
			Transport: transport,
		},
	)
	if err != nil {
		return nil, fmt.Errorf(
			"create minio client: %w",
			err,
		)
	}

	exists, err := client.BucketExists(
		ctx,
		bucket,
	)
	if err != nil {
		return nil, fmt.Errorf(
			"probe minio bucket: %w",
			err,
		)
	}

	if !exists {
		if err := client.MakeBucket(
			ctx,
			bucket,
			minio.MakeBucketOptions{},
		); err != nil {
			return nil, fmt.Errorf(
				"create minio bucket: %w",
				err,
			)
		}
	}

	seed := []byte("1")

	if _, err := client.PutObject(
		ctx,
		bucket,
		minIOSeedObject,
		bytes.NewReader(seed),
		int64(len(seed)),
		minio.PutObjectOptions{
			ContentType: "application/octet-stream",
		},
	); err != nil {
		return nil, fmt.Errorf(
			"prepare minio seed object: %w",
			err,
		)
	}

	return &MinIOBackend{
		client:   client,
		identity: endpoint,
		bucket:   bucket,
	}, nil
}

func (b *MinIOBackend) Kind() string {
	return "minio"
}

func (b *MinIOBackend) Identity() string {
	if b == nil {
		return ""
	}

	return b.identity
}

func (b *MinIOBackend) Query(
	context.Context,
	int,
) error {
	return fmt.Errorf(
		"query is unsupported by minio backend",
	)
}

func (b *MinIOBackend) Insert(
	context.Context,
	int,
) error {
	return fmt.Errorf(
		"insert is unsupported by minio backend",
	)
}

func (b *MinIOBackend) Get(
	ctx context.Context,
	key string,
) (bool, error) {
	found, _, err := b.GetWithSize(
		ctx,
		key,
	)

	return found, err
}

func (b *MinIOBackend) GetWithSize(
	ctx context.Context,
	key string,
) (
	bool,
	int64,
	error,
) {
	object, err := b.client.GetObject(
		ctx,
		b.bucket,
		key,
		minio.GetObjectOptions{},
	)
	if err != nil {
		return false, 0, err
	}

	defer func() {
		_ = object.Close()
	}()

	// GetObject is lazy. Consume the complete stream so this proves
	// a real object-data GET and yields the exact payload byte count.
	sizeBytes, err := io.Copy(
		io.Discard,
		object,
	)
	if err == nil {
		return true, sizeBytes, nil
	}

	response := minio.ToErrorResponse(err)

	if response.StatusCode == http.StatusNotFound ||
		response.Code == "NoSuchKey" ||
		response.Code == "NoSuchObject" {
		return false, 0, nil
	}

	return false, 0, err
}

func (b *MinIOBackend) Set(
	ctx context.Context,
	key string,
	value []byte,
) error {
	_, err := b.client.PutObject(
		ctx,
		b.bucket,
		key,
		bytes.NewReader(value),
		int64(len(value)),
		minio.PutObjectOptions{
			ContentType: "application/octet-stream",
		},
	)

	return err
}

func (b *MinIOBackend) Close() error {
	return nil
}
