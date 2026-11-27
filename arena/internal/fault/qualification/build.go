package qualification

import (
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"runtime/debug"
)

// ExecutableBuild measures a consumer executable without running it. The
// controller uses this for the arena-gate same-binary qualification binding.
func ExecutableBuild(path string) (BuildIdentity, error) {
	f, err := os.Open(path)
	if err != nil {
		return BuildIdentity{}, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return BuildIdentity{}, err
	}
	info, err := buildinfo.Read(f)
	if err != nil {
		return BuildIdentity{}, err
	}
	b := BuildIdentity{ExecutableSHA256: hex.EncodeToString(h.Sum(nil)), GoVersion: info.GoVersion}
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			b.VCSRevision = s.Value
		case "vcs.modified":
			b.VCSModified = s.Value == "true"
		}
	}
	return b, nil
}

// CurrentBuild is the identity of the running binary: the SHA-256 of its own
// executable file (the frozen build identity; it changes with any source or
// toolchain change), its Go version, and the VCS revision when the build was
// stamped with one. Gate A and Gate B must run the same binary.
func CurrentBuild() (BuildIdentity, error) {
	exe, err := os.Executable()
	if err != nil {
		return BuildIdentity{}, err
	}
	f, err := os.Open(exe)
	if err != nil {
		return BuildIdentity{}, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return BuildIdentity{}, err
	}
	b := BuildIdentity{ExecutableSHA256: hex.EncodeToString(h.Sum(nil))}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return BuildIdentity{}, errors.New("qualification: binary carries no build information")
	}
	b.GoVersion = info.GoVersion
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			b.VCSRevision = s.Value
		case "vcs.modified":
			b.VCSModified = s.Value == "true"
		}
	}

	return b, nil
}
