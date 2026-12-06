package liveworld

import (
	"context"
	"errors"
	"runtime/debug"
	"strings"
	"testing"
)

const d22AdapterRevision = "1111111111111111111111111111111111111111"

func d22BuildInfoSource(
	available bool,
	settings []debug.BuildSetting,
	calls *int,
) debugExecutableBuildIdentitySource {
	return debugExecutableBuildIdentitySource{
		readBuildInfo: func() (*debug.BuildInfo, bool) {
			*calls++

			if !available {
				return nil, false
			}

			return &debug.BuildInfo{
				Settings: settings,
			}, true
		},
	}
}

func TestD4Found022DebugBuildIdentityRejectsMissingAmbiguousOrMalformedMetadata(
	t *testing.T,
) {
	cases := []struct {
		name      string
		available bool
		settings  []debug.BuildSetting
	}{
		{
			name:      "build info unavailable",
			available: false,
		},
		{
			name:      "revision missing",
			available: true,
			settings: []debug.BuildSetting{
				{
					Key:   "vcs.modified",
					Value: "false",
				},
			},
		},
		{
			name:      "modified flag missing",
			available: true,
			settings: []debug.BuildSetting{
				{
					Key:   "vcs.revision",
					Value: d22AdapterRevision,
				},
			},
		},
		{
			name:      "duplicate revision",
			available: true,
			settings: []debug.BuildSetting{
				{
					Key:   "vcs.revision",
					Value: d22AdapterRevision,
				},
				{
					Key:   "vcs.revision",
					Value: d22AdapterRevision,
				},
				{
					Key:   "vcs.modified",
					Value: "false",
				},
			},
		},
		{
			name:      "duplicate modified flag",
			available: true,
			settings: []debug.BuildSetting{
				{
					Key:   "vcs.revision",
					Value: d22AdapterRevision,
				},
				{
					Key:   "vcs.modified",
					Value: "false",
				},
				{
					Key:   "vcs.modified",
					Value: "false",
				},
			},
		},
		{
			name:      "malformed modified flag",
			available: true,
			settings: []debug.BuildSetting{
				{
					Key:   "vcs.revision",
					Value: d22AdapterRevision,
				},
				{
					Key:   "vcs.modified",
					Value: "maybe",
				},
			},
		},
	}

	for _, tc := range cases {
		t.Run(
			tc.name,
			func(t *testing.T) {
				calls := 0

				source := d22BuildInfoSource(
					tc.available,
					tc.settings,
					&calls,
				)

				_, err := source.Read(
					context.Background(),
				)

				if err == nil {
					t.Fatal(
						"Read accepted invalid executable build metadata",
					)
				}

				if calls != 1 {
					t.Fatalf(
						"build-info reader calls=%d want 1",
						calls,
					)
				}
			},
		)
	}
}

func TestD4Found022DebugBuildIdentityReportsCleanAndDirtyState(
	t *testing.T,
) {
	cases := []struct {
		name     string
		modified string
		want     bool
	}{
		{
			name:     "clean",
			modified: "false",
			want:     false,
		},
		{
			name:     "dirty",
			modified: "true",
			want:     true,
		},
	}

	for _, tc := range cases {
		t.Run(
			tc.name,
			func(t *testing.T) {
				calls := 0

				source := d22BuildInfoSource(
					true,
					[]debug.BuildSetting{
						{
							Key:   "vcs.modified",
							Value: tc.modified,
						},
						{
							Key:   "vcs.revision",
							Value: d22AdapterRevision,
						},
					},
					&calls,
				)

				got, err := source.Read(
					context.Background(),
				)

				if err != nil {
					t.Fatalf(
						"Read: %v",
						err,
					)
				}

				if got.Revision != d22AdapterRevision {
					t.Fatalf(
						"revision=%q want %q",
						got.Revision,
						d22AdapterRevision,
					)
				}

				if got.Modified != tc.want {
					t.Fatalf(
						"modified=%v want %v",
						got.Modified,
						tc.want,
					)
				}

				if calls != 1 {
					t.Fatalf(
						"build-info reader calls=%d want 1",
						calls,
					)
				}
			},
		)
	}
}

func TestD4Found022DebugBuildIdentityHonorsCanceledContextBeforeRead(
	t *testing.T,
) {
	calls := 0

	source := d22BuildInfoSource(
		true,
		[]debug.BuildSetting{
			{
				Key:   "vcs.revision",
				Value: d22AdapterRevision,
			},
			{
				Key:   "vcs.modified",
				Value: "false",
			},
		},
		&calls,
	)

	ctx, cancel := context.WithCancel(
		context.Background(),
	)
	cancel()

	_, err := source.Read(ctx)

	if err == nil {
		t.Fatal(
			"Read accepted canceled context",
		)
	}

	if calls != 0 {
		t.Fatalf(
			"build-info reader calls=%d want 0",
			calls,
		)
	}
}

const (
	d22AdapterDigest = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

	d22AdapterRuntimeReference = "docker.io/library/arena-runtime@" +
		d22AdapterDigest

	d22AdapterSource = "https://github.com/psekashyap/odys"

	d22ValidDockerInspectJSON = `[{"Id":"` +
		d22AdapterDigest +
		`","RepoDigests":["arena-runtime@` +
		d22AdapterDigest +
		`"],"Config":{"Labels":{"org.opencontainers.image.revision":"` +
		d22AdapterRevision +
		`","org.opencontainers.image.source":"` +
		d22AdapterSource +
		`"}}}]`
)

type d22DockerInspectRunner struct {
	calls int

	reference string
	maxBytes  int64

	raw []byte
	err error
}

func (r *d22DockerInspectRunner) Inspect(
	_ context.Context,
	reference string,
	maxBytes int64,
) ([]byte, error) {
	r.calls++
	r.reference = reference
	r.maxBytes = maxBytes

	if r.err != nil {
		return nil, r.err
	}

	return append(
		[]byte(nil),
		r.raw...,
	), nil
}

func TestD4Found022DockerImageInspectorHonorsCanceledContextBeforeRunner(
	t *testing.T,
) {
	runner := &d22DockerInspectRunner{
		raw: []byte(
			d22ValidDockerInspectJSON,
		),
	}

	inspector := dockerRuntimeImageInspector{
		runner: runner,
	}

	ctx, cancel := context.WithCancel(
		context.Background(),
	)
	cancel()

	_, err := inspector.Inspect(
		ctx,
		d22AdapterRuntimeReference,
	)

	if err == nil {
		t.Fatal(
			"Inspect accepted canceled context",
		)
	}

	if runner.calls != 0 {
		t.Fatalf(
			"docker inspect runner calls=%d want 0",
			runner.calls,
		)
	}
}

func TestD4Found022DockerImageInspectorRunnerFailureIsBoundedAndNonLeaking(
	t *testing.T,
) {
	const secret = "D4FOUND022-DOCKER-RUNNER-PRIVATE-DETAIL"

	runner := &d22DockerInspectRunner{
		err: errors.New(secret),
	}

	inspector := dockerRuntimeImageInspector{
		runner: runner,
	}

	_, err := inspector.Inspect(
		context.Background(),
		d22AdapterRuntimeReference,
	)

	if err == nil {
		t.Fatal(
			"Inspect succeeded despite docker runner failure",
		)
	}

	if strings.Contains(
		err.Error(),
		secret,
	) {
		t.Fatalf(
			"docker runner detail leaked: %v",
			err,
		)
	}

	if runner.calls != 1 {
		t.Fatalf(
			"docker inspect runner calls=%d want 1",
			runner.calls,
		)
	}

	if runner.reference !=
		d22AdapterRuntimeReference {

		t.Fatalf(
			"runner reference=%q want %q",
			runner.reference,
			d22AdapterRuntimeReference,
		)
	}

	if runner.maxBytes !=
		dockerImageInspectMaxBytes {

		t.Fatalf(
			"runner max bytes=%d want %d",
			runner.maxBytes,
			dockerImageInspectMaxBytes,
		)
	}

	if runner.maxBytes <= 0 ||
		runner.maxBytes > 1024*1024 {

		t.Fatalf(
			"docker inspect output bound=%d want >0 and <=1MiB",
			runner.maxBytes,
		)
	}
}

func TestD4Found022DockerImageInspectorRequiresExactlyOneStrictDocument(
	t *testing.T,
) {
	invalid := []struct {
		name string
		raw  string
	}{
		{
			name: "malformed JSON",
			raw:  `[`,
		},
		{
			name: "object instead of array",
			raw:  `{}`,
		},
		{
			name: "empty result array",
			raw:  `[]`,
		},
		{
			name: "multiple image results",
			raw:  `[{},{}]`,
		},
		{
			name: "trailing JSON document",
			raw: d22ValidDockerInspectJSON +
				` {}`,
		},
	}

	for _, tc := range invalid {
		t.Run(
			tc.name,
			func(t *testing.T) {
				runner := &d22DockerInspectRunner{
					raw: []byte(tc.raw),
				}

				inspector := dockerRuntimeImageInspector{
					runner: runner,
				}

				_, err := inspector.Inspect(
					context.Background(),
					d22AdapterRuntimeReference,
				)

				if err == nil {
					t.Fatal(
						"Inspect accepted invalid docker inspect output",
					)
				}

				if runner.calls != 1 {
					t.Fatalf(
						"docker inspect runner calls=%d want 1",
						runner.calls,
					)
				}
			},
		)
	}

	t.Run(
		"valid single image",
		func(t *testing.T) {
			runner := &d22DockerInspectRunner{
				raw: []byte(
					d22ValidDockerInspectJSON,
				),
			}

			inspector := dockerRuntimeImageInspector{
				runner: runner,
			}

			got, err := inspector.Inspect(
				context.Background(),
				d22AdapterRuntimeReference,
			)

			if err != nil {
				t.Fatalf(
					"Inspect: %v",
					err,
				)
			}

			if runner.calls != 1 {
				t.Fatalf(
					"docker inspect runner calls=%d want 1",
					runner.calls,
				)
			}

			if got.RequestedReference !=
				d22AdapterRuntimeReference {
				t.Fatalf(
					"requested reference=%q",
					got.RequestedReference,
				)
			}

			if got.ImageID != d22AdapterDigest {
				t.Fatalf(
					"image ID=%q want %q",
					got.ImageID,
					d22AdapterDigest,
				)
			}

			if len(got.RepoDigests) != 1 ||
				got.RepoDigests[0] !=
					"arena-runtime@"+
						d22AdapterDigest {
				t.Fatalf(
					"repo digests=%v",
					got.RepoDigests,
				)
			}

			if got.OCIRevision !=
				d22AdapterRevision {
				t.Fatalf(
					"OCI revision=%q",
					got.OCIRevision,
				)
			}

			if got.OCISource !=
				d22AdapterSource {
				t.Fatalf(
					"OCI source=%q",
					got.OCISource,
				)
			}
		},
	)
}
