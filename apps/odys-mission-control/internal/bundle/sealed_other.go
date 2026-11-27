//go:build !linux

package bundle

import (
	"fmt"
	"os"
)

// openSealed is the portable fallback: os.Root confinement, an Lstat that
// refuses a symlink or non-regular file at the sealed name, then the open
// descriptor's own Stat. It cannot check hard links or open a FIFO without
// blocking, so it is not the strict acquisition the Linux build has; a
// released SEALED_EXPORT is served from the Linux build only (its web
// snapshot already requires it), and this path keeps the synthetic
// demonstration working elsewhere.
func (p *Partition) openSealed(rel string) (*os.File, int64, error) {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s/%s %s", ErrInvalid, p.Name, rel, fmt.Sprintf(format, args...))
	}
	li, err := p.root.Lstat(rel)
	if err != nil {
		return nil, 0, bad("cannot be found: %v", err)
	}
	if !li.Mode().IsRegular() {
		return nil, 0, bad("is no longer a regular file")
	}
	f, err := p.root.Open(rel)
	if err != nil {
		return nil, 0, bad("cannot be opened: %v", err)
	}
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		f.Close()
		return nil, 0, bad("is no longer a regular file")
	}

	return f, fi.Size(), nil
}
