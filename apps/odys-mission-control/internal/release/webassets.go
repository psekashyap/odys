package release

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strings"
)

// WebAssetsSchema is the web-assets manifest's schema and digest domain.
const WebAssetsSchema = "odys.web-assets.v1"

// Web-asset bounds and the allowed file types: exactly what the built
// application contains (web/dist). Anything else is unexpected and refused.
const (
	maxAssetFiles  = 4096
	maxAssetBytes  = 16 << 20
	maxAssetsTotal = 64 << 20
	maxAssetDepth  = 8
)

var (
	assetExtensions = map[string]bool{".html": true, ".js": true, ".css": true, ".svg": true, ".woff2": true}
	assetComponent  = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9._-]*$`)
)

// WebAssetsManifest is the exact inventory the digest covers.
type WebAssetsManifest struct {
	Schema string     `json:"schema"`
	Files  []WebAsset `json:"files"`
}

// WebAsset is one served file.
type WebAsset struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// WebAssetsDigest walks fsys (the built web application) and returns the
// manifest and digest of what it read (see WebAssetsFromFiles). Only
// directories and regular files are allowed; symlinks, devices, FIFOs and
// sockets are refused. The walk reads through fsys as it is now: a server
// must serve the exact bytes that were digested (a snapshot), never the
// directory, for the digest to mean anything afterwards.
func WebAssetsDigest(fsys fs.FS) (WebAssetsManifest, string, error) {
	files := map[string][]byte{}
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return Refuse(CodeWebAssets, "%s: %v", p, err)
		}
		if p == "." {
			return nil
		}
		if err := checkAssetPath(p, d.IsDir()); err != nil {
			return err
		}
		switch t := d.Type(); {
		case t.IsDir():
			return nil
		case !t.IsRegular():
			return Refuse(CodeWebAssets, "%s: not a regular file (%v)", p, t)
		}
		if len(files) >= maxAssetFiles {
			return Refuse(CodeWebAssets, "more than %d files", maxAssetFiles)
		}
		// the entry's type came from the directory listing; check what
		// opening the name now reaches, so a FIFO swapped in afterwards is
		// refused instead of blocking the read
		if fi, err := fs.Stat(fsys, p); err != nil || !fi.Mode().IsRegular() || fi.Size() > maxAssetBytes {
			return Refuse(CodeWebAssets, "%s: not a bounded regular file when opened", p)
		}
		b, err := fs.ReadFile(fsys, p)
		if err != nil {
			return Refuse(CodeWebAssets, "%s: %v", p, err)
		}
		files[p] = b
		return nil
	})
	if err != nil {
		if CodeOf(err) == "" {
			err = Refuse(CodeWebAssets, "%v", err)
		}
		return WebAssetsManifest{}, "", err
	}

	return WebAssetsFromFiles(files)
}

// WebAssetsFromFiles is the manifest and digest of an exact set of files
// (slash paths to bytes): sha256(WebAssetsSchema + "\x00" +
// Canonical(manifest)), files sorted by path bytewise. It validates the
// inventory (names, depth, allowed types, sizes, a root index.html) and
// hashes the very bytes it is given, so a server that keeps and serves
// those bytes serves exactly what was digested.
func WebAssetsFromFiles(files map[string][]byte) (WebAssetsManifest, string, error) {
	m := WebAssetsManifest{Schema: WebAssetsSchema, Files: []WebAsset{}}
	if len(files) > maxAssetFiles {
		return WebAssetsManifest{}, "", Refuse(CodeWebAssets, "more than %d files", maxAssetFiles)
	}
	var total int64
	for p, b := range files {
		if err := checkAssetPath(p, false); err != nil {
			return WebAssetsManifest{}, "", err
		}
		if len(b) > maxAssetBytes {
			return WebAssetsManifest{}, "", Refuse(CodeWebAssets, "%s: larger than %d bytes", p, maxAssetBytes)
		}
		if total += int64(len(b)); total > maxAssetsTotal {
			return WebAssetsManifest{}, "", Refuse(CodeWebAssets, "assets larger than %d bytes in total", maxAssetsTotal)
		}
		s := sha256.Sum256(b)
		m.Files = append(m.Files, WebAsset{Path: p, Size: int64(len(b)), SHA256: hex.EncodeToString(s[:])})
	}
	sort.Slice(m.Files, func(i, j int) bool { return m.Files[i].Path < m.Files[j].Path })
	if !hasIndex(m.Files) {
		return WebAssetsManifest{}, "", Refuse(CodeWebAssets, "index.html missing at the root")
	}
	canon, err := Canonical(m)
	if err != nil {
		return WebAssetsManifest{}, "", err
	}
	sum := sha256.Sum256(append([]byte(WebAssetsSchema+"\x00"), canon...))

	return m, hex.EncodeToString(sum[:]), nil
}

// checkAssetPath refuses names outside the allowed inventory: components
// of [A-Za-z0-9_-][A-Za-z0-9._-]* (no dot-files), at most maxAssetDepth
// levels, and, for files, one of the allowed extensions.
func checkAssetPath(p string, isDir bool) error {
	if p == "" || strings.HasPrefix(p, "/") {
		return Refuse(CodeWebAssets, "%q: unexpected name", p)
	}
	for _, c := range strings.Split(p, "/") {
		if !assetComponent.MatchString(c) {
			return Refuse(CodeWebAssets, "%s: unexpected name", p)
		}
	}
	if strings.Count(p, "/") >= maxAssetDepth {
		return Refuse(CodeWebAssets, "%s: nested too deep", p)
	}
	if !isDir && !assetExtensions[path.Ext(p)] {
		return Refuse(CodeWebAssets, "%s: unexpected file type", p)
	}

	return nil
}

func hasIndex(files []WebAsset) bool {
	for _, f := range files {
		if f.Path == "index.html" {
			return true
		}
	}

	return false
}
