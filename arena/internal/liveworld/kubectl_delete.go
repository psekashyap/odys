package liveworld

import (
	"bytes"
	"context"
	"fmt"
)

type kubectlManifestDeleter struct {
	runner kubectlStdinRunner
}

func (d kubectlManifestDeleter) Delete(
	ctx context.Context,
	manifest []byte,
) error {
	if ctx == nil {
		return fmt.Errorf(
			"kubectl delete context is required",
		)
	}

	if d.runner == nil {
		return fmt.Errorf(
			"kubectl stdin runner is required",
		)
	}

	if len(bytes.TrimSpace(manifest)) == 0 {
		return fmt.Errorf(
			"manifest stream is required",
		)
	}

	if err := ctx.Err(); err != nil {
		return fmt.Errorf(
			"kubectl delete canceled before execution: %w",
			err,
		)
	}

	_, err := d.runner.RunWithStdin(
		ctx,
		manifest,
		"delete",
		"-f",
		"-",
		"--ignore-not-found=true",
		"--wait=false",
	)
	if err != nil {
		// Deliberately do not surface kubectl stderr or manifest content.
		return fmt.Errorf(
			"kubectl delete failed: %w",
			err,
		)
	}

	if err := ctx.Err(); err != nil {
		return fmt.Errorf(
			"kubectl delete did not complete within caller context: %w",
			err,
		)
	}

	return nil
}
