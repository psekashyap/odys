package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"

	"github.com/psekashyap/odys/arena/internal/remediation"
)

// The ODYS recovery handoff (internal/remediation/handoff.go), opt-in:
//
//	ARENA_BRAIN_HANDOFF_DIR   a clean absolute directory owned by this user and not
//	                          group or world writable; ODYS writes this episode's
//	                          requests to <dir>/<episode-id>/request-NNNN.json
//	ARENA_FACTORY_STOP_LATCH  the operator's STOP latch path (<store>/STOP); required
//	                          with the handoff; present, or unreadable, refuses
//
// It needs a remediation controller with ARENA_FACTORY_AUTO_REMEDIATION=true
// (the handoff only narrows that controller's decisions), so factory-run, which
// refuses that mode, refuses the handoff too (C0). Unset: the run without it.
const (
	EnvBrainHandoffDir = "ARENA_BRAIN_HANDOFF_DIR"
	EnvStopLatch       = "ARENA_FACTORY_STOP_LATCH"
	maxHandoffFiles    = 64
	maxHandoffBytes    = 64 << 10
)

var handoffNameRe = regexp.MustCompile(`^request-[0-9]{4}\.json$`)

// ownedDir is the directory rule both Brain lanes use: clean absolute path, an
// existing directory (not a link), owned by this user, not group/world writable.
func ownedDir(env, dir string) error {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return fmt.Errorf("%s=%q must be a clean absolute path", env, dir)
	}
	fi, err := os.Lstat(dir)
	if err != nil || !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s=%q is not an existing directory", env, dir)
	}

	return ownedNotShared(env, dir, fi)
}

func ownedNotShared(env, path string, fi fs.FileInfo) error {
	if fi.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s: %q is group or world writable", env, path)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != os.Getuid() {
		return fmt.Errorf("%s: %q is not owned by this user", env, path)
	}

	return nil
}

// brainHandoff parses the handoff controls strictly and builds the gate. nil
// when ARENA_BRAIN_HANDOFF_DIR is unset (the latch alone is refused).
func brainHandoff(getenv func(string) string, episodeID string, c *remediation.Controller) (*remediation.Handoff, error) {
	root, latch := getenv(EnvBrainHandoffDir), getenv(EnvStopLatch)
	if root == "" {
		if latch != "" {
			return nil, fmt.Errorf("%s is set without %s", EnvStopLatch, EnvBrainHandoffDir)
		}

		return nil, nil
	}
	if err := ownedDir(EnvBrainHandoffDir, root); err != nil {
		return nil, err
	}
	if c == nil || !bool(c.Mode()) {
		return nil, fmt.Errorf("%s needs %s=true: the handoff only narrows the executor's own remediation controller", EnvBrainHandoffDir, remediation.EnvMode)
	}
	if latch == "" || !filepath.IsAbs(latch) || filepath.Clean(latch) != latch {
		return nil, fmt.Errorf("%s needs %s, the operator's STOP latch, as a clean absolute path", EnvBrainHandoffDir, EnvStopLatch)
	}
	if err := ownedDir(EnvStopLatch, filepath.Dir(latch)); err != nil {
		return nil, err
	}
	if filepath.Base(episodeID) != episodeID || episodeID == "" || episodeID == "." || episodeID == ".." {
		return nil, fmt.Errorf("episode id %q is not a path element", episodeID)
	}

	return remediation.NewHandoff(handoffDir{dir: filepath.Join(root, episodeID)}, episodeID, func() bool { return latchSet(latch) })
}

// latchSet is the Factory preflight's reading (a dangling link is a latch);
// anything but "does not exist" is a latch (fail closed).
func latchSet(path string) bool {
	_, err := os.Lstat(path)

	return err == nil || !errors.Is(err, fs.ErrNotExist)
}

// handoffDir reads one episode's request files. It never writes.
type handoffDir struct{ dir string }

func (h handoffDir) Requests(context.Context) ([]remediation.HandoffRequest, error) {
	fi, err := os.Lstat(h.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil // ODYS recorded nothing for this episode
	}
	if err != nil || !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("handoff directory is not a directory")
	}
	if err := ownedNotShared(EnvBrainHandoffDir, h.dir, fi); err != nil {
		return nil, err
	}
	d, err := os.OpenFile(h.dir, os.O_RDONLY|oNoatime, 0)
	if err != nil {
		return nil, err
	}
	ents, err := d.ReadDir(-1)
	d.Close()
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range ents {
		n := e.Name()
		switch {
		case strings.HasPrefix(n, "."):
			continue // a writer's temporary file
		case !handoffNameRe.MatchString(n):
			return nil, fmt.Errorf("unexpected handoff entry %q", n)
		}
		names = append(names, n)
	}
	if len(names) > maxHandoffFiles {
		return nil, fmt.Errorf("%d handoff requests (at most %d)", len(names), maxHandoffFiles)
	}
	sort.Strings(names)
	out := make([]remediation.HandoffRequest, 0, len(names))
	for _, n := range names {
		r, err := readHandoffRequest(filepath.Join(h.dir, n))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", n, err)
		}
		out = append(out, r)
	}

	return out, nil
}

func readHandoffRequest(path string) (remediation.HandoffRequest, error) {
	var r remediation.HandoffRequest
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|oNoatime, 0)
	if err != nil {
		return r, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return r, err
	}
	if !fi.Mode().IsRegular() || fi.Size() > maxHandoffBytes {
		return r, errors.New("not a bounded regular file")
	}
	if err := ownedNotShared(EnvBrainHandoffDir, path, fi); err != nil {
		return r, err
	}
	data, err := io.ReadAll(io.LimitReader(f, maxHandoffBytes+1))
	if err != nil {
		return r, err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return r, err
	}
	if dec.More() {
		return r, errors.New("trailing data")
	}

	return r, nil
}
