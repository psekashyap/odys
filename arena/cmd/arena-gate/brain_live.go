package main

// odys-live-v1: the operator control of the live observation lane
// (episodeharness/live_lane.go). OFF by default: with ARENA_BRAIN_LIVE_DIR
// unset or empty nothing here runs, nothing is printed and the run is
// exactly the run without it. When set, it must name an existing directory
// owned by this user, not a symlink, with no group or world write; the
// cadence (ARENA_BRAIN_LIVE_CADENCE_S, whole seconds, default 60, at least
// 10) must parse. Anything else refuses the run before anything touches a
// cluster.
//
// The lane writes, per episode, <dir>/<episode-id>/live-NNNN.brainview.json
// (canonical brainview bytes: the constructive allowlist, no truth), each
// once (O_EXCL, 0444), and appends one line per view to
// <dir>/<episode-id>/LIVE-INDEX.jsonl: {seq, window, file, sha256}; with the
// Brain plane on (ARENA_BRAIN_PLANE_5S=on) also live-NNNN.brainview-5s.json
// (BRAIN_5S, brainview.BuildBrain5s) named by the line's brain_5s, or
// brain_5s_status saying why that window has none. The Brain and
// the ODYS live observer read these; no evaluator value is written here.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
)

const (
	EnvBrainLiveDir      = "ARENA_BRAIN_LIVE_DIR"
	EnvBrainLiveCadenceS = "ARENA_BRAIN_LIVE_CADENCE_S"
	// defaultLiveCadence: one live window per minute. Measured offline on the
	// real observer (5 s models, Brain, governance, records): the largest lab
	// world's full 12 min window takes 47 s per view, so 60 s keeps up and
	// 30 s does not (the observer then skips overtaken views, never treating
	// one as current).
	defaultLiveCadence = 60 * time.Second
	liveIndexFile      = "LIVE-INDEX.jsonl"
)

// brainLiveRequested parses the live lane control strictly. A zero LiveLane
// (off) is returned when the directory variable is unset or empty.
func brainLiveRequested(getenv func(string) string) (dir string, cadence time.Duration, err error) {
	dir = getenv(EnvBrainLiveDir)
	if dir == "" {
		if getenv(EnvBrainLiveCadenceS) != "" {
			return "", 0, fmt.Errorf("%s is set without %s", EnvBrainLiveCadenceS, EnvBrainLiveDir)
		}

		return "", 0, nil
	}
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return "", 0, fmt.Errorf("%s=%q must be a clean absolute path", EnvBrainLiveDir, dir)
	}
	fi, err := os.Lstat(dir)
	if err != nil || !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
		return "", 0, fmt.Errorf("%s=%q is not an existing directory", EnvBrainLiveDir, dir)
	}
	if fi.Mode().Perm()&0o022 != 0 {
		return "", 0, fmt.Errorf("%s=%q is group or world writable", EnvBrainLiveDir, dir)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
		return "", 0, fmt.Errorf("%s=%q is not owned by this user", EnvBrainLiveDir, dir)
	}
	cadence = defaultLiveCadence
	if v := getenv(EnvBrainLiveCadenceS); v != "" {
		n, perr := strconv.Atoi(v)
		if perr != nil || strconv.Itoa(n) != v || time.Duration(n)*time.Second < episodeharness.MinLiveCadence || n > 600 {
			return "", 0, fmt.Errorf("%s=%q must be whole seconds in [%d, 600]", EnvBrainLiveCadenceS, v, int(episodeharness.MinLiveCadence/time.Second))
		}
		cadence = time.Duration(n) * time.Second
	}

	return dir, cadence, nil
}

// liveDirSink writes one episode's live views.
type liveDirSink struct{ dir string }

func newLiveDirSink(root, episodeID string, stdout io.Writer) (episodeharness.LiveLane, error) {
	if root == "" {
		return episodeharness.LiveLane{}, nil
	}
	if filepath.Base(episodeID) != episodeID || episodeID == "" || episodeID == "." || episodeID == ".." {
		return episodeharness.LiveLane{}, fmt.Errorf("episode id %q is not a path element", episodeID)
	}
	dir := filepath.Join(root, episodeID)
	if err := os.Mkdir(dir, 0o750); err != nil {
		// one directory per episode, never shared or reused
		return episodeharness.LiveLane{}, fmt.Errorf("live directory for %s: %w", episodeID, err)
	}
	fmt.Fprintf(stdout, "brain_live\tENABLED\t%s\n", EnvBrainLiveDir)

	return episodeharness.LiveLane{Sink: liveDirSink{dir: dir}}, nil
}

type liveIndexLine struct {
	Seq    int              `json:"seq"`
	Window brainview.Window `json:"window"`
	File   string           `json:"file"`
	SHA256 string           `json:"sha256"`
	// Brain5s is the window's BRAIN_5S view (ARENA_BRAIN_PLANE_5S=on), or
	// Brain5sStatus says why there is none. Both absent: the plane is off.
	Brain5s       *liveIndexFile5s `json:"brain_5s,omitempty"`
	Brain5sStatus string           `json:"brain_5s_status,omitempty"`
}

type liveIndexFile5s struct {
	File   string `json:"file"`
	SHA256 string `json:"sha256"`
}

func (s liveDirSink) WriteLiveView(seq int, w brainview.Window, view []byte) error {
	return s.WriteLiveViews(seq, w, view, nil, "")
}

// WriteLiveViews writes the window's views once each (the BRAIN_5S one as
// live-NNNN.brainview-5s.json), then their one index line.
func (s liveDirSink) WriteLiveViews(seq int, w brainview.Window, view, view5s []byte, status5s brainview.Plane5sStatus) error {
	if seq < 1 || len(view) == 0 {
		return errors.New("live view: nothing to write")
	}
	name := fmt.Sprintf("live-%04d.brainview.json", seq)
	sum, err := s.writeOnce(name, view)
	if err != nil {
		return err
	}
	line := liveIndexLine{Seq: seq, Window: brainview.Window{Start: w.Start.UTC(), End: w.End.UTC()}, File: name, SHA256: sum}
	switch {
	case view5s != nil:
		name5 := fmt.Sprintf("live-%04d.brainview-5s.json", seq)
		sum5, err := s.writeOnce(name5, view5s)
		if err != nil {
			// the Factory-step view stands; the 5 s one is recorded absent
			line.Brain5sStatus = "WRITE_FAILED"
		} else {
			line.Brain5s = &liveIndexFile5s{File: name5, SHA256: sum5}
		}
	case status5s != "":
		line.Brain5sStatus = string(status5s)
	}
	raw, err := json.Marshal(line)
	if err != nil {
		return err
	}
	idx, err := os.OpenFile(filepath.Join(s.dir, liveIndexFile), os.O_WRONLY|os.O_APPEND|os.O_CREATE|syscall.O_NOFOLLOW, 0o640)
	if err != nil {
		return err
	}
	_, werr := idx.Write(append(raw, '\n'))
	if cerr := idx.Close(); werr == nil {
		werr = cerr
	}

	return werr
}

// writeOnce writes one view file once (O_EXCL temporary, 0444, linked to
// its name: an existing name is refused) and returns its sha256.
func (s liveDirSink) writeOnce(name string, b []byte) (string, error) {
	tmp := filepath.Join(s.dir, "."+name+".tmp")
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	_, werr := f.Write(b)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Chmod(tmp, 0o444)
	}
	if werr == nil {
		werr = os.Link(tmp, filepath.Join(s.dir, name))
	}
	_ = os.Remove(tmp)
	if werr != nil {
		return "", werr
	}
	sum := sha256.Sum256(b)

	return hex.EncodeToString(sum[:]), nil
}
