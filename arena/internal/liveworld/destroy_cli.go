package liveworld

import (
	"context"
	"fmt"
	"io"
)

type DestroyResult struct {
	DeleteRequested bool
	VerifiedGone    bool
	AlreadyAbsent   bool
}

type DestroyBackend interface {
	Destroy(
		ctx context.Context,
		namespace string,
	) (DestroyResult, error)
}

func runDestroy(
	ctx context.Context,
	args []string,
	dependencies Dependencies,
	stdout io.Writer,
	stderr io.Writer,
) int {
	if stdout == nil {
		stdout = io.Discard
	}

	if stderr == nil {
		stderr = io.Discard
	}

	if dependencies.DestroyBackend == nil {
		_, _ = fmt.Fprintln(
			stderr,
			"arena-ctl destroy: configuration error: destroy backend is required",
		)

		return 2
	}

	if len(args) != 1 {
		_, _ = fmt.Fprintln(
			stderr,
			"arena-ctl destroy: exactly one namespace argument is required",
		)

		return 2
	}

	if err := ctx.Err(); err != nil {
		_, _ = fmt.Fprintf(
			stderr,
			"arena-ctl destroy: canceled before destroy: %v\n",
			err,
		)

		return 1
	}

	namespace := args[0]

	result, err := dependencies.DestroyBackend.Destroy(
		ctx,
		namespace,
	)
	if err != nil {
		_, _ = fmt.Fprintf(
			stderr,
			"arena-ctl destroy: namespace %s: %v\n",
			namespace,
			err,
		)

		return 1
	}

	if !result.VerifiedGone {
		_, _ = fmt.Fprintf(
			stderr,
			"arena-ctl destroy: namespace %s returned success without verified disappearance\n",
			namespace,
		)

		return 1
	}

	if result.AlreadyAbsent {
		_, _ = fmt.Fprintf(
			stdout,
			"arena-ctl destroy: namespace %s already absent\n",
			namespace,
		)

		return 0
	}

	if !result.DeleteRequested {
		_, _ = fmt.Fprintf(
			stderr,
			"arena-ctl destroy: namespace %s verified gone without delete or already-absent result\n",
			namespace,
		)

		return 1
	}

	_, _ = fmt.Fprintf(
		stdout,
		"arena-ctl destroy: namespace %s destroyed and verified gone\n",
		namespace,
	)

	return 0
}
