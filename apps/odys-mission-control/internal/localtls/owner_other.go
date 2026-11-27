//go:build !linux

package localtls

import (
	"errors"
	"os"
)

// openNoFollow is unsupported off Linux: no certificate is loaded.
func openNoFollow(path string) (*os.File, error) {
	return nil, errors.New("no-follow open unsupported on this platform")
}

// linkCount is unavailable off Linux.
func linkCount(os.FileInfo) (uint64, bool) { return 0, false }

// ownedByCaller refuses every existing directory off Linux: ownership
// cannot be checked, so only a directory this run creates is accepted.
func ownedByCaller(os.FileInfo) error {
	return errors.New("ownership check unsupported on this platform")
}
