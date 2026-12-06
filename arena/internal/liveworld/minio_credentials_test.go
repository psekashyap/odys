package liveworld

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/worldgen"
)

type d4Found002RunnerResponse struct {
	stdout []byte
	stderr []byte
	err    error
}

type d4Found002ScriptedReader struct {
	responses []d4Found002RunnerResponse
	calls     [][]string
}

func (r *d4Found002ScriptedReader) Run(
	_ context.Context,
	args ...string,
) (kubectlResult, error) {
	r.calls = append(
		r.calls,
		append([]string(nil), args...),
	)

	if len(r.responses) == 0 {
		return kubectlResult{}, errors.New(
			"unexpected reader call",
		)
	}

	response := r.responses[0]
	r.responses = r.responses[1:]

	return kubectlResult{
		Stdout: append(
			[]byte(nil),
			response.stdout...,
		),
		Stderr: append(
			[]byte(nil),
			response.stderr...,
		),
	}, response.err
}

type d4Found002ScriptedCreator struct {
	calls [][]string
	stdin [][]byte
	errs  []error
}

func (r *d4Found002ScriptedCreator) RunWithStdin(
	_ context.Context,
	stdin []byte,
	args ...string,
) (kubectlResult, error) {
	r.calls = append(
		r.calls,
		append([]string(nil), args...),
	)

	r.stdin = append(
		r.stdin,
		append([]byte(nil), stdin...),
	)

	if len(r.errs) == 0 {
		return kubectlResult{}, nil
	}

	err := r.errs[0]
	r.errs = r.errs[1:]

	return kubectlResult{}, err
}

type d4Found002NamespaceApplier struct {
	calls [][]byte
	err   error
}

func (a *d4Found002NamespaceApplier) Apply(
	_ context.Context,
	raw []byte,
) error {
	a.calls = append(
		a.calls,
		append([]byte(nil), raw...),
	)

	return a.err
}

func d4Found002Requirement() minIOCredentialRequirement {
	return minIOCredentialRequirement{
		Namespace:  "arena-d4found002",
		SecretName: "ds-001-credentials",
		RequiredKeys: []string{
			minIOAccessKeySecretKey,
			minIOSecretKeySecretKey,
		},
	}
}

func TestD4Found002RequirementsContainOnlyContractIdentity(
	t *testing.T,
) {
	t.Parallel()

	world := worldgen.WorldSpec{
		Datastores: []worldgen.DatastoreResourceSpec{
			{
				Name: "ds-009",
				Kind: "minio",
			},
			{
				Name: "ds-002",
				Kind: "redis",
			},
			{
				Name: "ds-004",
				Kind: "minio",
			},
		},
	}

	got := minIOCredentialRequirements(
		world,
		"arena-d4found002",
	)

	wantNames := []string{
		"ds-004-credentials",
		"ds-009-credentials",
	}

	if len(got) != len(wantNames) {
		t.Fatalf(
			"requirements=%d want=%d",
			len(got),
			len(wantNames),
		)
	}

	for index, wantName := range wantNames {
		if got[index].SecretName != wantName {
			t.Fatalf(
				"requirement[%d].SecretName=%q want=%q",
				index,
				got[index].SecretName,
				wantName,
			)
		}

		if !reflect.DeepEqual(
			got[index].RequiredKeys,
			[]string{
				"access-key",
				"secret-key",
			},
		) {
			t.Fatalf(
				"unexpected key contract: %+v",
				got[index].RequiredKeys,
			)
		}
	}
}

func TestD4Found002ExistingValidSecretIsReused(
	t *testing.T,
) {
	t.Parallel()

	reader := &d4Found002ScriptedReader{
		responses: []d4Found002RunnerResponse{
			{
				stdout: []byte(
					"secret/ds-001-credentials\n",
				),
			},
			{
				stdout: []byte(
					"access-key=40\nsecret-key=96\n",
				),
			},
		},
	}

	creator := &d4Found002ScriptedCreator{}
	applier := &d4Found002NamespaceApplier{}

	err := (kubectlMinIOCredentialProvisioner{
		reader:  reader,
		creator: creator,
		applier: applier,
		random: bytes.NewReader(
			bytes.Repeat(
				[]byte{0x44},
				128,
			),
		),
	}).Provision(
		context.Background(),
		[]byte(
			"apiVersion: v1\nkind: Namespace\n",
		),
		[]minIOCredentialRequirement{
			d4Found002Requirement(),
		},
	)

	if err != nil {
		t.Fatalf(
			"Provision: %v",
			err,
		)
	}

	if len(creator.calls) != 0 {
		t.Fatalf(
			"existing valid Secret was rewritten; creates=%d",
			len(creator.calls),
		)
	}

	if len(applier.calls) != 1 {
		t.Fatalf(
			"namespace prepare calls=%d want=1",
			len(applier.calls),
		)
	}
}

func TestD4Found002MissingSecretCreatedByExactStdinCommand(
	t *testing.T,
) {
	t.Parallel()

	reader := &d4Found002ScriptedReader{
		responses: []d4Found002RunnerResponse{
			{
				stdout: nil,
			},
		},
	}

	creator := &d4Found002ScriptedCreator{}
	applier := &d4Found002NamespaceApplier{}

	err := (kubectlMinIOCredentialProvisioner{
		reader:  reader,
		creator: creator,
		applier: applier,
		random: bytes.NewReader(
			bytes.Repeat(
				[]byte{0x53},
				128,
			),
		),
	}).Provision(
		context.Background(),
		[]byte(
			"apiVersion: v1\nkind: Namespace\n",
		),
		[]minIOCredentialRequirement{
			d4Found002Requirement(),
		},
	)

	if err != nil {
		t.Fatalf(
			"Provision: %v",
			err,
		)
	}

	if len(creator.calls) != 1 {
		t.Fatalf(
			"create calls=%d want=1",
			len(creator.calls),
		)
	}

	wantArgs := []string{
		"-n",
		"arena-d4found002",
		"create",
		"-f",
		"-",
	}

	if !reflect.DeepEqual(
		creator.calls[0],
		wantArgs,
	) {
		t.Fatalf(
			"creator args=%v want=%v",
			creator.calls[0],
			wantArgs,
		)
	}

	raw := string(creator.stdin[0])

	if !strings.Contains(
		raw,
		"kind: Secret",
	) ||
		!strings.Contains(
			raw,
			"access-key:",
		) ||
		!strings.Contains(
			raw,
			"secret-key:",
		) {
		t.Fatal(
			"stdin Secret manifest lacks required contract",
		)
	}
}

func TestD4Found002MalformedExistingSecretFailsClosed(
	t *testing.T,
) {
	t.Parallel()

	tests := []struct {
		name   string
		output string
	}{
		{
			name:   "missing-secret-key",
			output: "access-key=40\n",
		},
		{
			name:   "empty-secret-key",
			output: "access-key=40\nsecret-key=0\n",
		},
		{
			name:   "malformed-metadata",
			output: "access-key\nsecret-key=96\n",
		},
	}

	for _, test := range tests {
		test := test

		t.Run(
			test.name,
			func(t *testing.T) {
				t.Parallel()

				reader :=
					&d4Found002ScriptedReader{
						responses: []d4Found002RunnerResponse{
							{
								stdout: []byte(
									"secret/ds-001-credentials\n",
								),
							},
							{
								stdout: []byte(
									test.output,
								),
							},
						},
					}

				creator :=
					&d4Found002ScriptedCreator{}

				err := (kubectlMinIOCredentialProvisioner{
					reader:  reader,
					creator: creator,
					applier: &d4Found002NamespaceApplier{},
				}).Provision(
					context.Background(),
					[]byte(
						"apiVersion: v1\nkind: Namespace\n",
					),
					[]minIOCredentialRequirement{
						d4Found002Requirement(),
					},
				)

				if err == nil {
					t.Fatal(
						"malformed Secret unexpectedly accepted",
					)
				}

				if len(creator.calls) != 0 {
					t.Fatal(
						"malformed Secret was overwritten",
					)
				}
			},
		)
	}
}

func TestD4Found002CreateRaceReusesWinner(
	t *testing.T,
) {
	t.Parallel()

	reader := &d4Found002ScriptedReader{
		responses: []d4Found002RunnerResponse{
			{
				stdout: nil,
			},
			{
				stdout: []byte(
					"secret/ds-001-credentials\n",
				),
			},
			{
				stdout: []byte(
					"access-key=40\nsecret-key=96\n",
				),
			},
		},
	}

	creator := &d4Found002ScriptedCreator{
		errs: []error{
			errors.New(
				"concurrent create lost",
			),
		},
	}

	err := (kubectlMinIOCredentialProvisioner{
		reader:  reader,
		creator: creator,
		applier: &d4Found002NamespaceApplier{},
		random: bytes.NewReader(
			bytes.Repeat(
				[]byte{0x22},
				128,
			),
		),
	}).Provision(
		context.Background(),
		[]byte(
			"apiVersion: v1\nkind: Namespace\n",
		),
		[]minIOCredentialRequirement{
			d4Found002Requirement(),
		},
	)

	if err != nil {
		t.Fatalf(
			"race winner reuse rejected: %v",
			err,
		)
	}
}

func TestD4Found002ErrorsDoNotLeakKubectlDiagnostics(
	t *testing.T,
) {
	t.Parallel()

	marker :=
		"DO-NOT-LEAK-CREDENTIAL-MARKER"

	reader := &d4Found002ScriptedReader{
		responses: []d4Found002RunnerResponse{
			{
				stderr: []byte(marker),
				err: errors.New(
					"kubectl failed " + marker,
				),
			},
		},
	}

	err := (kubectlMinIOCredentialProvisioner{
		reader:  reader,
		creator: &d4Found002ScriptedCreator{},
		applier: &d4Found002NamespaceApplier{},
	}).Provision(
		context.Background(),
		[]byte(
			"apiVersion: v1\nkind: Namespace\n",
		),
		[]minIOCredentialRequirement{
			d4Found002Requirement(),
		},
	)

	if err == nil {
		t.Fatal(
			"kubectl failure unexpectedly accepted",
		)
	}

	if strings.Contains(
		err.Error(),
		marker,
	) {
		t.Fatal(
			"kubectl diagnostics leaked through error",
		)
	}
}

func TestD4Found002ReadRunnerCanRequireExplicitContext(
	t *testing.T,
) {
	t.Parallel()

	_, err := (execKubectlRunner{
		binary:                 "kubectl",
		requireExplicitContext: true,
	}).Run(
		context.Background(),
		"get",
		"pods",
	)

	if err == nil ||
		!strings.Contains(
			err.Error(),
			"explicit kubectl context is required",
		) {
		t.Fatalf(
			"ambient-context guard error=%v",
			err,
		)
	}
}

func TestD4Found002StdinRunnerCanRequireExplicitContext(
	t *testing.T,
) {
	t.Parallel()

	_, err := (execKubectlStdinRunner{
		binary:                 "kubectl",
		requireExplicitContext: true,
	}).RunWithStdin(
		context.Background(),
		[]byte("apiVersion: v1\n"),
		"apply",
		"-f",
		"-",
	)

	if err == nil ||
		!strings.Contains(
			err.Error(),
			"explicit kubectl context is required",
		) {
		t.Fatalf(
			"ambient-context guard error=%v",
			err,
		)
	}
}
