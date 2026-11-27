package liveworld

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	sharedkubectl "github.com/psekashyap/odys/arena/internal/kubectl"
)

type kubectlStdinRunner interface {
	RunWithStdin(
		ctx context.Context,
		stdin []byte,
		args ...string,
	) (kubectlResult, error)
}

type execKubectlStdinRunner struct {
	binary                 string
	contextName            string
	requireExplicitContext bool
}

func (r execKubectlStdinRunner) RunWithStdin(
	ctx context.Context,
	stdin []byte,
	args ...string,
) (kubectlResult, error) {
	result, err := sharedkubectl.InvokeWithStdin(
		ctx,
		sharedkubectl.Options{
			Binary:                 r.binary,
			ContextName:            r.contextName,
			RequireExplicitContext: r.requireExplicitContext,
		},
		stdin,
		args...,
	)

	out := kubectlResult{
		Stdout: result.Stdout,
		Stderr: result.Stderr,
	}

	var preflight *sharedkubectl.PreflightError
	if errors.As(err, &preflight) {
		return out, err
	}

	if err != nil {
		return out, fmt.Errorf(
			"run kubectl: %w",
			err,
		)
	}

	return out, nil
}

type kubectlManifestApplier struct {
	runner kubectlStdinRunner
}

func (a kubectlManifestApplier) Apply(
	ctx context.Context,
	manifest []byte,
) error {
	if ctx == nil {
		return fmt.Errorf(
			"kubectl apply context is required",
		)
	}

	if a.runner == nil {
		return fmt.Errorf(
			"kubectl stdin runner is required",
		)
	}

	if len(
		bytes.TrimSpace(manifest),
	) == 0 {
		return fmt.Errorf(
			"manifest stream is required",
		)
	}

	if err := ctx.Err(); err != nil {
		return fmt.Errorf(
			"kubectl apply canceled before execution: %w",
			err,
		)
	}

	_, err := a.runner.RunWithStdin(
		ctx,
		manifest,
		"apply",
		"-f",
		"-",
	)
	if err != nil {
		// Deliberately do not return kubectl stderr or manifest content.
		return fmt.Errorf(
			"kubectl apply failed: %w",
			err,
		)
	}

	if err := ctx.Err(); err != nil {
		return fmt.Errorf(
			"kubectl apply did not complete within caller context: %w",
			err,
		)
	}

	return nil
}
