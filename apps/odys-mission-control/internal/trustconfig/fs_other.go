//go:build !(linux && (amd64 || arm64))

package trustconfig

import "errors"

type unsupportedFS struct{}

func (unsupportedFS) root() (dir, error) {
	return nil, errors.New("descriptor-relative custody checking is implemented for Linux (amd64, arm64) only")
}

func defaultFS() fsys { return unsupportedFS{} }
