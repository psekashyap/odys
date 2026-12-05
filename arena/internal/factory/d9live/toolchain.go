package d9live

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"syscall"

	"github.com/psekashyap/odys/arena/internal/factory/guardbridge"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
)

// Tool names one pinned file of the Day 8 stage toolchain.
type Tool string

// The stage toolchain. Every tool is the unchanged Day 8 live tool (the
// copies under tools/ are byte-identical to the sealed Day 8 packages).
const (
	ToolRunner      Tool = "runner"       // tools/runner/runner.py
	ToolGuard       Tool = "guard"        // tools/guard/guard_v5_def010.py
	ToolExportProm  Tool = "export_prom"  // tools/runner/export_prom_v3.py (C12; v2 + scrape timestamps, D9-034)
	ToolDriverL1A3  Tool = "driver_l1a3"  // tools/runner/qual_driver_l1a3.py
	ToolDriverV5    Tool = "driver_v5"    // tools/drivers/qual_driver_v5.py
	ToolDriverKafka Tool = "driver_kafka" // tools/drivers/qual_driver_v6_kafka.py
	ToolDriverBad   Tool = "driver_bad"   // tools/drivers/qual_driver_v6_def010.py
	// ToolLaunchV2 is the Day 8 C2 episode launcher (LW-2): runner.py's
	// experiment for every D9 episode.
	ToolLaunchV2 Tool = "launch_v2" // tools/runner/launch_v2.py
)

// ToolPins are the compiled sha256 pins of the stage toolchain. A run
// configuration names where the files are; it cannot change what they are.
// The guard pin is guardbridge's (the only guard whose verdict is accepted).
var ToolPins = map[Tool]string{
	ToolRunner:      "deb231489902b1950c42ec8ac5a1a6e9fb324407e8b3a17f565680bb7f6413ef",
	ToolGuard:       guardbridge.GuardV5SHA256,
	ToolExportProm:  "559425075ab1a49ad63e04cd3a44863d56f904039005facdc9d5b9ab5efea377",
	ToolDriverL1A3:  "799e6500fe805c3b505996d5f528e74d8c46c9245043b4e09d58df2e6bb219b2",
	ToolDriverV5:    "5a835b82552433b8a3b23de91acdbd05842fcb2d69b7620adec5af15e142cc64",
	ToolDriverKafka: "3c142f3a1419e36dea3b12e3c3e67498bc5111bcaa640bb79404b5a43b47bcf4",
	ToolDriverBad:   "0472992b3118bc521f6e09176a0bf47629c62a769945b35b2a0cfd7d9e1755b9",
	ToolLaunchV2:    "", // our own source: not pinned (Rule 6); Verify measures it and the runner re-hashes those bytes
}

// ExportPromArgv is the exporter's argv (D9-034). The historical
// export_prom.py hard-coded kind-arena-day6; export_prom_v2.py (and v3,
// C12, which adds the scrape timestamps Q01 v2 reads) takes the
// bound environment's kube context and kube-system UID and refuses, before
// writing anything, a context whose observed UID differs.
func ExportPromArgv(tool, namespace, start, end, out string, env Environment) []string {
	return []string{"-I", "-B", tool, namespace, start, end, out, env.KubeContext, env.ClusterUID}
}

var hex64 = regexp.MustCompile(`^[0-9a-f]{64}$`)

// FileRef is a pinned file: an absolute path and its sha256.
type FileRef struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

// ErrPin reports a file that is absent, not a plain regular file, or not
// the pinned bytes.
var ErrPin = errors.New("d9live: pinned file refused")

// HashRegular hashes path, refusing symlinks, non-regular files and paths
// that are not absolute and clean.
func HashRegular(path string) (string, error) {
	f, err := openRegular(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", fmt.Errorf("%w: %s: %v", ErrPin, path, err)
	}

	return hex.EncodeToString(h.Sum(nil)), nil
}

// ReadPinned reads path once (the HashRegular refusals) and returns its
// bytes only if they hash to sha: the caller parses exactly the pinned
// bytes, never a second open of the path.
func ReadPinned(path, sha string) ([]byte, error) {
	f, err := openRegular(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 16<<20+1))
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %v", ErrPin, path, err)
	}
	if len(raw) > 16<<20 {
		return nil, fmt.Errorf("%w: %s is larger than 16 MiB", ErrPin, path)
	}
	if got := sha256.Sum256(raw); hex.EncodeToString(got[:]) != sha {
		return nil, fmt.Errorf("%w: %s is not the pinned %s", ErrPin, path, sha)
	}

	return raw, nil
}

func openRegular(path string) (*os.File, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, fmt.Errorf("%w: %q is not an absolute clean path", ErrPin, path)
	}
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %v", ErrPin, path, err)
	}
	f := os.NewFile(uintptr(fd), path)
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		f.Close()
		return nil, fmt.Errorf("%w: %s is not a regular file", ErrPin, path)
	}

	return f, nil
}

// Verify hashes the file now and compares it with the pin.
func (r FileRef) Verify() error {
	if !hex64.MatchString(r.SHA256) {
		return fmt.Errorf("%w: %s pin %q is not a sha256", ErrPin, r.Path, r.SHA256)
	}
	got, err := HashRegular(r.Path)
	if err != nil {
		return err
	}
	if got != r.SHA256 {
		return fmt.Errorf("%w: %s is %s, pinned %s", ErrPin, r.Path, got, r.SHA256)
	}

	return nil
}

// Toolchain is the resolved stage toolchain: each tool's path with its
// compiled pin, the interpreter, and the two candidate Go helpers the
// drivers call (d8lv2-gatea, d8lv3-tool), which must be clean builds of the
// candidate revision.
type Toolchain struct {
	Python    string
	Tools     map[Tool]FileRef
	GateATool FileRef
	D8LV3Tool FileRef
	// Measure reads a Go executable's identity (nil:
	// qualification.ExecutableBuild).
	Measure func(path string) (qualification.BuildIdentity, error)
}

// Verify re-hashes every tool (called at load and immediately before every
// stage launch) and checks the Go helpers' build identity.
func (t Toolchain) Verify(revision string) error {
	if !filepath.IsAbs(t.Python) {
		return fmt.Errorf("%w: interpreter %q is not absolute", ErrPin, t.Python)
	}
	if st, err := os.Stat(t.Python); err != nil || !st.Mode().IsRegular() {
		return fmt.Errorf("%w: interpreter %s: %v", ErrPin, t.Python, err)
	}
	for tool, pin := range ToolPins {
		ref, ok := t.Tools[tool]
		if !ok {
			return fmt.Errorf("%w: toolchain names no %s", ErrPin, tool)
		}
		if pin == "" && ref.SHA256 == "" {
			got, err := HashRegular(ref.Path)
			if err != nil {
				return err
			}
			t.Tools[tool] = FileRef{Path: ref.Path, SHA256: got}
			continue
		}
		if pin == "" {
			pin = ref.SHA256 // measured before: it must not have changed since
		}
		if ref.SHA256 != pin {
			return fmt.Errorf("%w: %s pin %s is not the compiled pin %s", ErrPin, tool, ref.SHA256, pin)
		}
		if err := ref.Verify(); err != nil {
			return err
		}
	}
	for _, h := range []FileRef{t.GateATool, t.D8LV3Tool} {
		if err := h.Verify(); err != nil {
			return err
		}
		measure := t.Measure
		if measure == nil {
			measure = qualification.ExecutableBuild
		}
		b, err := measure(h.Path)
		if err != nil {
			return fmt.Errorf("%w: %s build identity: %v", ErrPin, h.Path, err)
		}
		if b.VCSModified || b.VCSRevision != revision {
			return fmt.Errorf("%w: %s is revision %q vcs_modified=%t, the candidate is %q", ErrPin, h.Path, b.VCSRevision, b.VCSModified, revision)
		}
	}

	return nil
}

// driverFor is make_stages_c4.py driver_for: the Gate-A driver of a target
// kind and actuator.
func driverFor(kind, actuatorID string) Tool {
	switch {
	case kind == "workload_control":
		return ToolDriverL1A3
	case kind == "kafka":
		return ToolDriverKafka
	case actuatorID == "F-BAD-DEPLOY":
		return ToolDriverBad
	}

	return ToolDriverV5
}

// probeMode is make_stages_c4.py's probe mode per target kind.
var probeMode = map[string]string{"workload_control": "pod", "redis": "pod", "rabbitmq": "pod", "minio": "pod", "kafka": "pod",
	"kubernetes": "follow", "postgresql": "pg"}
