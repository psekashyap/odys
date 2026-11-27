package runfs

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/psekashyap/odys/arena/internal/safefs"
)

type AccessIDs struct {
	OwnerUID int
	OwnerGID int
	BrainUID int
	BrainGID int
}

type Layout struct {
	Root    string
	Obs     string
	Truth   string
	Worlds  string
	Commits string
}

func (ids AccessIDs) validate() error {
	for name, value := range map[string]int{
		"owner UID": valueOrZero(ids.OwnerUID),
		"owner GID": valueOrZero(ids.OwnerGID),
		"brain UID": valueOrZero(ids.BrainUID),
		"brain GID": valueOrZero(ids.BrainGID),
	} {
		if value <= 0 {
			return fmt.Errorf(
				"%s must be positive",
				name,
			)
		}
	}

	if ids.OwnerUID == ids.BrainUID {
		return fmt.Errorf(
			"owner UID and brain UID must differ",
		)
	}

	return nil
}

func valueOrZero(value int) int {
	return value
}

func Prepare(
	root string,
	ids AccessIDs,
) (Layout, error) {
	if err := ids.validate(); err != nil {
		return Layout{}, fmt.Errorf(
			"validate filesystem identities: %w",
			err,
		)
	}

	if root == "" {
		return Layout{}, fmt.Errorf(
			"run filesystem root is required",
		)
	}

	if strings.TrimSpace(root) != root {
		return Layout{}, fmt.Errorf(
			"run filesystem root must not contain surrounding whitespace",
		)
	}

	root = filepath.Clean(root)

	if err := ensureDirectory(
		root,
		0o710,
		ids.OwnerUID,
		ids.BrainGID,
		true,
	); err != nil {
		return Layout{}, fmt.Errorf(
			"prepare run root: %w",
			err,
		)
	}

	layout := Layout{
		Root: root,
		Obs: filepath.Join(
			root,
			"obs",
		),
		Truth: filepath.Join(
			root,
			"truth",
		),
		Worlds: filepath.Join(
			root,
			"worlds",
		),
		Commits: filepath.Join(
			root,
			"commits",
		),
	}

	directories := []struct {
		name string
		path string
		mode os.FileMode
		uid  int
		gid  int
	}{
		{
			name: "obs",
			path: layout.Obs,
			mode: 0o750,
			uid:  ids.OwnerUID,
			gid:  ids.BrainGID,
		},
		{
			name: "truth",
			path: layout.Truth,
			mode: 0o700,
			uid:  ids.OwnerUID,
			gid:  ids.OwnerGID,
		},
		{
			name: "worlds",
			path: layout.Worlds,
			mode: 0o700,
			uid:  ids.OwnerUID,
			gid:  ids.OwnerGID,
		},
		{
			name: "commits",
			path: layout.Commits,
			mode: 0o770,
			uid:  ids.OwnerUID,
			gid:  ids.BrainGID,
		},
	}

	for _, directory := range directories {
		if err := ensureDirectory(
			directory.path,
			directory.mode,
			directory.uid,
			directory.gid,
			false,
		); err != nil {
			return Layout{}, fmt.Errorf(
				"prepare %s directory: %w",
				directory.name,
				err,
			)
		}
	}

	return layout, nil
}

func WriteObservation(
	layout Layout,
	name string,
	data []byte,
	ids AccessIDs,
) error {
	return writeArtifact(
		layout.Obs,
		name,
		data,
		0o640,
		ids.OwnerUID,
		ids.BrainGID,
		ids,
	)
}

func WriteTruth(
	layout Layout,
	name string,
	data []byte,
	ids AccessIDs,
) error {
	return writeArtifact(
		layout.Truth,
		name,
		data,
		0o600,
		ids.OwnerUID,
		ids.OwnerGID,
		ids,
	)
}

func WriteWorld(
	layout Layout,
	name string,
	data []byte,
	ids AccessIDs,
) error {
	return writeArtifact(
		layout.Worlds,
		name,
		data,
		0o600,
		ids.OwnerUID,
		ids.OwnerGID,
		ids,
	)
}

func ensureDirectory(
	path string,
	mode os.FileMode,
	uid int,
	gid int,
	allowCreate bool,
) error {
	directory, err := safefs.EnsureDirectory(
		path,
		mode,
		uid,
		gid,
		allowCreate,
	)
	if err != nil {
		return fmt.Errorf(
			"prepare security directory %s: %w",
			path,
			err,
		)
	}

	if err := directory.Close(); err != nil {
		return fmt.Errorf(
			"close prepared security directory %s: %w",
			path,
			err,
		)
	}

	return nil
}

func writeArtifact(
	directory string,
	name string,
	data []byte,
	mode os.FileMode,
	uid int,
	gid int,
	ids AccessIDs,
) error {
	if err := ids.validate(); err != nil {
		return fmt.Errorf(
			"validate filesystem identities: %w",
			err,
		)
	}

	if err := validateArtifactName(
		name,
	); err != nil {
		return err
	}

	directoryHandle, err :=
		safefs.OpenDirectory(
			directory,
		)
	if err != nil {
		return fmt.Errorf(
			"open artifact directory securely %s: %w",
			directory,
			err,
		)
	}
	defer func() {
		_ = directoryHandle.Close()
	}()

	if err := safefs.AtomicReplace(
		directoryHandle,
		name,
		data,
		mode,
		uid,
		gid,
	); err != nil {
		return fmt.Errorf(
			"atomically replace artifact %s: %w",
			filepath.Join(
				directory,
				name,
			),
			err,
		)
	}

	return nil
}

func validateArtifactName(
	name string,
) error {
	if name == "" {
		return fmt.Errorf(
			"artifact filename is required",
		)
	}

	if strings.TrimSpace(name) != name {
		return fmt.Errorf(
			"artifact filename must not contain surrounding whitespace",
		)
	}

	if name == "." ||
		name == ".." {
		return fmt.Errorf(
			"artifact filename %q is forbidden",
			name,
		)
	}

	if filepath.IsAbs(name) {
		return fmt.Errorf(
			"artifact filename %q must not be absolute",
			name,
		)
	}

	if strings.Contains(
		name,
		"/",
	) ||
		strings.Contains(
			name,
			"\\",
		) {
		return fmt.Errorf(
			"artifact filename %q must be a single path component",
			name,
		)
	}

	if filepath.Base(name) != name {
		return fmt.Errorf(
			"artifact filename %q escapes assigned directory",
			name,
		)
	}

	return nil
}
