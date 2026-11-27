// Package oracle drives the pinned arena binaries (episode-inspect,
// episode-archive) built off-repo by scripts/build-oracle.sh, as an
// independent cross-check of the ODYS reader. The binaries create
// directories in any store root they are given (episodestore.NewLocalStore),
// so they only ever run on an ODYS-owned scratch copy made by ScratchCopy;
// never on a source evidence tree.
//
// Parity semantics (docs/EXPORT.md): for a valid archive the canonical
// members, identity, seal and Brain projection must be identical; for an
// invalid archive both implementations must refuse it with the same
// documented category. Error strings are not compared.
package oracle

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/archive"
)

// Environment: the oracle bin directory, and whether a missing oracle fails
// (verify.sh) instead of skipping.
const (
	EnvBin     = "ODYS_ORACLE_BIN"
	EnvRequire = "ODYS_REQUIRE_ORACLE"
)

// CategoryOfCode maps arena's stable stderr codes (episode-inspect and
// episode-archive archiveError/code) to ODYS categories.
var CategoryOfCode = map[string]archive.Category{
	"invalid_episode":    archive.CatInvalidID,
	"not_finalized":      archive.CatNotFinalized,
	"corrupt_archive":    archive.CatCorrupt,
	"unsupported_schema": archive.CatUnsupported,
	"archive_error":      archive.CatIO,
}

// Bin returns the oracle bin directory, or "".
func Bin() string { return os.Getenv(EnvBin) }

// Run is one oracle invocation.
type Run struct {
	Exit   int
	Stdout []byte
	Stderr string
}

// Code is the stable error code on stderr ("" on success).
func (r Run) Code() string {
	if r.Exit == 0 {
		return ""
	}
	line := strings.TrimSpace(strings.SplitN(r.Stderr, "\n", 2)[0])

	return line[strings.LastIndex(line, " ")+1:]
}

// Category is the ODYS category of the run's refusal ("" on success).
func (r Run) Category() archive.Category {
	if r.Exit == 0 {
		return ""
	}
	if c, ok := CategoryOfCode[r.Code()]; ok {
		return c
	}

	return "UNMAPPED:" + archive.Category(r.Code())
}

// Timeout bounds every oracle invocation.
var Timeout = 10 * time.Minute

func run(bin string, args ...string) (Run, error) {
	ctx, cancel := context.WithTimeout(context.Background(), Timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=/nonexistent"}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	if ctx.Err() != nil {
		return Run{}, fmt.Errorf("oracle: %s exceeded %v", filepath.Base(bin), Timeout)
	}
	r := Run{Stdout: out.Bytes(), Stderr: errb.String()}
	var ee *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &ee):
		r.Exit = ee.ExitCode()
	default:
		return r, err
	}

	return r, nil
}

// Verify runs `episode-archive verify <store> <id>`.
func Verify(binDir, store, id string) (Run, error) {
	return run(filepath.Join(binDir, "episode-archive"), "verify", store, id)
}

// Inspect runs `episode-inspect --brain-safe|--evaluator <store> <id>`.
func Inspect(binDir, mode, store, id string) (Run, error) {
	return run(filepath.Join(binDir, "episode-inspect"), "--"+mode, store, id)
}

// ScratchCopy copies the store tree at src into dst (which must not exist
// or must be an empty directory, and must not lie inside src). Only
// directories and regular files are copied; a symlink anywhere refuses the
// copy. A non-empty destination is refused: the oracle runs on a copy this
// run made, never on a tree that already held something.
func ScratchCopy(src, dst string) error {
	srcAbs, err := filepath.EvalSymlinks(src)
	if err != nil {
		return err
	}
	if ents, err := os.ReadDir(dst); err == nil && len(ents) > 0 {
		return fmt.Errorf("oracle: scratch %s is not empty", dst)
	} else if err == nil || os.IsNotExist(err) {
		if err := os.MkdirAll(dst, 0o755); err != nil {
			return err
		}
	} else {
		return err
	}
	dstAbs, err := filepath.EvalSymlinks(dst)
	if err != nil {
		return err
	}
	if rel, err := filepath.Rel(srcAbs, dstAbs); err == nil && !strings.HasPrefix(rel, "..") {
		return fmt.Errorf("oracle: scratch %s lies inside the source %s", dstAbs, srcAbs)
	}

	return filepath.WalkDir(srcAbs, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(srcAbs, p)
		target := filepath.Join(dstAbs, rel)
		switch {
		case d.IsDir():
			return os.MkdirAll(target, 0o755)
		case d.Type().IsRegular():
			in, err := os.Open(p)
			if err != nil {
				return err
			}
			defer in.Close()
			out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
			if err != nil {
				return err
			}
			if _, err := io.Copy(out, in); err != nil {
				_ = out.Close()

				return err
			}

			return out.Close()
		default:
			return fmt.Errorf("oracle: refusing to copy non-regular %s", rel)
		}
	})
}
