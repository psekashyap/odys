package d9live

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory/custody"
	"github.com/psekashyap/odys/arena/internal/factory/externaldq"
)

// CommandUploader is the custody.Uploader over one pinned command (for
// example `gcloud storage cp --no-clobber {local} gs://bucket/{key}` under the
// writer's own configuration). The binary is re-hashed before every Put.
// Write-once is the command's contract (no-clobber); the read-back by the
// distinct reader then compares the remote object with the sealed hash and
// size, so a skipped or partial copy is a C02, never a pass.
type CommandUploader struct {
	Spec    CommandSpec
	Timeout time.Duration
	// Run executes argv (nil: externaldq.SharedStackRunner, the repository's
	// one process-execution stack).
	Run externaldq.ProcessRunner
}

// CommandReader is the custody.Reader over one pinned command that writes
// the object to stdout (for example `gcloud storage cat gs://bucket/{key}`
// under the reader principal's configuration).
type CommandReader struct {
	Spec    CommandSpec
	Timeout time.Duration
	Run     externaldq.ProcessRunner
	// MaxBytes bounds one object read into memory.
	MaxBytes int64
}

var (
	_ custody.Uploader = CommandUploader{}
	_ custody.Reader   = CommandReader{}
)

func (u CommandUploader) Principal() string { return u.Spec.Principal }
func (r CommandReader) Principal() string   { return r.Spec.Principal }

// argv substitutes the placeholders. A key or path containing a
// placeholder-like brace, a newline or a NUL is refused.
func (c CommandSpec) argv(vals map[string]string) ([]string, error) {
	for k, v := range vals {
		if strings.ContainsAny(v, "{}\n\x00") {
			return nil, fmt.Errorf("custody %s %q is not substitutable", k, v)
		}
	}
	out := []string{c.Binary.Path}
	for _, a := range c.Args {
		for k, v := range vals {
			a = strings.ReplaceAll(a, "{"+k+"}", v)
		}
		if strings.ContainsAny(a, "{}") {
			return nil, fmt.Errorf("custody argument %q has an unknown placeholder", a)
		}
		out = append(out, a)
	}

	return out, nil
}

func runBounded(ctx context.Context, run externaldq.ProcessRunner, timeout time.Duration, argv []string) ([]byte, []byte, error) {
	if run == nil {
		run = externaldq.SharedStackRunner
	}
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	return run(ctx, argv)
}

// Put uploads one sealed file under key. No retry: any failure is final.
func (u CommandUploader) Put(ctx context.Context, key, localPath string, size int64, sha string) error {
	if err := u.Spec.Binary.Verify(); err != nil {
		return err
	}
	argv, err := u.Spec.argv(map[string]string{"key": key, "local": localPath, "sha256": sha, "size": strconv.FormatInt(size, 10)})
	if err != nil {
		return err
	}
	if _, stderr, err := runBounded(ctx, u.Run, u.Timeout, argv); err != nil {
		return fmt.Errorf("upload command: %v: %s", err, tail(stderr))
	}

	return nil
}

// Open reads key back through the reader's own command (a fresh read; no
// state is shared with the uploader).
func (r CommandReader) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	if err := r.Spec.Binary.Verify(); err != nil {
		return nil, err
	}
	argv, err := r.Spec.argv(map[string]string{"key": key})
	if err != nil {
		return nil, err
	}
	stdout, stderr, err := runBounded(ctx, r.Run, r.Timeout, argv)
	if err != nil {
		return nil, fmt.Errorf("read-back command: %v: %s", err, tail(stderr))
	}
	if r.MaxBytes > 0 && int64(len(stdout)) > r.MaxBytes {
		return nil, errors.New("read-back object exceeds the read bound")
	}

	return io.NopCloser(bytes.NewReader(stdout)), nil
}
