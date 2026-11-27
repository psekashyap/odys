//go:build !(linux && (amd64 || arm64))

package safefs

import (
	"io/fs"
	"os"
	"strings"
)

// Take snapshots dir best-effort: os.Root keeps reads inside dir, the
// listing's types refuse symlinks and special files, and each file is read
// once with a bound. Strict reports false: a release never accepts it.
func Take(dir string, l Limits) (*Snapshot, error) {
	if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
		return nil, refuse(dir, "not a directory (a symlink is never followed)")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, refuse(dir, "cannot open the directory: "+err.Error())
	}
	defer root.Close()
	c := &collector{l: l, files: map[string][]byte{}}
	err = fs.WalkDir(root.FS(), ".", func(rel string, d fs.DirEntry, err error) error {
		if err != nil {
			return refuse(rel, err.Error())
		}
		if rel == "." {
			return nil
		}
		if !nameOK.MatchString(d.Name()) {
			return refuse(rel, "unexpected name")
		}
		switch t := d.Type(); {
		case t.IsDir():
			if strings.Count(rel, "/")+1 > l.MaxDepth {
				return refuse(rel, "nested too deep")
			}
			return nil
		case !t.IsRegular():
			return refuse(rel, "not a regular file or directory")
		}
		fi, err := root.Lstat(rel)
		if err != nil || !fi.Mode().IsRegular() || fi.Size() > l.MaxFileBytes {
			return refuse(rel, "not a bounded regular file")
		}
		f, err := root.Open(rel)
		if err != nil {
			return refuse(rel, err.Error())
		}
		b, ok := readExactly(f, fi.Size())
		f.Close()
		if !ok {
			return refuse(rel, "changed size while it was read")
		}

		return c.add(rel, b)
	})
	if err != nil {
		return nil, err
	}

	return &Snapshot{files: c.files, strict: false}, nil
}
