package liveworld

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/materialize"
)

const (
	d22Revision = "1111111111111111111111111111111111111111"
	d22Other    = "2222222222222222222222222222222222222222"
)

type d22Verifier struct {
	calls   int
	request buildProvenanceRequest
	result  verifiedBuildProvenance
	err     error
	events  *[]string
}

func (v *d22Verifier) Verify(
	_ context.Context,
	request buildProvenanceRequest,
) (verifiedBuildProvenance, error) {
	v.calls++
	v.request = request

	if v.events != nil {
		*v.events = append(*v.events, "verify")
	}

	return v.result, v.err
}

type d22Recorder struct {
	calls    int
	artifact controlPlaneWorldArtifact
	events   *[]string
}

func (r *d22Recorder) Record(
	_ context.Context,
	artifact controlPlaneWorldArtifact,
) error {
	r.calls++
	r.artifact = artifact

	if r.events != nil {
		*r.events = append(*r.events, "artifact")
	}

	return nil
}

type d22Applier struct {
	calls  int
	events *[]string
}

func (a *d22Applier) Apply(
	_ context.Context,
	_ []byte,
) error {
	a.calls++

	if a.events != nil {
		*a.events = append(*a.events, "apply")
	}

	return nil
}

type d22Capacity struct{}

func (d22Capacity) Verify(
	_ context.Context,
	_ materialize.ClusterCapacitySpec,
) error {
	return nil
}

type d22Provisioner struct {
	calls int
}

func (p *d22Provisioner) Provision(
	_ context.Context,
	_ []byte,
	_ []minIOCredentialRequirement,
) error {
	p.calls++
	return nil
}

func d22Request() deployRequest {
	request := gate07DeployRequest()

	request.GenerationInput.GeneratorSHA = d22Revision

	image :=
		"docker.io/library/arena-runtime@" +
			gate07ArenaDigest

	request.Profile.ArenaNodeImage = image
	request.Profile.TrafficImage = image

	return request
}

func d22Valid(
	request deployRequest,
) verifiedBuildProvenance {
	return verifiedBuildProvenance{
		SchemaVersion:         "arena.build.provenance.v1",
		GeneratorRevision:     d22Revision,
		RuntimeRevision:       d22Revision,
		RuntimeImageReference: request.Profile.ArenaNodeImage,
		RuntimeImageDigest:    gate07ArenaDigest,
		VerificationStatus:    "verified",
	}
}

type d22Harness struct {
	executor    deployExecutor
	verifier    *d22Verifier
	recorder    *d22Recorder
	applier     *d22Applier
	provisioner *d22Provisioner
	events      *[]string
}

func d22New(
	result verifiedBuildProvenance,
	err error,
) d22Harness {
	events := []string{}

	verifier := &d22Verifier{
		result: result,
		err:    err,
		events: &events,
	}

	recorder := &d22Recorder{events: &events}
	applier := &d22Applier{events: &events}
	provisioner := &d22Provisioner{}

	return d22Harness{
		executor: deployExecutor{
			applier:                 applier,
			capacityVerifier:        d22Capacity{},
			artifactRecorder:        recorder,
			credentialProvisioner:   provisioner,
			buildProvenanceVerifier: verifier,
			requireBuildProvenance:  true,
		},
		verifier:    verifier,
		recorder:    recorder,
		applier:     applier,
		provisioner: provisioner,
		events:      &events,
	}
}

func d22NoSideEffects(
	t *testing.T,
	h d22Harness,
) {
	t.Helper()

	if h.recorder.calls != 0 {
		t.Fatalf("artifact calls=%d want 0", h.recorder.calls)
	}

	if h.provisioner.calls != 0 {
		t.Fatalf("credential calls=%d want 0", h.provisioner.calls)
	}

	if h.applier.calls != 0 {
		t.Fatalf("apply calls=%d want 0", h.applier.calls)
	}
}

func TestD4Found022RequiredBuildProvenanceRejectsMissingVerifierBeforeMutation(
	t *testing.T,
) {
	request := d22Request()

	h := d22New(
		d22Valid(request),
		nil,
	)

	h.executor.buildProvenanceVerifier = nil

	_, err := h.executor.Prepare(
		context.Background(),
		request,
	)

	if err == nil {
		t.Fatal(
			"Prepare succeeded without required build provenance verifier",
		)
	}

	if h.verifier.calls != 0 {
		t.Fatalf(
			"detached verifier calls=%d want 0",
			h.verifier.calls,
		)
	}

	d22NoSideEffects(t, h)

	t.Run(
		"verifier backend detail does not leak",
		func(t *testing.T) {
			const secret = "D4FOUND022-PRIVATE-INSPECTOR-DETAIL-MUST-NOT-LEAK"

			h := d22New(
				d22Valid(request),
				errors.New(secret),
			)

			_, err := h.executor.Prepare(
				context.Background(),
				request,
			)

			if err == nil {
				t.Fatal(
					"Prepare succeeded despite provenance verifier failure",
				)
			}

			if strings.Contains(
				err.Error(),
				secret,
			) {
				t.Fatalf(
					"verifier backend detail leaked: %v",
					err,
				)
			}

			if h.verifier.calls != 1 {
				t.Fatalf(
					"verifier calls=%d want 1",
					h.verifier.calls,
				)
			}

			d22NoSideEffects(t, h)
		},
	)
}

func TestD4Found022RejectsExecutionRevisionMismatchWithRuntimeBeforeMutation(
	t *testing.T,
) {
	request := d22Request()

	provenance := d22Valid(request)
	provenance.GeneratorRevision = d22Other

	h := d22New(
		provenance,
		nil,
	)

	_, err := h.executor.Prepare(
		context.Background(),
		request,
	)

	if err == nil {
		t.Fatal(
			"Prepare accepted executable source revision different from runtime revision",
		)
	}

	if h.verifier.calls != 1 {
		t.Fatalf(
			"verifier calls=%d want 1",
			h.verifier.calls,
		)
	}

	d22NoSideEffects(t, h)
}

func TestD4Found022RejectsRuntimeRevisionMismatchWithExecutionBeforeMutation(
	t *testing.T,
) {
	request := d22Request()

	provenance := d22Valid(request)
	provenance.RuntimeRevision = d22Other

	h := d22New(
		provenance,
		nil,
	)

	_, err := h.executor.Prepare(
		context.Background(),
		request,
	)

	if err == nil {
		t.Fatal(
			"Prepare accepted runtime revision different from executable source revision",
		)
	}

	if h.verifier.calls != 1 {
		t.Fatalf(
			"verifier calls=%d want 1",
			h.verifier.calls,
		)
	}

	d22NoSideEffects(t, h)
}

func TestD4Found022RejectsRuntimeDigestMismatchBeforeMutation(
	t *testing.T,
) {
	request := d22Request()

	t.Run(
		"verified digest differs from requested immutable image",
		func(t *testing.T) {
			provenance := d22Valid(request)

			provenance.RuntimeImageDigest =
				"sha256:" +
					strings.Repeat(
						"b",
						64,
					)

			h := d22New(
				provenance,
				nil,
			)

			_, err := h.executor.Prepare(
				context.Background(),
				request,
			)

			if err == nil {
				t.Fatal(
					"Prepare accepted runtime digest mismatch",
				)
			}

			if h.verifier.calls != 1 {
				t.Fatalf(
					"verifier calls=%d want 1",
					h.verifier.calls,
				)
			}

			d22NoSideEffects(t, h)
		},
	)

	t.Run(
		"traffic runtime image diverges from verified arena runtime",
		func(t *testing.T) {
			changed := request

			changed.Profile.TrafficImage =
				"docker.io/library/arena-runtime@sha256:" +
					strings.Repeat(
						"c",
						64,
					)

			h := d22New(
				d22Valid(request),
				nil,
			)

			_, err := h.executor.Prepare(
				context.Background(),
				changed,
			)

			if err == nil {
				t.Fatal(
					"Prepare accepted unverified traffic runtime image",
				)
			}

			if h.verifier.calls != 1 {
				t.Fatalf(
					"verifier calls=%d want 1",
					h.verifier.calls,
				)
			}

			d22NoSideEffects(t, h)
		},
	)
}

func TestD4Found022SuccessfulVerificationRecordsPrivateProvenance(
	t *testing.T,
) {
	request := d22Request()
	want := d22Valid(request)

	h := d22New(
		want,
		nil,
	)

	_, err := h.executor.Prepare(
		context.Background(),
		request,
	)

	if err != nil {
		t.Fatalf(
			"Prepare: %v",
			err,
		)
	}

	if h.verifier.calls != 1 {
		t.Fatalf(
			"verifier calls=%d want 1",
			h.verifier.calls,
		)
	}

	if h.recorder.calls != 1 {
		t.Fatalf(
			"private artifact calls=%d want 1",
			h.recorder.calls,
		)
	}

	if h.verifier.request.ClaimedGeneratorRevision !=
		request.GenerationInput.GeneratorSHA {

		t.Fatalf(
			"claimed generator revision=%q want %q",
			h.verifier.request.ClaimedGeneratorRevision,
			request.GenerationInput.GeneratorSHA,
		)
	}

	if h.verifier.request.RuntimeImageReference !=
		request.Profile.ArenaNodeImage {

		t.Fatalf(
			"runtime image=%q want %q",
			h.verifier.request.RuntimeImageReference,
			request.Profile.ArenaNodeImage,
		)
	}

	if h.recorder.artifact.WorldGeneratorRevision !=
		request.GenerationInput.GeneratorSHA {

		t.Fatalf(
			"recorded world generator revision=%q want %q",
			h.recorder.artifact.WorldGeneratorRevision,
			request.GenerationInput.GeneratorSHA,
		)
	}

	if h.recorder.artifact.ExecutionSourceSHA !=
		want.GeneratorRevision {

		t.Fatalf(
			"recorded execution source=%q want %q",
			h.recorder.artifact.ExecutionSourceSHA,
			want.GeneratorRevision,
		)
	}

	got := h.recorder.artifact.BuildProvenance

	if got == nil {
		t.Fatal(
			"private world artifact has no verified build provenance",
		)
	}

	if got.SchemaVersion != want.SchemaVersion ||
		got.GeneratorRevision != want.GeneratorRevision ||
		got.RuntimeRevision != want.RuntimeRevision ||
		got.RuntimeImageReference != want.RuntimeImageReference ||
		got.RuntimeImageDigest != want.RuntimeImageDigest ||
		got.VerificationStatus != want.VerificationStatus {

		t.Fatalf(
			"recorded provenance=%+v want %+v",
			*got,
			want,
		)
	}

	for service, deploySHA := range h.recorder.artifact.ServiceDeploySHA {

		if deploySHA == want.GeneratorRevision {
			t.Fatalf(
				"service %q deploy_sha aliases source revision",
				service,
			)
		}
	}

	for name, raw := range h.recorder.artifact.WorldFiles {

		if bytes.Contains(
			raw,
			[]byte("build_provenance"),
		) ||
			bytes.Contains(
				raw,
				[]byte("verification_status"),
			) {

			t.Fatalf(
				"world file %q contains build provenance truth",
				name,
			)
		}
	}

	events := strings.Join(
		*h.events,
		",",
	)

	verifyIndex := strings.Index(
		events,
		"verify",
	)

	artifactIndex := strings.Index(
		events,
		"artifact",
	)

	applyIndex := strings.Index(
		events,
		"apply",
	)

	if verifyIndex < 0 ||
		artifactIndex < 0 ||
		applyIndex < 0 ||
		verifyIndex >= artifactIndex ||
		artifactIndex >= applyIndex {

		t.Fatalf(
			"unexpected verify/artifact/apply ordering: %q",
			events,
		)
	}
}

func TestD4Found022ProductionDependenciesRequireBuildProvenance(
	t *testing.T,
) {
	dependencies :=
		productionDependencies()

	backend, ok :=
		dependencies.
			DeployBackend.(productionDeployBackend)

	if !ok {
		t.Fatalf(
			"DeployBackend=%T want productionDeployBackend",
			dependencies.DeployBackend,
		)
	}

	executor, ok :=
		backend.
			executor.(deployExecutor)

	if !ok {
		t.Fatalf(
			"deploy executor=%T want deployExecutor",
			backend.executor,
		)
	}

	if !executor.requireBuildProvenance {
		t.Fatal(
			"production deploy does not require build provenance",
		)
	}

	if executor.buildProvenanceVerifier == nil {
		t.Fatal(
			"production build provenance verifier is nil",
		)
	}
}
