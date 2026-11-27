//go:build linux

package runfs

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
)

func TestGate05PreexistingArtifactSymlinkCannotRedirectOwnerWriter(
	t *testing.T,
) {
	if os.Geteuid() != 0 {
		t.Skip(
			"authoritative Gate05 proof requires root inside disposable Linux container",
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

	external, err := os.MkdirTemp(
		"/tmp",
		"arena-gate05-external-*",
	)
	if err != nil {
		t.Fatalf(
			"create external directory: %v",
			err,
		)
	}
	t.Cleanup(func() {
		_ = os.RemoveAll(external)
	})

	type writerFunc func(
		Layout,
		string,
		[]byte,
		AccessIDs,
	) error

	tests := []struct {
		name      string
		directory string
		writer    writerFunc
	}{
		{
			name:      "observation",
			directory: layout.Obs,
			writer:    WriteObservation,
		},
		{
			name:      "truth",
			directory: layout.Truth,
			writer:    WriteTruth,
		},
		{
			name:      "world",
			directory: layout.Worlds,
			writer:    WriteWorld,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			target := filepath.Join(
				external,
				tc.name+"-target",
			)

			const sentinel = "external-sentinel\n"

			if err := os.WriteFile(
				target,
				[]byte(sentinel),
				0o600,
			); err != nil {
				t.Fatalf(
					"create external target: %v",
					err,
				)
			}

			link := filepath.Join(
				tc.directory,
				tc.name+".json",
			)

			if err := os.Symlink(
				target,
				link,
			); err != nil {
				t.Fatalf(
					"create hostile artifact symlink: %v",
					err,
				)
			}

			if err := tc.writer(
				layout,
				tc.name+".json",
				[]byte("owner-overwrite\n"),
				gate05IDs(),
			); err == nil {
				t.Fatal(
					"owner writer unexpectedly followed hostile artifact symlink",
				)
			}

			got, err := os.ReadFile(target)
			if err != nil {
				t.Fatalf(
					"read external target after rejected write: %v",
					err,
				)
			}

			if string(got) != sentinel {
				t.Fatalf(
					"external target changed through symlink: got=%q want=%q",
					string(got),
					sentinel,
				)
			}
		})
	}
}

func TestGate05PrepareRepairsOwnedDirectoryPolicy(
	t *testing.T,
) {
	if os.Geteuid() != 0 {
		t.Skip(
			"authoritative Gate05 proof requires root inside disposable Linux container",
		)
	}

	root := gate05KernelRoot(t)

	layout, err := Prepare(
		root,
		gate05IDs(),
	)
	if err != nil {
		t.Fatalf(
			"initial Prepare: %v",
			err,
		)
	}

	type expectation struct {
		path string
		mode os.FileMode
		uid  uint32
		gid  uint32
	}

	expected := []expectation{
		{
			path: layout.Root,
			mode: 0o710,
			uid:  gate05OwnerUID,
			gid:  gate05BrainGID,
		},
		{
			path: layout.Obs,
			mode: 0o750,
			uid:  gate05OwnerUID,
			gid:  gate05BrainGID,
		},
		{
			path: layout.Truth,
			mode: 0o700,
			uid:  gate05OwnerUID,
			gid:  gate05OwnerGID,
		},
		{
			path: layout.Worlds,
			mode: 0o700,
			uid:  gate05OwnerUID,
			gid:  gate05OwnerGID,
		},
		{
			path: layout.Commits,
			mode: 0o770,
			uid:  gate05OwnerUID,
			gid:  gate05BrainGID,
		},
	}

	for _, item := range expected {
		if err := os.Chown(
			item.path,
			0,
			0,
		); err != nil {
			t.Fatalf(
				"damage ownership %s: %v",
				item.path,
				err,
			)
		}

		if err := os.Chmod(
			item.path,
			0o777,
		); err != nil {
			t.Fatalf(
				"damage mode %s: %v",
				item.path,
				err,
			)
		}
	}

	repaired, err := Prepare(
		root,
		gate05IDs(),
	)
	if err != nil {
		t.Fatalf(
			"repair Prepare: %v",
			err,
		)
	}

	if repaired != layout {
		t.Fatalf(
			"repair changed layout: got=%+v want=%+v",
			repaired,
			layout,
		)
	}

	for _, item := range expected {
		info, err := os.Stat(
			item.path,
		)
		if err != nil {
			t.Fatalf(
				"stat repaired path %s: %v",
				item.path,
				err,
			)
		}

		if got := info.Mode().Perm(); got != item.mode {
			t.Fatalf(
				"%s repaired mode=%#o want=%#o",
				item.path,
				got,
				item.mode,
			)
		}

		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			t.Fatalf(
				"%s stat type=%T want *syscall.Stat_t",
				item.path,
				info.Sys(),
			)
		}

		if stat.Uid != item.uid ||
			stat.Gid != item.gid {
			t.Fatalf(
				"%s repaired ownership=%d:%d want=%d:%d",
				item.path,
				stat.Uid,
				stat.Gid,
				item.uid,
				item.gid,
			)
		}
	}
}

func TestGate05OwnerWriterRepairsExistingArtifactPolicy(
	t *testing.T,
) {
	if os.Geteuid() != 0 {
		t.Skip(
			"authoritative Gate05 proof requires root inside disposable Linux container",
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

	type writerFunc func(
		Layout,
		string,
		[]byte,
		AccessIDs,
	) error

	tests := []struct {
		name      string
		directory string
		writer    writerFunc
		mode      os.FileMode
		gid       uint32
	}{
		{
			name:      "observation",
			directory: layout.Obs,
			writer:    WriteObservation,
			mode:      0o640,
			gid:       gate05BrainGID,
		},
		{
			name:      "truth",
			directory: layout.Truth,
			writer:    WriteTruth,
			mode:      0o600,
			gid:       gate05OwnerGID,
		},
		{
			name:      "world",
			directory: layout.Worlds,
			writer:    WriteWorld,
			mode:      0o600,
			gid:       gate05OwnerGID,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			filename := tc.name + ".json"

			if err := tc.writer(
				layout,
				filename,
				[]byte("first\n"),
				gate05IDs(),
			); err != nil {
				t.Fatalf(
					"initial owner write: %v",
					err,
				)
			}

			path := filepath.Join(
				tc.directory,
				filename,
			)

			if err := os.Chown(
				path,
				0,
				0,
			); err != nil {
				t.Fatalf(
					"damage artifact ownership: %v",
					err,
				)
			}

			if err := os.Chmod(
				path,
				0o666,
			); err != nil {
				t.Fatalf(
					"damage artifact mode: %v",
					err,
				)
			}

			if err := tc.writer(
				layout,
				filename,
				[]byte("repaired\n"),
				gate05IDs(),
			); err != nil {
				t.Fatalf(
					"owner rewrite/repair: %v",
					err,
				)
			}

			info, err := os.Stat(path)
			if err != nil {
				t.Fatalf(
					"stat repaired artifact: %v",
					err,
				)
			}

			if got := info.Mode().Perm(); got != tc.mode {
				t.Fatalf(
					"repaired artifact mode=%#o want=%#o",
					got,
					tc.mode,
				)
			}

			stat, ok := info.Sys().(*syscall.Stat_t)
			if !ok {
				t.Fatalf(
					"artifact stat type=%T want *syscall.Stat_t",
					info.Sys(),
				)
			}

			if stat.Uid != gate05OwnerUID ||
				stat.Gid != tc.gid {
				t.Fatalf(
					"repaired artifact ownership=%d:%d want=%d:%d",
					stat.Uid,
					stat.Gid,
					gate05OwnerUID,
					tc.gid,
				)
			}

			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf(
					"read repaired artifact: %v",
					err,
				)
			}

			if string(raw) != "repaired\n" {
				t.Fatalf(
					"repaired artifact content=%q want repaired",
					string(raw),
				)
			}
		})
	}
}

func TestGate05BrainCanTraverseButCannotListRunRoot(
	t *testing.T,
) {
	if os.Geteuid() != 0 {
		t.Skip(
			"authoritative Gate05 proof requires root inside disposable Linux container",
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
		[]byte("safe\n"),
		gate05IDs(),
	); err != nil {
		t.Fatalf(
			"write observation: %v",
			err,
		)
	}

	helper := gate05ExecutableForBrain(t)

	runAsBrain := func(
		action string,
		path string,
	) error {
		t.Helper()

		cmd := exec.Command(
			helper,
			"-test.run=^TestGate05HardeningHelper$",
		)

		cmd.Env = append(
			os.Environ(),
			"ARENA_GATE05_HARDENING_HELPER=1",
			"ARENA_GATE05_HARDENING_ACTION="+action,
			"ARENA_GATE05_HARDENING_PATH="+path,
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

	if err := runAsBrain(
		"read",
		filepath.Join(
			layout.Obs,
			"episode.json",
		),
	); err != nil {
		t.Fatalf(
			"brain could not traverse root to authorized observation: %v",
			err,
		)
	}

	if err := runAsBrain(
		"list",
		layout.Root,
	); err == nil {
		t.Fatal(
			"brain unexpectedly listed 0710 run root",
		)
	}
}

func TestGate05HardeningHelper(t *testing.T) {
	if os.Getenv(
		"ARENA_GATE05_HARDENING_HELPER",
	) != "1" {
		return
	}

	action := os.Getenv(
		"ARENA_GATE05_HARDENING_ACTION",
	)

	path := os.Getenv(
		"ARENA_GATE05_HARDENING_PATH",
	)

	switch action {
	case "read":
		if _, err := os.ReadFile(path); err != nil {
			t.Fatal(err)
		}

	case "list":
		if _, err := os.ReadDir(path); err != nil {
			t.Fatal(err)
		}

	default:
		t.Fatalf(
			"unknown hardening helper action %q",
			action,
		)
	}
}
