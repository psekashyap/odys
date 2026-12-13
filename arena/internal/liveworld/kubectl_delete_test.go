package liveworld

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestD4BLK9KubectlManifestDeleteUsesExactStdinCommand(
	t *testing.T,
) {
	runner := &fakeApplyCommandRunner{}

	deleter := kubectlManifestDeleter{
		runner: runner,
	}

	manifest := []byte(
		"apiVersion: v1\n" +
			"kind: ConfigMap\n" +
			"metadata:\n" +
			"  name: arena-traffic\n",
	)

	if err := deleter.Delete(
		context.Background(),
		manifest,
	); err != nil {
		t.Fatalf(
			"Delete: %v",
			err,
		)
	}

	wantArgs := []string{
		"delete",
		"-f",
		"-",
		"--ignore-not-found=true",
		"--wait=false",
	}

	if strings.Join(
		runner.args,
		"\x00",
	) != strings.Join(
		wantArgs,
		"\x00",
	) {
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
			"traffic manifest bytes were not passed exactly through stdin",
		)
	}
}

func TestD4BLK9KubectlManifestDeleteRejectsEmptyManifest(
	t *testing.T,
) {
	runner := &fakeApplyCommandRunner{}

	deleter := kubectlManifestDeleter{
		runner: runner,
	}

	if err := deleter.Delete(
		context.Background(),
		nil,
	); err == nil {
		t.Fatal(
			"empty traffic manifest unexpectedly accepted",
		)
	}

	if len(runner.args) != 0 {
		t.Fatalf(
			"empty traffic manifest reached kubectl args=%v",
			runner.args,
		)
	}
}
