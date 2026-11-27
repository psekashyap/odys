package oracle

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

// Source pins of the oracle (R-7 / O-2): the arena revision and tree the
// pinned binaries are built from (scripts/build-oracle.sh builds this
// revision by default). A SEALED export refuses an oracle built from any
// other revision or tree; only a synthetic export honours an
// ODYS_ORACLE_REV override. These are source pins, not binary digests:
// expected binary digests are an operator decision (D-8, BLOCKED) and are
// never committed here.
const (
	PinnedRevision  = "614ed667c29a4ca94f823b64965d1bf25f6b3009"
	PinnedArenaTree = "65f45b86ccd30a103d739f1eebad069a5f480c51"
)

// The dual-cadence source pin (SI3 decision 3; pre-release correction): the
// exact-stage Factory candidate r2 f38adc38 (superseding afacd2d6), whose arena
// tree is the integration branch's. Its
// episode-archive admits the optional members brain/brainview-5s.json and
// observation/brain-metrics-5s.json (the 614ed667 binaries refuse them as
// unknown members), so a SEALED export of a dual-cadence archive needs this
// pin; a 72427b7 archive may use either. A source pin, like the one above.
const (
	DualCadencePinnedRevision  = "f38adc3806a9a6f25007f8bdfbb67881e1d225ad"
	DualCadencePinnedArenaTree = "34a761a7b07b935f0a3c0f695507d2e43d72cee6"
)

// PinnedSource reports whether (rev, tree) is one of the source pins, and
// whether it is the dual-cadence one.
func PinnedSource(rev, tree string) (pinned, dualCadence bool) {
	switch {
	case rev == PinnedRevision && tree == PinnedArenaTree:
		return true, false
	case rev == DualCadencePinnedRevision && tree == DualCadencePinnedArenaTree:
		return true, true
	}

	return false, false
}

// Binaries are the oracle programs.
var Binaries = []string{"episode-archive", "episode-inspect"}

// Private is a private copy of the oracle binaries: the bytes that were
// hashed are the bytes that run (O-4), in a directory nobody else can
// enter or change.
type Private struct {
	Dir    string            // the private bin directory
	SHA256 map[string]string // digest of each copied binary
}

// PrivateCopy copies the oracle binaries from binDir into a fresh private
// 0700 directory, following no symlink, and returns their digests computed
// from the bytes written. The copy is what Verify, Inspect and
// InspectStream run when given p.Dir. Close removes it.
func PrivateCopy(binDir string) (*Private, error) {
	dir, err := os.MkdirTemp("", "odys-oracle-bin-")
	if err != nil {
		return nil, err
	}
	p := &Private{Dir: dir, SHA256: map[string]string{}}
	for _, name := range Binaries {
		if err := p.copy(binDir, name); err != nil {
			p.Close()
			return nil, err
		}
	}

	return p, nil
}

func (p *Private) copy(binDir, name string) error {
	src, err := os.OpenFile(filepath.Join(binDir, name), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0) // no symlink, no blocking on a special file
	if err != nil {
		return fmt.Errorf("oracle: %s: %w", name, err)
	}
	defer src.Close()
	fi, err := src.Stat()
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("oracle: %s is not a regular file", name)
	}
	dst, err := os.OpenFile(filepath.Join(p.Dir, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o500)
	if err != nil {
		return err
	}
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(dst, h), src); err != nil {
		dst.Close()
		return err
	}
	if err := dst.Close(); err != nil {
		return err
	}
	p.SHA256[name] = hex.EncodeToString(h.Sum(nil))

	return nil
}

// Close removes the private copy.
func (p *Private) Close() {
	if p != nil && p.Dir != "" {
		_ = os.RemoveAll(p.Dir)
	}
}
