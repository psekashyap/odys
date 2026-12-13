package liveworld

import (
	"context"
	"fmt"
	"io"
	"os/exec"
)

type dockerCLIImageInspectRunner struct {
	commandContext func(
		context.Context,
		string,
		...string,
	) *exec.Cmd
}

type boundedDockerStdout struct {
	limit    int64
	data     []byte
	overflow bool
}

func (w *boundedDockerStdout) Write(
	p []byte,
) (int, error) {
	originalLength := len(p)

	remaining :=
		w.limit - int64(len(w.data))

	if remaining > 0 {
		storeLength := int64(len(p))

		if storeLength > remaining {
			storeLength = remaining
		}

		w.data = append(
			w.data,
			p[:int(storeLength)]...,
		)
	}

	if int64(len(p)) > remaining {
		w.overflow = true
	}

	return originalLength, nil
}

func (w *boundedDockerStdout) Bytes() []byte {
	return append(
		[]byte(nil),
		w.data...,
	)
}

func (r dockerCLIImageInspectRunner) Inspect(
	ctx context.Context,
	reference string,
	maxBytes int64,
) ([]byte, error) {
	if ctx == nil {
		return nil, fmt.Errorf(
			"docker inspect context is required",
		)
	}

	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf(
			"docker inspect context is canceled",
		)
	}

	if maxBytes <= 0 {
		return nil, fmt.Errorf(
			"docker inspect output bound must be positive",
		)
	}

	commandContext := r.commandContext

	if commandContext == nil {
		commandContext = exec.CommandContext
	}

	cmd := commandContext(
		ctx,
		"docker",
		"image",
		"inspect",
		reference,
	)

	if cmd == nil {
		return nil, fmt.Errorf(
			"docker inspect command is unavailable",
		)
	}

	stdout := &boundedDockerStdout{
		limit: maxBytes,
	}

	cmd.Stdout = stdout
	cmd.Stderr = io.Discard

	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf(
			"docker image inspect command failed",
		)
	}

	if stdout.overflow {
		return nil, fmt.Errorf(
			"docker image inspect output exceeds bound",
		)
	}

	return stdout.Bytes(), nil
}
