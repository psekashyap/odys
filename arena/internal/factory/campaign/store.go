package campaign

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ErrWriteRefused reports a refused evidence write.
var ErrWriteRefused = errors.New("campaign: write refused")

// WriteOnce publishes one selection artifact exactly once, read-only: an
// existing file is never replaced, and nothing is ever written inside a
// protected root (historical evidence, frozen datasets).
func WriteOnce(path string, raw []byte, protected ...string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return fmt.Errorf("%w: %q must be an absolute clean path", ErrWriteRefused, path)
	}
	for _, root := range protected {
		if root == "" {
			continue
		}
		rel, err := filepath.Rel(filepath.Clean(root), path)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return fmt.Errorf("%w: %s is inside protected root %s", ErrWriteRefused, path, root)
		}
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o444)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrWriteRefused, err)
	}
	if _, err := f.Write(raw); err != nil {
		f.Close()

		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()

		return err
	}

	return f.Close()
}
