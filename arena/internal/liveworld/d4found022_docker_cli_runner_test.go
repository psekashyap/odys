package liveworld

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
)

const (
	d22DockerCLIReference = "docker.io/library/arena-runtime@" +
		"sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

	d22DockerCLISecret = "D4FOUND022-DOCKER-CLI-PRIVATE-DETAIL"
)

type d22DockerCLICapture struct {
	calls int
	name  string
	args  []string
}

func d22DockerCLICommandFactory(
	capture *d22DockerCLICapture,
	stdout string,
	stderr string,
	exitCode int,
) func(
	context.Context,
	string,
	...string,
) *exec.Cmd {
	return func(
		ctx context.Context,
		name string,
		args ...string,
	) *exec.Cmd {
		capture.calls++
		capture.name = name
		capture.args = append(
			[]string(nil),
			args...,
		)

		cmd := exec.CommandContext(
			ctx,
			os.Args[0],
			"-test.run=^TestD4Found022DockerCLIHelperProcess$",
		)

		cmd.Env = append(
			os.Environ(),
			"D4FOUND022_DOCKER_HELPER=1",
			"D4FOUND022_DOCKER_STDOUT="+stdout,
			"D4FOUND022_DOCKER_STDERR="+stderr,
			fmt.Sprintf(
				"D4FOUND022_DOCKER_EXIT=%d",
				exitCode,
			),
		)

		return cmd
	}
}

func TestD4Found022DockerCLIHelperProcess(
	t *testing.T,
) {
	if os.Getenv(
		"D4FOUND022_DOCKER_HELPER",
	) != "1" {
		return
	}

	_, _ = fmt.Fprint(
		os.Stdout,
		os.Getenv(
			"D4FOUND022_DOCKER_STDOUT",
		),
	)

	_, _ = fmt.Fprint(
		os.Stderr,
		os.Getenv(
			"D4FOUND022_DOCKER_STDERR",
		),
	)

	exitCode, err := strconv.Atoi(
		os.Getenv(
			"D4FOUND022_DOCKER_EXIT",
		),
	)
	if err != nil {
		os.Exit(97)
	}

	os.Exit(exitCode)
}

func TestD4Found022DockerCLIImageInspectRunnerUsesExactDirectInvocation(
	t *testing.T,
) {
	const stdout = `[{"Id":"sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}]`

	capture := &d22DockerCLICapture{}

	runner := dockerCLIImageInspectRunner{
		commandContext: d22DockerCLICommandFactory(
			capture,
			stdout,
			"",
			0,
		),
	}

	got, err := runner.Inspect(
		context.Background(),
		d22DockerCLIReference,
		4096,
	)

	if err != nil {
		t.Fatalf(
			"Inspect: %v",
			err,
		)
	}

	if string(got) != stdout {
		t.Fatalf(
			"stdout=%q want %q",
			string(got),
			stdout,
		)
	}

	if capture.calls != 1 {
		t.Fatalf(
			"command factory calls=%d want 1",
			capture.calls,
		)
	}

	if capture.name != "docker" {
		t.Fatalf(
			"command=%q want docker",
			capture.name,
		)
	}

	if len(capture.args) != 3 {
		t.Fatalf(
			"args=%v want exactly 3 arguments",
			capture.args,
		)
	}

	if capture.args[0] != "image" ||
		capture.args[1] != "inspect" ||
		capture.args[2] !=
			d22DockerCLIReference {

		t.Fatalf(
			"docker argv=%v",
			capture.args,
		)
	}
}

func TestD4Found022DockerCLIImageInspectRunnerRejectsInvalidContextBeforeCommand(
	t *testing.T,
) {
	t.Run(
		"nil context",
		func(t *testing.T) {
			capture := &d22DockerCLICapture{}

			runner := dockerCLIImageInspectRunner{
				commandContext: d22DockerCLICommandFactory(
					capture,
					"",
					"",
					0,
				),
			}

			_, err := runner.Inspect(
				nil,
				d22DockerCLIReference,
				4096,
			)

			if err == nil {
				t.Fatal(
					"Inspect accepted nil context",
				)
			}

			if capture.calls != 0 {
				t.Fatalf(
					"command factory calls=%d want 0",
					capture.calls,
				)
			}
		},
	)

	t.Run(
		"already canceled context",
		func(t *testing.T) {
			capture := &d22DockerCLICapture{}

			runner := dockerCLIImageInspectRunner{
				commandContext: d22DockerCLICommandFactory(
					capture,
					"",
					"",
					0,
				),
			}

			ctx, cancel := context.WithCancel(
				context.Background(),
			)
			cancel()

			_, err := runner.Inspect(
				ctx,
				d22DockerCLIReference,
				4096,
			)

			if err == nil {
				t.Fatal(
					"Inspect accepted canceled context",
				)
			}

			if capture.calls != 0 {
				t.Fatalf(
					"command factory calls=%d want 0",
					capture.calls,
				)
			}
		},
	)
}

func TestD4Found022DockerCLIImageInspectRunnerNonzeroExitDoesNotLeak(
	t *testing.T,
) {
	const (
		privateStdout = "D4FOUND022-PRIVATE-STDOUT"

		privateStderr = "D4FOUND022-PRIVATE-STDERR"
	)

	capture := &d22DockerCLICapture{}

	runner := dockerCLIImageInspectRunner{
		commandContext: d22DockerCLICommandFactory(
			capture,
			privateStdout,
			privateStderr,
			23,
		),
	}

	got, err := runner.Inspect(
		context.Background(),
		d22DockerCLIReference,
		4096,
	)

	if err == nil {
		t.Fatal(
			"Inspect succeeded despite nonzero docker exit",
		)
	}

	if len(got) != 0 {
		t.Fatalf(
			"Inspect returned %d bytes on failed docker command want 0",
			len(got),
		)
	}

	if strings.Contains(
		err.Error(),
		privateStdout,
	) {
		t.Fatalf(
			"docker stdout leaked through error: %v",
			err,
		)
	}

	if strings.Contains(
		err.Error(),
		privateStderr,
	) {
		t.Fatalf(
			"docker stderr leaked through error: %v",
			err,
		)
	}

	if capture.calls != 1 {
		t.Fatalf(
			"command factory calls=%d want 1",
			capture.calls,
		)
	}
}

func TestD4Found022DockerCLIImageInspectRunnerEnforcesOutputBound(
	t *testing.T,
) {
	t.Run(
		"invalid zero bound rejected before command",
		func(t *testing.T) {
			capture := &d22DockerCLICapture{}

			runner := dockerCLIImageInspectRunner{
				commandContext: d22DockerCLICommandFactory(
					capture,
					"",
					"",
					0,
				),
			}

			_, err := runner.Inspect(
				context.Background(),
				d22DockerCLIReference,
				0,
			)

			if err == nil {
				t.Fatal(
					"Inspect accepted zero output bound",
				)
			}

			if capture.calls != 0 {
				t.Fatalf(
					"command factory calls=%d want 0",
					capture.calls,
				)
			}
		},
	)

	t.Run(
		"invalid negative bound rejected before command",
		func(t *testing.T) {
			capture := &d22DockerCLICapture{}

			runner := dockerCLIImageInspectRunner{
				commandContext: d22DockerCLICommandFactory(
					capture,
					"",
					"",
					0,
				),
			}

			_, err := runner.Inspect(
				context.Background(),
				d22DockerCLIReference,
				-1,
			)

			if err == nil {
				t.Fatal(
					"Inspect accepted negative output bound",
				)
			}

			if capture.calls != 0 {
				t.Fatalf(
					"command factory calls=%d want 0",
					capture.calls,
				)
			}
		},
	)

	t.Run(
		"exact bound succeeds",
		func(t *testing.T) {
			capture := &d22DockerCLICapture{}

			runner := dockerCLIImageInspectRunner{
				commandContext: d22DockerCLICommandFactory(
					capture,
					"ABCD",
					"",
					0,
				),
			}

			got, err := runner.Inspect(
				context.Background(),
				d22DockerCLIReference,
				4,
			)

			if err != nil {
				t.Fatalf(
					"Inspect exact bound: %v",
					err,
				)
			}

			if string(got) != "ABCD" {
				t.Fatalf(
					"stdout=%q want ABCD",
					string(got),
				)
			}

			if capture.calls != 1 {
				t.Fatalf(
					"command factory calls=%d want 1",
					capture.calls,
				)
			}
		},
	)

	t.Run(
		"one byte over bound fails without partial output",
		func(t *testing.T) {
			capture := &d22DockerCLICapture{}

			runner := dockerCLIImageInspectRunner{
				commandContext: d22DockerCLICommandFactory(
					capture,
					"ABCDE",
					"",
					0,
				),
			}

			got, err := runner.Inspect(
				context.Background(),
				d22DockerCLIReference,
				4,
			)

			if err == nil {
				t.Fatal(
					"Inspect accepted stdout larger than bound",
				)
			}

			if len(got) != 0 {
				t.Fatalf(
					"Inspect returned %d partial bytes want 0",
					len(got),
				)
			}

			if capture.calls != 1 {
				t.Fatalf(
					"command factory calls=%d want 1",
					capture.calls,
				)
			}
		},
	)
}
