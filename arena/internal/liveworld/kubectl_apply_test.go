package liveworld

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
)

type fakeApplyCommandRunner struct {
	args  []string
	stdin []byte

	stdout []byte
	stderr []byte
	err    error
}

func (f *fakeApplyCommandRunner) RunWithStdin(
	_ context.Context,
	stdin []byte,
	args ...string,
) (kubectlResult, error) {
	f.args = append([]string(nil), args...)
	f.stdin = append([]byte(nil), stdin...)

	return kubectlResult{
		Stdout: append([]byte(nil), f.stdout...),
		Stderr: append([]byte(nil), f.stderr...),
	}, f.err
}

func TestGate07KubectlApplyUsesExactStdinCommand(t *testing.T) {
	runner := &fakeApplyCommandRunner{}

	applier := kubectlManifestApplier{
		runner: runner,
	}

	manifest := []byte(
		"apiVersion: v1\n" +
			"kind: Namespace\n" +
			"metadata:\n" +
			"  name: arena-apply\n",
	)

	if err := applier.Apply(
		context.Background(),
		manifest,
	); err != nil {
		t.Fatalf(
			"Apply: %v",
			err,
		)
	}

	wantArgs := []string{
		"apply",
		"-f",
		"-",
	}

	if strings.Join(runner.args, "\x00") !=
		strings.Join(wantArgs, "\x00") {
		t.Fatalf(
			"kubectl args=%v want %v",
			runner.args,
			wantArgs,
		)
	}

	if !bytes.Equal(
		runner.stdin,
		manifest,
	) {
		t.Fatal(
			"manifest bytes were not passed exactly through stdin",
		)
	}
}

func TestGate07KubectlApplyRejectsEmptyManifestBeforeCommand(
	t *testing.T,
) {
	runner := &fakeApplyCommandRunner{}

	applier := kubectlManifestApplier{
		runner: runner,
	}

	if err := applier.Apply(
		context.Background(),
		nil,
	); err == nil {
		t.Fatal(
			"empty manifest stream unexpectedly accepted",
		)
	}

	if len(runner.args) != 0 {
		t.Fatalf(
			"empty manifest reached kubectl args=%v",
			runner.args,
		)
	}
}

func TestGate07KubectlApplyDoesNotLeakKubectlStderr(
	t *testing.T,
) {
	secret := "DO-NOT-LEAK-APPLY-SECRET"

	runner := &fakeApplyCommandRunner{
		stderr: []byte(secret),

		err: errors.New(
			"kubectl failed",
		),
	}

	applier := kubectlManifestApplier{
		runner: runner,
	}

	err := applier.Apply(
		context.Background(),
		[]byte(
			"apiVersion: v1\nkind: Namespace\n",
		),
	)

	if err == nil {
		t.Fatal(
			"kubectl failure unexpectedly accepted",
		)
	}

	if strings.Contains(
		err.Error(),
		secret,
	) {
		t.Fatal(
			"kubectl stderr leaked through apply error",
		)
	}
}
