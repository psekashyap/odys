//go:build linux

package runfs

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

const (
	gate05OwnerUID = 10001
	gate05OwnerGID = 10001

	gate05BrainUID = 10002
	gate05BrainGID = 10002
)

func gate05IDs() AccessIDs {
	return AccessIDs{
		OwnerUID: gate05OwnerUID,
		OwnerGID: gate05OwnerGID,
		BrainUID: gate05BrainUID,
		BrainGID: gate05BrainGID,
	}
}

func gate05KernelRoot(
	t *testing.T,
) string {
	t.Helper()

	root, err := os.MkdirTemp(
		"/tmp",
		"arena-gate05-run-*",
	)
	if err != nil {
		t.Fatalf(
			"create kernel-test run root: %v",
			err,
		)
	}

	t.Cleanup(func() {
		_ = os.RemoveAll(root)
	})

	return root
}

func gate05ExecutableForBrain(
	t *testing.T,
) string {
	t.Helper()

	source, err := os.Executable()
	if err != nil {
		t.Fatalf(
			"resolve current test executable: %v",
			err,
		)
	}

	raw, err := os.ReadFile(source)
	if err != nil {
		t.Fatalf(
			"read current test executable %s: %v",
			source,
			err,
		)
	}

	directory, err := os.MkdirTemp(
		"/tmp",
		"arena-gate05-helper-*",
	)
	if err != nil {
		t.Fatalf(
			"create brain-executable directory: %v",
			err,
		)
	}

	if err := os.Chmod(
		directory,
		0o755,
	); err != nil {
		_ = os.RemoveAll(directory)
		t.Fatalf(
			"chmod brain-executable directory: %v",
			err,
		)
	}

	t.Cleanup(func() {
		_ = os.RemoveAll(directory)
	})

	target := filepath.Join(
		directory,
		"runfs.test",
	)

	if err := os.WriteFile(
		target,
		raw,
		0o755,
	); err != nil {
		t.Fatalf(
			"stage brain-executable test binary: %v",
			err,
		)
	}

	if err := os.Chmod(
		target,
		0o755,
	); err != nil {
		t.Fatalf(
			"chmod brain-executable test binary: %v",
			err,
		)
	}

	return target
}

func TestGate05PrepareCreatesExactPrivateLayout(
	t *testing.T,
) {
	if os.Geteuid() != 0 {
		t.Skip(
			"authoritative Gate05 permission proof requires root inside disposable Linux container",
		)
	}

	root := t.TempDir()

	layout, err := Prepare(
		root,
		gate05IDs(),
	)
	if err != nil {
		t.Fatalf(
			"prepare filesystem layout: %v",
			err,
		)
	}

	wantPaths := map[string]string{
		"root":    root,
		"obs":     filepath.Join(root, "obs"),
		"truth":   filepath.Join(root, "truth"),
		"worlds":  filepath.Join(root, "worlds"),
		"commits": filepath.Join(root, "commits"),
	}

	gotPaths := map[string]string{
		"root":    layout.Root,
		"obs":     layout.Obs,
		"truth":   layout.Truth,
		"worlds":  layout.Worlds,
		"commits": layout.Commits,
	}

	if !reflect.DeepEqual(
		gotPaths,
		wantPaths,
	) {
		t.Fatalf(
			"layout paths=%v want=%v",
			gotPaths,
			wantPaths,
		)
	}

	tests := []struct {
		name string
		path string
		mode os.FileMode
		uid  uint32
		gid  uint32
	}{
		{
			name: "root",
			path: layout.Root,
			mode: 0o710,
			uid:  gate05OwnerUID,
			gid:  gate05BrainGID,
		},
		{
			name: "obs",
			path: layout.Obs,
			mode: 0o750,
			uid:  gate05OwnerUID,
			gid:  gate05BrainGID,
		},
		{
			name: "truth",
			path: layout.Truth,
			mode: 0o700,
			uid:  gate05OwnerUID,
			gid:  gate05OwnerGID,
		},
		{
			name: "worlds",
			path: layout.Worlds,
			mode: 0o700,
			uid:  gate05OwnerUID,
			gid:  gate05OwnerGID,
		},
		{
			name: "commits",
			path: layout.Commits,
			mode: 0o770,
			uid:  gate05OwnerUID,
			gid:  gate05BrainGID,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			info, err := os.Stat(tc.path)
			if err != nil {
				t.Fatalf(
					"stat %s: %v",
					tc.path,
					err,
				)
			}

			if !info.IsDir() {
				t.Fatalf(
					"%s is not a directory",
					tc.path,
				)
			}

			if got := info.Mode().Perm(); got != tc.mode {
				t.Fatalf(
					"%s mode=%#o want=%#o",
					tc.path,
					got,
					tc.mode,
				)
			}

			stat, ok := info.Sys().(*syscall.Stat_t)
			if !ok {
				t.Fatalf(
					"%s stat type=%T want *syscall.Stat_t",
					tc.path,
					info.Sys(),
				)
			}

			if stat.Uid != tc.uid ||
				stat.Gid != tc.gid {
				t.Fatalf(
					"%s ownership=%d:%d want=%d:%d",
					tc.path,
					stat.Uid,
					stat.Gid,
					tc.uid,
					tc.gid,
				)
			}
		})
	}
}

func TestGate05ArtifactWritersApplyLeastPrivilege(
	t *testing.T,
) {
	if os.Geteuid() != 0 {
		t.Skip(
			"authoritative Gate05 permission proof requires root inside disposable Linux container",
		)
	}

	layout, err := Prepare(
		t.TempDir(),
		gate05IDs(),
	)
	if err != nil {
		t.Fatalf(
			"prepare filesystem layout: %v",
			err,
		)
	}

	if err := WriteObservation(
		layout,
		"episode-001.json",
		[]byte("observation\n"),
		gate05IDs(),
	); err != nil {
		t.Fatalf(
			"write observation: %v",
			err,
		)
	}

	if err := WriteTruth(
		layout,
		"episode-001.json",
		[]byte("truth\n"),
		gate05IDs(),
	); err != nil {
		t.Fatalf(
			"write truth: %v",
			err,
		)
	}

	if err := WriteWorld(
		layout,
		"world-001.json",
		[]byte("world\n"),
		gate05IDs(),
	); err != nil {
		t.Fatalf(
			"write world: %v",
			err,
		)
	}

	tests := []struct {
		name string
		path string
		mode os.FileMode
		uid  uint32
		gid  uint32
	}{
		{
			name: "observation",
			path: filepath.Join(
				layout.Obs,
				"episode-001.json",
			),
			mode: 0o640,
			uid:  gate05OwnerUID,
			gid:  gate05BrainGID,
		},
		{
			name: "truth",
			path: filepath.Join(
				layout.Truth,
				"episode-001.json",
			),
			mode: 0o600,
			uid:  gate05OwnerUID,
			gid:  gate05OwnerGID,
		},
		{
			name: "world",
			path: filepath.Join(
				layout.Worlds,
				"world-001.json",
			),
			mode: 0o600,
			uid:  gate05OwnerUID,
			gid:  gate05OwnerGID,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			info, err := os.Stat(tc.path)
			if err != nil {
				t.Fatalf(
					"stat %s: %v",
					tc.path,
					err,
				)
			}

			if got := info.Mode().Perm(); got != tc.mode {
				t.Fatalf(
					"%s mode=%#o want=%#o",
					tc.path,
					got,
					tc.mode,
				)
			}

			stat, ok := info.Sys().(*syscall.Stat_t)
			if !ok {
				t.Fatalf(
					"%s stat type=%T want *syscall.Stat_t",
					tc.path,
					info.Sys(),
				)
			}

			if stat.Uid != tc.uid ||
				stat.Gid != tc.gid {
				t.Fatalf(
					"%s ownership=%d:%d want=%d:%d",
					tc.path,
					stat.Uid,
					stat.Gid,
					tc.uid,
					tc.gid,
				)
			}
		})
	}
}

func TestGate05BrainAccessIsActuallyEnforcedByLinuxKernel(
	t *testing.T,
) {
	if os.Geteuid() != 0 {
		t.Skip(
			"authoritative Gate05 kernel proof requires root inside disposable Linux container",
		)
	}

	layout, err := Prepare(
		gate05KernelRoot(t),
		gate05IDs(),
	)
	if err != nil {
		t.Fatalf(
			"prepare filesystem layout: %v",
			err,
		)
	}

	if err := WriteObservation(
		layout,
		"episode.json",
		[]byte("safe-observation\n"),
		gate05IDs(),
	); err != nil {
		t.Fatalf(
			"write observation: %v",
			err,
		)
	}

	if err := WriteTruth(
		layout,
		"episode.json",
		[]byte("private-truth\n"),
		gate05IDs(),
	); err != nil {
		t.Fatalf(
			"write truth: %v",
			err,
		)
	}

	if err := WriteWorld(
		layout,
		"world.json",
		[]byte("private-world\n"),
		gate05IDs(),
	); err != nil {
		t.Fatalf(
			"write world: %v",
			err,
		)
	}

	helperExecutable := gate05ExecutableForBrain(t)

	runAsBrain := func(
		action string,
		path string,
	) error {
		t.Helper()

		cmd := exec.Command(
			helperExecutable,
			"-test.run=^TestGate05BrainAccessHelper$",
		)

		cmd.Env = append(
			os.Environ(),
			"ARENA_GATE05_HELPER=1",
			"ARENA_GATE05_ACTION="+action,
			"ARENA_GATE05_PATH="+path,
		)

		cmd.SysProcAttr = &syscall.SysProcAttr{
			Credential: &syscall.Credential{
				Uid: gate05BrainUID,
				Gid: gate05BrainGID,
				Groups: []uint32{
					gate05BrainGID,
				},
			},
		}

		return cmd.Run()
	}

	assertAllowed := func(
		action string,
		path string,
	) {
		t.Helper()

		if err := runAsBrain(
			action,
			path,
		); err != nil {
			t.Fatalf(
				"brain action %s on %s unexpectedly denied: %v",
				action,
				path,
				err,
			)
		}
	}

	assertDenied := func(
		action string,
		path string,
	) {
		t.Helper()

		if err := runAsBrain(
			action,
			path,
		); err == nil {
			t.Fatalf(
				"brain action %s on %s unexpectedly allowed",
				action,
				path,
			)
		}
	}

	assertAllowed(
		"read",
		filepath.Join(
			layout.Obs,
			"episode.json",
		),
	)

	assertAllowed(
		"create",
		filepath.Join(
			layout.Commits,
			"decision.json",
		),
	)

	assertDenied(
		"overwrite",
		filepath.Join(
			layout.Obs,
			"episode.json",
		),
	)

	assertDenied(
		"read",
		filepath.Join(
			layout.Truth,
			"episode.json",
		),
	)

	assertDenied(
		"read",
		filepath.Join(
			layout.Worlds,
			"world.json",
		),
	)

	assertDenied(
		"create",
		filepath.Join(
			layout.Truth,
			"brain-write.json",
		),
	)

	assertDenied(
		"create",
		filepath.Join(
			layout.Worlds,
			"brain-write.json",
		),
	)
}

func TestGate05BrainAccessHelper(t *testing.T) {
	if os.Getenv(
		"ARENA_GATE05_HELPER",
	) != "1" {
		return
	}

	action := os.Getenv(
		"ARENA_GATE05_ACTION",
	)

	path := os.Getenv(
		"ARENA_GATE05_PATH",
	)

	switch action {
	case "read":
		if _, err := os.ReadFile(path); err != nil {
			t.Fatal(err)
		}

	case "create":
		if err := os.WriteFile(
			path,
			[]byte("brain\n"),
			0o600,
		); err != nil {
			t.Fatal(err)
		}

	case "overwrite":
		file, err := os.OpenFile(
			path,
			os.O_WRONLY|os.O_TRUNC,
			0,
		)
		if err != nil {
			t.Fatal(err)
		}

		if _, err := file.Write(
			[]byte("brain-overwrite\n"),
		); err != nil {
			_ = file.Close()
			t.Fatal(err)
		}

		if err := file.Close(); err != nil {
			t.Fatal(err)
		}

	default:
		t.Fatalf(
			"unknown helper action %q",
			action,
		)
	}
}

func TestGate05ArtifactNamesCannotEscapeAssignedDirectory(
	t *testing.T,
) {
	if os.Geteuid() != 0 {
		t.Skip(
			"authoritative Gate05 proof requires Linux container",
		)
	}

	layout, err := Prepare(
		t.TempDir(),
		gate05IDs(),
	)
	if err != nil {
		t.Fatalf(
			"prepare filesystem layout: %v",
			err,
		)
	}

	attacks := []string{
		"",
		".",
		"..",
		"../truth/leak.json",
		"subdir/file.json",
		"/tmp/escape.json",
		`..\truth\leak.json`,
	}

	for _, name := range attacks {
		t.Run(
			fmt.Sprintf("%q", name),
			func(t *testing.T) {
				if err := WriteObservation(
					layout,
					name,
					[]byte("attack"),
					gate05IDs(),
				); err == nil {
					t.Fatalf(
						"unsafe observation filename accepted: %q",
						name,
					)
				}

				if err := WriteTruth(
					layout,
					name,
					[]byte("attack"),
					gate05IDs(),
				); err == nil {
					t.Fatalf(
						"unsafe truth filename accepted: %q",
						name,
					)
				}

				if err := WriteWorld(
					layout,
					name,
					[]byte("attack"),
					gate05IDs(),
				); err == nil {
					t.Fatalf(
						"unsafe world filename accepted: %q",
						name,
					)
				}
			},
		)
	}
}

func TestGate05PrepareRejectsSymlinkedSecurityDirectories(
	t *testing.T,
) {
	if os.Geteuid() != 0 {
		t.Skip(
			"authoritative Gate05 proof requires Linux container",
		)
	}

	for _, name := range []string{
		"obs",
		"truth",
		"worlds",
		"commits",
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			external := t.TempDir()

			link := filepath.Join(
				root,
				name,
			)

			if err := os.Symlink(
				external,
				link,
			); err != nil {
				t.Fatalf(
					"create hostile symlink: %v",
					err,
				)
			}

			if _, err := Prepare(
				root,
				gate05IDs(),
			); err == nil {
				t.Fatalf(
					"Prepare followed hostile %s symlink",
					name,
				)
			}
		})
	}
}

func TestGate05IDsRemainStableInHelperEnvironment(
	t *testing.T,
) {
	if os.Getenv(
		"ARENA_GATE05_HELPER",
	) != "1" {
		return
	}

	gotUID := strconv.Itoa(
		os.Geteuid(),
	)

	if gotUID != strconv.Itoa(
		gate05BrainUID,
	) {
		t.Fatalf(
			"helper uid=%s want=%d",
			gotUID,
			gate05BrainUID,
		)
	}
}

func TestGate05PathsContainNoPrivateAliasConfusion(
	t *testing.T,
) {
	if os.Geteuid() != 0 {
		t.Skip(
			"authoritative Gate05 proof requires Linux container",
		)
	}

	layout, err := Prepare(
		t.TempDir(),
		gate05IDs(),
	)
	if err != nil {
		t.Fatalf(
			"prepare filesystem layout: %v",
			err,
		)
	}

	paths := []string{
		layout.Obs,
		layout.Truth,
		layout.Worlds,
		layout.Commits,
	}

	seen := make(
		map[string]struct{},
		len(paths),
	)

	for _, path := range paths {
		resolved, err := filepath.EvalSymlinks(
			path,
		)
		if err != nil {
			t.Fatalf(
				"resolve %s: %v",
				path,
				err,
			)
		}

		if _, exists := seen[resolved]; exists {
			t.Fatalf(
				"security directories alias same filesystem path: %s",
				resolved,
			)
		}

		seen[resolved] = struct{}{}
	}

	if strings.Contains(
		layout.Obs,
		string(filepath.Separator)+"truth",
	) {
		t.Fatal(
			"obs path unexpectedly nested under truth",
		)
	}
}
