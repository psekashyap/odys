package d9live

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/psekashyap/odys/arena/internal/factory/custody"
	"github.com/psekashyap/odys/arena/internal/factory/productionrun"
)

// LOCAL-RESEARCH-1 (C11, productionrun/local_research.go). The run
// configuration's local_research block replaces the custody commands with a
// local, no-clobber copy under CustodyRoot, read back by a fresh open; the
// controller then never records a canonical INCLUDE. Everything else is the
// canonical command path, unchanged.

// LocalResearchConfig is the run configuration's local-research block.
type LocalResearchConfig struct {
	Schema      string `json:"schema"`
	Notice      string `json:"notice"`
	CustodyRoot string `json:"custody_root"`
}

func (l LocalResearchConfig) validate(rc RunConfig) error {
	switch {
	case l.Schema != productionrun.LocalResearchSchemaV1:
		return fmt.Errorf("local_research.schema %q is not %s", l.Schema, productionrun.LocalResearchSchemaV1)
	case l.Notice != productionrun.LocalResearchNotice:
		return fmt.Errorf("local_research.notice must restate verbatim: %q", productionrun.LocalResearchNotice)
	case !filepath.IsAbs(l.CustodyRoot) || filepath.Clean(l.CustodyRoot) != l.CustodyRoot || l.CustodyRoot == "/":
		return fmt.Errorf("local_research.custody_root %q is not an absolute clean path", l.CustodyRoot)
	case within(l.CustodyRoot, rc.Root) || within(rc.Root, l.CustodyRoot):
		return fmt.Errorf("local_research.custody_root %q overlaps the production root %q", l.CustodyRoot, rc.Root)
	}
	c := rc.Custody
	if c.Uploader.Principal != "" || c.Reader.Principal != "" || c.Uploader.Binary != (FileRef{}) || c.Reader.Binary != (FileRef{}) || len(c.Uploader.Args) > 0 || len(c.Reader.Args) > 0 {
		return errors.New("local_research replaces the custody commands: custody.uploader and custody.reader must be empty")
	}

	return nil
}

func within(path, root string) bool {
	if root == "" {
		return false
	}
	rel, err := filepath.Rel(root, path)

	return err == nil && rel != ".." && !strings.HasPrefix(rel, "../") && !filepath.IsAbs(rel)
}

// checkLocalCustodyRoot requires the custody root to exist as a real
// (non-symlink) directory only its owner can enter, with no symlink on its
// path.
func checkLocalCustodyRoot(root string) error {
	st, err := os.Lstat(root)
	if err != nil || !st.IsDir() || st.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("local custody root %s must be an existing directory with mode 0700 (%v)", root, err)
	}
	if real, err := filepath.EvalSymlinks(root); err != nil || real != root {
		return fmt.Errorf("local custody root %s has a symlink on its path (%s, %v)", root, real, err)
	}

	return nil
}

// CheckLocalCustody is the live check of a local-research block: the root
// as checkLocalCustodyRoot, and (symlinks resolved) outside the production
// root and every protected root.
func CheckLocalCustody(l LocalResearchConfig, root string, protected []string) error {
	if err := checkLocalCustodyRoot(l.CustodyRoot); err != nil {
		return err
	}
	// resolve resolves the longest existing ancestor and appends the rest,
	// so a root that does not exist yet is still compared by its real path.
	resolve := func(p string) string {
		rest := ""
		for cur := filepath.Clean(p); ; cur = filepath.Dir(cur) {
			if r, err := filepath.EvalSymlinks(cur); err == nil {
				return filepath.Join(r, rest)
			}
			if cur == "/" || cur == "." {
				return p
			}
			rest = filepath.Join(filepath.Base(cur), rest)
		}
	}
	cr := resolve(l.CustodyRoot)
	for _, p := range append([]string{root}, protected...) {
		if p == "" {
			continue
		}
		if r := resolve(p); within(cr, r) || within(r, cr) {
			return fmt.Errorf("local custody root %s overlaps %s", l.CustodyRoot, p)
		}
	}

	return nil
}

// localKey refuses a custody key that could leave the root.
func localKey(root, key string) (string, error) {
	if key == "" || filepath.IsAbs(key) || filepath.Clean(key) != key || key == ".." || strings.HasPrefix(key, "../") || strings.Contains(key, "/../") {
		return "", fmt.Errorf("custody key %q is not a clean relative path", key)
	}

	return filepath.Join(root, key), nil
}

// LocalUploader copies a sealed object under Root, never replacing one.
type LocalUploader struct{ Root string }

// LocalReader reads an object back by a fresh open.
type LocalReader struct{ Root string }

var (
	_ custody.Uploader = LocalUploader{}
	_ custody.Reader   = LocalReader{}
)

// Principal is the fixed local-research writer principal.
func (LocalUploader) Principal() string { return productionrun.LocalUploaderPrincipal }

// Put copies localPath to Root/key (no clobber), syncs it and verifies the
// stored bytes' size and sha256; a mismatch removes the partial object.
func (u LocalUploader) Put(ctx context.Context, key, localPath string, size int64, sha256Hex string) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	dst, err := localKey(u.Root, key)
	if err != nil {
		return err
	}
	if err := checkLocalCustodyRoot(u.Root); err != nil {
		return err
	}
	src, err := os.Open(localPath)
	if err != nil {
		return err
	}
	defer src.Close()
	if err := mkdirNoSymlink(u.Root, filepath.Dir(dst)); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o400)
	if err != nil {
		return fmt.Errorf("local custody object %s: %w (no clobber)", key, err)
	}
	defer func() {
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		// A bad copy stays as evidence under a unique .bad.<n> name (never
		// deleted or overwritten),
		// so the key can never read back as a good object.
		if err != nil {
			for i := 1; i < 1000; i++ {
				bad := fmt.Sprintf("%s.bad.%d", dst, i)
				if _, lerr := os.Lstat(bad); errors.Is(lerr, os.ErrNotExist) {
					_ = os.Rename(dst, bad)
					break
				}
			}
		}
		if d, derr := os.Open(filepath.Dir(dst)); derr == nil {
			_ = d.Sync()
			d.Close()
		}
	}()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(out, h), src)
	if err != nil {
		return err
	}
	if err := out.Sync(); err != nil {
		return err
	}
	if n != size || hex.EncodeToString(h.Sum(nil)) != sha256Hex {
		return fmt.Errorf("local custody object %s: wrote %d bytes, sha256 %s; want %d, %s", key, n, hex.EncodeToString(h.Sum(nil)), size, sha256Hex)
	}

	return nil
}

// Principal is the fixed local-research reader principal.
func (LocalReader) Principal() string { return productionrun.LocalReaderPrincipal }

// Open returns a fresh read of the stored object.
func (r LocalReader) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	p, err := localKey(r.Root, key)
	if err != nil {
		return nil, err
	}

	return os.Open(p)
}

// ValidateLocalResearch checks a local-research block on its own (the
// qualification supervisor's manifest restates the cases' block).
func ValidateLocalResearch(l LocalResearchConfig) error {
	switch {
	case l.Schema != productionrun.LocalResearchSchemaV1:
		return fmt.Errorf("local_research.schema %q is not %s", l.Schema, productionrun.LocalResearchSchemaV1)
	case l.Notice != productionrun.LocalResearchNotice:
		return fmt.Errorf("local_research.notice must restate verbatim: %q", productionrun.LocalResearchNotice)
	case !filepath.IsAbs(l.CustodyRoot) || filepath.Clean(l.CustodyRoot) != l.CustodyRoot || l.CustodyRoot == "/":
		return fmt.Errorf("local_research.custody_root %q is not an absolute clean path", l.CustodyRoot)
	}

	return nil
}

// mkdirNoSymlink creates dir (inside root) one component at a time and
// refuses any existing component that is not a real directory.
func mkdirNoSymlink(root, dir string) error {
	rel, err := filepath.Rel(root, dir)
	if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
		return fmt.Errorf("custody directory %s is outside the root", dir)
	}
	cur := root
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		if part == "." || part == "" {
			continue
		}
		cur = filepath.Join(cur, part)
		st, err := os.Lstat(cur)
		switch {
		case err == nil && (!st.IsDir() || st.Mode()&os.ModeSymlink != 0):
			return fmt.Errorf("custody path component %s is not a real directory", cur)
		case errors.Is(err, os.ErrNotExist):
			if err := os.Mkdir(cur, 0o700); err != nil {
				return err
			}
		case err != nil:
			return err
		}
	}

	return nil
}
