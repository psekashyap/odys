package safefs

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

var ErrDestinationExists = errors.New(
	"safe filesystem destination already exists",
)

const (
	tempPrefix      = ".arena-tmp-"
	tempRandomBytes = 16
	tempAttempts    = 32
)

func OpenDirectory(
	name string,
) (*os.File, error) {
	return walkDirectory(
		name,
		false,
		0,
		-1,
		-1,
		false,
	)
}

func EnsureDirectory(
	name string,
	mode os.FileMode,
	uid int,
	gid int,
	createParents bool,
) (*os.File, error) {
	return walkDirectory(
		name,
		true,
		mode,
		uid,
		gid,
		createParents,
	)
}

func walkDirectory(
	name string,
	ensureFinal bool,
	mode os.FileMode,
	uid int,
	gid int,
	createParents bool,
) (*os.File, error) {
	if name == "" {
		return nil, fmt.Errorf(
			"safe filesystem directory path is required",
		)
	}
	if strings.TrimSpace(name) != name {
		return nil, fmt.Errorf(
			"safe filesystem directory path has surrounding whitespace",
		)
	}

	if err := rejectParentTraversal(
		name,
	); err != nil {
		return nil, err
	}

	clean := filepath.Clean(name)

	start := "."
	if filepath.IsAbs(clean) {
		start = string(filepath.Separator)
	}

	currentFD, err := unix.Open(
		start,
		unix.O_RDONLY|
			unix.O_DIRECTORY|
			unix.O_CLOEXEC,
		0,
	)
	if err != nil {
		return nil, fmt.Errorf(
			"open safe filesystem traversal root %q: %w",
			start,
			err,
		)
	}

	closeCurrent := true
	defer func() {
		if closeCurrent {
			_ = unix.Close(currentFD)
		}
	}()

	components := strings.Split(
		clean,
		string(filepath.Separator),
	)

	meaningful := make(
		[]string,
		0,
		len(components),
	)

	for _, component := range components {
		switch component {
		case "", ".":
			continue
		default:
			meaningful = append(
				meaningful,
				component,
			)
		}
	}

	for index, component := range meaningful {
		final := index == len(meaningful)-1

		nextFD, openErr := unix.Openat(
			currentFD,
			component,
			unix.O_RDONLY|
				unix.O_DIRECTORY|
				unix.O_NOFOLLOW|
				unix.O_CLOEXEC,
			0,
		)

		if openErr != nil &&
			errors.Is(
				openErr,
				unix.ENOENT,
			) &&
			ensureFinal {

			mayCreate :=
				createParents || final

			if !mayCreate {
				return nil, fmt.Errorf(
					"safe filesystem ancestor %q does not exist",
					component,
				)
			}

			if mkdirErr := unix.Mkdirat(
				currentFD,
				component,
				0o700,
			); mkdirErr != nil &&
				!errors.Is(
					mkdirErr,
					unix.EEXIST,
				) {
				return nil, fmt.Errorf(
					"create safe filesystem directory component %q: %w",
					component,
					mkdirErr,
				)
			}

			nextFD, openErr = unix.Openat(
				currentFD,
				component,
				unix.O_RDONLY|
					unix.O_DIRECTORY|
					unix.O_NOFOLLOW|
					unix.O_CLOEXEC,
				0,
			)
		}

		if openErr != nil {
			return nil, fmt.Errorf(
				"open safe filesystem directory component %q without following symlinks: %w",
				component,
				openErr,
			)
		}

		if err := unix.Close(
			currentFD,
		); err != nil {
			_ = unix.Close(nextFD)

			return nil, fmt.Errorf(
				"close safe filesystem parent directory: %w",
				err,
			)
		}

		currentFD = nextFD
	}

	result := os.NewFile(
		uintptr(currentFD),
		clean,
	)
	if result == nil {
		return nil, fmt.Errorf(
			"construct safe filesystem directory handle for %q",
			clean,
		)
	}

	closeCurrent = false

	if ensureFinal {
		if uid >= 0 || gid >= 0 {
			if err := result.Chown(
				uid,
				gid,
			); err != nil {
				_ = result.Close()

				return nil, fmt.Errorf(
					"chown safe filesystem directory %q: %w",
					clean,
					err,
				)
			}
		}

		if err := result.Chmod(
			mode,
		); err != nil {
			_ = result.Close()

			return nil, fmt.Errorf(
				"chmod safe filesystem directory %q: %w",
				clean,
				err,
			)
		}
	}

	return result, nil
}

func rejectParentTraversal(
	name string,
) error {
	components := strings.FieldsFunc(
		name,
		func(r rune) bool {
			return r == '/' ||
				r == '\\'
		},
	)

	for _, component := range components {
		if component == ".." {
			return fmt.Errorf(
				"safe filesystem directory path must not contain parent traversal",
			)
		}
	}

	return nil
}

func AtomicReplace(
	directory *os.File,
	name string,
	data []byte,
	mode os.FileMode,
	uid int,
	gid int,
) error {
	if err := validateDirectoryAndName(
		directory,
		name,
	); err != nil {
		return err
	}

	if _, err := destinationState(
		directory,
		name,
	); err != nil {
		return err
	}

	tempName, err := writeCompletedTemp(
		directory,
		data,
		mode,
		uid,
		gid,
	)
	if err != nil {
		return err
	}

	tempPresent := true
	defer func() {
		if tempPresent {
			_ = unix.Unlinkat(
				int(directory.Fd()),
				tempName,
				0,
			)
		}
	}()

	if err := unix.Renameat(
		int(directory.Fd()),
		tempName,
		int(directory.Fd()),
		name,
	); err != nil {
		return fmt.Errorf(
			"atomically replace safe filesystem artifact %q: %w",
			name,
			err,
		)
	}

	tempPresent = false

	if err := syncDirectory(
		directory,
	); err != nil {
		return fmt.Errorf(
			"sync directory after atomic replacement of %q: %w",
			name,
			err,
		)
	}

	return nil
}

func AtomicCreate(
	directory *os.File,
	name string,
	data []byte,
	mode os.FileMode,
	uid int,
	gid int,
) error {
	if err := validateDirectoryAndName(
		directory,
		name,
	); err != nil {
		return err
	}

	exists, err := destinationState(
		directory,
		name,
	)
	if err != nil {
		return err
	}
	if exists {
		return ErrDestinationExists
	}

	tempName, err := writeCompletedTemp(
		directory,
		data,
		mode,
		uid,
		gid,
	)
	if err != nil {
		return err
	}

	tempPresent := true
	defer func() {
		if tempPresent {
			_ = unix.Unlinkat(
				int(directory.Fd()),
				tempName,
				0,
			)
		}
	}()

	if err := unix.Linkat(
		int(directory.Fd()),
		tempName,
		int(directory.Fd()),
		name,
		0,
	); err != nil {
		if errors.Is(
			err,
			unix.EEXIST,
		) {
			return ErrDestinationExists
		}

		return fmt.Errorf(
			"atomically publish safe filesystem artifact %q without replacement: %w",
			name,
			err,
		)
	}

	if err := unix.Unlinkat(
		int(directory.Fd()),
		tempName,
		0,
	); err != nil {
		return fmt.Errorf(
			"remove safe filesystem temporary link %q after publication: %w",
			tempName,
			err,
		)
	}

	tempPresent = false

	if err := syncDirectory(
		directory,
	); err != nil {
		return fmt.Errorf(
			"sync directory after atomic publication of %q: %w",
			name,
			err,
		)
	}

	return nil
}

func ReadRegularFile(
	directory *os.File,
	name string,
) ([]byte, os.FileMode, error) {
	if err := validateDirectoryAndName(
		directory,
		name,
	); err != nil {
		return nil, 0, err
	}

	fd, err := unix.Openat(
		int(directory.Fd()),
		name,
		unix.O_RDONLY|
			unix.O_NOFOLLOW|
			unix.O_CLOEXEC,
		0,
	)
	if err != nil {
		return nil, 0, fmt.Errorf(
			"open safe filesystem artifact %q without following symlinks: %w",
			name,
			err,
		)
	}

	file := os.NewFile(
		uintptr(fd),
		name,
	)
	if file == nil {
		_ = unix.Close(fd)

		return nil, 0, fmt.Errorf(
			"construct safe filesystem artifact handle for %q",
			name,
		)
	}
	defer func() {
		_ = file.Close()
	}()

	info, err := file.Stat()
	if err != nil {
		return nil, 0, fmt.Errorf(
			"fstat safe filesystem artifact %q: %w",
			name,
			err,
		)
	}

	if !info.Mode().IsRegular() {
		return nil, 0, fmt.Errorf(
			"safe filesystem artifact %q is not a regular file",
			name,
		)
	}

	raw, err := io.ReadAll(file)
	if err != nil {
		return nil, 0, fmt.Errorf(
			"read safe filesystem artifact %q: %w",
			name,
			err,
		)
	}

	return raw, info.Mode(), nil
}

func destinationState(
	directory *os.File,
	name string,
) (bool, error) {
	var stat unix.Stat_t

	err := unix.Fstatat(
		int(directory.Fd()),
		name,
		&stat,
		unix.AT_SYMLINK_NOFOLLOW,
	)

	if errors.Is(
		err,
		unix.ENOENT,
	) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf(
			"inspect safe filesystem destination %q: %w",
			name,
			err,
		)
	}

	switch stat.Mode & unix.S_IFMT {
	case unix.S_IFREG:
		return true, nil

	case unix.S_IFLNK:
		return false, fmt.Errorf(
			"safe filesystem destination %q must not be a symlink",
			name,
		)

	default:
		return false, fmt.Errorf(
			"safe filesystem destination %q must be a regular file",
			name,
		)
	}
}

func writeCompletedTemp(
	directory *os.File,
	data []byte,
	mode os.FileMode,
	uid int,
	gid int,
) (string, error) {
	for attempt := 0; attempt < tempAttempts; attempt++ {
		tempName, err := randomTempName()
		if err != nil {
			return "", err
		}

		fd, err := unix.Openat(
			int(directory.Fd()),
			tempName,
			unix.O_WRONLY|
				unix.O_CREAT|
				unix.O_EXCL|
				unix.O_NOFOLLOW|
				unix.O_CLOEXEC,
			0o600,
		)
		if errors.Is(
			err,
			unix.EEXIST,
		) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf(
				"create safe filesystem temporary artifact: %w",
				err,
			)
		}

		file := os.NewFile(
			uintptr(fd),
			tempName,
		)
		if file == nil {
			_ = unix.Close(fd)
			_ = unix.Unlinkat(
				int(directory.Fd()),
				tempName,
				0,
			)

			return "", fmt.Errorf(
				"construct safe filesystem temporary artifact handle",
			)
		}

		failed := func(current error) (
			string,
			error,
		) {
			_ = file.Close()
			_ = unix.Unlinkat(
				int(directory.Fd()),
				tempName,
				0,
			)

			return "", current
		}

		n, err := file.Write(data)
		if err != nil {
			return failed(
				fmt.Errorf(
					"write safe filesystem temporary artifact: %w",
					err,
				),
			)
		}
		if n != len(data) {
			return failed(
				fmt.Errorf(
					"write safe filesystem temporary artifact: %w",
					io.ErrShortWrite,
				),
			)
		}

		if err := file.Sync(); err != nil {
			return failed(
				fmt.Errorf(
					"sync private safe filesystem temporary artifact: %w",
					err,
				),
			)
		}

		if uid >= 0 || gid >= 0 {
			if err := file.Chown(
				uid,
				gid,
			); err != nil {
				return failed(
					fmt.Errorf(
						"chown safe filesystem temporary artifact: %w",
						err,
					),
				)
			}
		}

		if err := file.Chmod(
			mode,
		); err != nil {
			return failed(
				fmt.Errorf(
					"chmod safe filesystem temporary artifact: %w",
					err,
				),
			)
		}

		if err := file.Sync(); err != nil {
			return failed(
				fmt.Errorf(
					"sync final safe filesystem temporary artifact metadata: %w",
					err,
				),
			)
		}

		if err := file.Close(); err != nil {
			_ = unix.Unlinkat(
				int(directory.Fd()),
				tempName,
				0,
			)

			return "", fmt.Errorf(
				"close safe filesystem temporary artifact: %w",
				err,
			)
		}

		return tempName, nil
	}

	return "", fmt.Errorf(
		"allocate collision-free safe filesystem temporary artifact",
	)
}

func randomTempName() (
	string,
	error,
) {
	var raw [tempRandomBytes]byte

	if _, err := rand.Read(
		raw[:],
	); err != nil {
		return "", fmt.Errorf(
			"generate safe filesystem temporary artifact name: %w",
			err,
		)
	}

	return tempPrefix +
			hex.EncodeToString(
				raw[:],
			),
		nil
}

func syncDirectory(
	directory *os.File,
) error {
	if directory == nil {
		return fmt.Errorf(
			"safe filesystem directory handle is required",
		)
	}

	if err := unix.Fsync(
		int(directory.Fd()),
	); err != nil {
		return fmt.Errorf(
			"fsync safe filesystem directory: %w",
			err,
		)
	}

	return nil
}

func validateDirectoryAndName(
	directory *os.File,
	name string,
) error {
	if directory == nil {
		return fmt.Errorf(
			"safe filesystem directory handle is required",
		)
	}

	if name == "" {
		return fmt.Errorf(
			"safe filesystem artifact filename is required",
		)
	}

	if strings.TrimSpace(name) != name {
		return fmt.Errorf(
			"safe filesystem artifact filename has surrounding whitespace",
		)
	}

	if name == "." ||
		name == ".." ||
		filepath.IsAbs(name) ||
		filepath.Base(name) != name ||
		strings.Contains(
			name,
			"/",
		) ||
		strings.Contains(
			name,
			"\\",
		) {
		return fmt.Errorf(
			"safe filesystem artifact filename %q must be one path component",
			name,
		)
	}

	return nil
}
