package safefs

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func d4Found014OpenTestDirectory(
	t *testing.T,
) (*os.File, string) {
	t.Helper()

	path := t.TempDir()

	directory, err := OpenDirectory(path)
	if err != nil {
		t.Fatalf(
			"OpenDirectory(%q): %v",
			path,
			err,
		)
	}

	t.Cleanup(func() {
		_ = directory.Close()
	})

	return directory, path
}

func d4Found014AssertNoTemps(
	t *testing.T,
	path string,
) {
	t.Helper()

	entries, err := os.ReadDir(path)
	if err != nil {
		t.Fatalf(
			"ReadDir(%q): %v",
			path,
			err,
		)
	}

	for _, entry := range entries {
		if strings.HasPrefix(
			entry.Name(),
			tempPrefix,
		) {
			t.Fatalf(
				"temporary artifact leaked: %q",
				entry.Name(),
			)
		}
	}
}

func TestD4Found014RejectsParentTraversalBeforeCleaning(
	t *testing.T,
) {
	attacks := []string{
		"..",
		"../outside",
		"a/../outside",
		`..\outside`,
		`a\..\outside`,
	}

	for _, attack := range attacks {
		attack := attack

		t.Run(
			attack,
			func(t *testing.T) {
				_, err := OpenDirectory(
					attack,
				)

				if err == nil {
					t.Fatalf(
						"parent traversal accepted: %q",
						attack,
					)
				}

				if !strings.Contains(
					err.Error(),
					"parent traversal",
				) {
					t.Fatalf(
						"error=%q lacks parent-traversal evidence",
						err,
					)
				}
			},
		)
	}
}

func TestD4Found014RejectsAncestorSymlinkTraversal(
	t *testing.T,
) {
	base := t.TempDir()
	external := t.TempDir()

	externalLeaf := filepath.Join(
		external,
		"leaf",
	)

	if err := os.Mkdir(
		externalLeaf,
		0o700,
	); err != nil {
		t.Fatalf(
			"mkdir external leaf: %v",
			err,
		)
	}

	redirect := filepath.Join(
		base,
		"redirect",
	)

	if err := os.Symlink(
		external,
		redirect,
	); err != nil {
		t.Fatalf(
			"create ancestor symlink: %v",
			err,
		)
	}

	_, err := OpenDirectory(
		filepath.Join(
			redirect,
			"leaf",
		),
	)

	if err == nil {
		t.Fatal(
			"OpenDirectory followed hostile ancestor symlink",
		)
	}

	_, err = EnsureDirectory(
		filepath.Join(
			redirect,
			"created-through-link",
		),
		0o700,
		-1,
		-1,
		true,
	)

	if err == nil {
		t.Fatal(
			"EnsureDirectory followed hostile ancestor symlink",
		)
	}

	if _, err := os.Stat(
		filepath.Join(
			external,
			"created-through-link",
		),
	); !errors.Is(
		err,
		os.ErrNotExist,
	) {
		t.Fatalf(
			"hostile external target changed, stat err=%v",
			err,
		)
	}
}

func TestD4Found014EnsureDirectoryCreatesSafeNestedPath(
	t *testing.T,
) {
	base := t.TempDir()

	target := filepath.Join(
		base,
		"one",
		"two",
		"three",
	)

	directory, err := EnsureDirectory(
		target,
		0o700,
		-1,
		-1,
		true,
	)
	if err != nil {
		t.Fatalf(
			"EnsureDirectory: %v",
			err,
		)
	}
	defer func() {
		_ = directory.Close()
	}()

	info, err := directory.Stat()
	if err != nil {
		t.Fatalf(
			"stat ensured directory: %v",
			err,
		)
	}

	if !info.IsDir() {
		t.Fatal(
			"ensured path is not a directory",
		)
	}

	if got := info.Mode().Perm(); got != 0o700 {
		t.Fatalf(
			"ensured mode=%#o want=%#o",
			got,
			os.FileMode(0o700),
		)
	}
}

func TestD4Found014AtomicCreateNeverOverwrites(
	t *testing.T,
) {
	directory, path :=
		d4Found014OpenTestDirectory(t)

	const name = "immutable.json"

	first := []byte(
		"immutable-first\n",
	)

	if err := AtomicCreate(
		directory,
		name,
		first,
		0o600,
		-1,
		-1,
	); err != nil {
		t.Fatalf(
			"first AtomicCreate: %v",
			err,
		)
	}

	second := []byte(
		"immutable-second\n",
	)

	err := AtomicCreate(
		directory,
		name,
		second,
		0o600,
		-1,
		-1,
	)

	if !errors.Is(
		err,
		ErrDestinationExists,
	) {
		t.Fatalf(
			"second AtomicCreate err=%v want ErrDestinationExists",
			err,
		)
	}

	got, mode, err := ReadRegularFile(
		directory,
		name,
	)
	if err != nil {
		t.Fatalf(
			"ReadRegularFile: %v",
			err,
		)
	}

	if !bytes.Equal(
		got,
		first,
	) {
		t.Fatalf(
			"immutable destination changed: got=%q want=%q",
			got,
			first,
		)
	}

	if gotMode := mode.Perm(); gotMode != 0o600 {
		t.Fatalf(
			"immutable mode=%#o want=%#o",
			gotMode,
			os.FileMode(0o600),
		)
	}

	d4Found014AssertNoTemps(
		t,
		path,
	)
}

func TestD4Found014ConcurrentAtomicCreateHasSingleWinner(
	t *testing.T,
) {
	directory, path :=
		d4Found014OpenTestDirectory(t)

	const writers = 16
	const name = "race.json"

	start := make(
		chan struct{},
	)

	type result struct {
		index int
		err   error
	}

	results := make(
		chan result,
		writers,
	)

	var wg sync.WaitGroup

	for index := 0; index < writers; index++ {
		index := index

		wg.Add(1)

		go func() {
			defer wg.Done()

			<-start

			payload := []byte(
				fmt.Sprintf(
					"writer-%02d\n",
					index,
				),
			)

			err := AtomicCreate(
				directory,
				name,
				payload,
				0o600,
				-1,
				-1,
			)

			results <- result{
				index: index,
				err:   err,
			}
		}()
	}

	close(start)

	wg.Wait()
	close(results)

	winners := 0
	losers := 0
	winnerPayload := ""

	for result := range results {
		switch {
		case result.err == nil:
			winners++

			winnerPayload = fmt.Sprintf(
				"writer-%02d\n",
				result.index,
			)

		case errors.Is(
			result.err,
			ErrDestinationExists,
		):
			losers++

		default:
			t.Fatalf(
				"writer %d unexpected error: %v",
				result.index,
				result.err,
			)
		}
	}

	if winners != 1 {
		t.Fatalf(
			"AtomicCreate winners=%d want=1",
			winners,
		)
	}

	if losers != writers-1 {
		t.Fatalf(
			"AtomicCreate losers=%d want=%d",
			losers,
			writers-1,
		)
	}

	got, _, err := ReadRegularFile(
		directory,
		name,
	)
	if err != nil {
		t.Fatalf(
			"read race winner: %v",
			err,
		)
	}

	if string(got) != winnerPayload {
		t.Fatalf(
			"winner payload=%q want=%q",
			got,
			winnerPayload,
		)
	}

	d4Found014AssertNoTemps(
		t,
		path,
	)
}

func TestD4Found014DestinationSymlinkCannotRedirect(
	t *testing.T,
) {
	directory, path :=
		d4Found014OpenTestDirectory(t)

	external := filepath.Join(
		t.TempDir(),
		"external.json",
	)

	const sentinel = "external-sentinel\n"

	if err := os.WriteFile(
		external,
		[]byte(sentinel),
		0o600,
	); err != nil {
		t.Fatalf(
			"create external target: %v",
			err,
		)
	}

	const name = "victim.json"

	if err := os.Symlink(
		external,
		filepath.Join(
			path,
			name,
		),
	); err != nil {
		t.Fatalf(
			"create destination symlink: %v",
			err,
		)
	}

	for _, operation := range []struct {
		name string
		fn   func() error
	}{
		{
			name: "replace",
			fn: func() error {
				return AtomicReplace(
					directory,
					name,
					[]byte("attack\n"),
					0o600,
					-1,
					-1,
				)
			},
		},
		{
			name: "create",
			fn: func() error {
				return AtomicCreate(
					directory,
					name,
					[]byte("attack\n"),
					0o600,
					-1,
					-1,
				)
			},
		},
	} {
		t.Run(
			operation.name,
			func(t *testing.T) {
				if err :=
					operation.fn(); err == nil {
					t.Fatal(
						"destination symlink unexpectedly accepted",
					)
				}
			},
		)
	}

	got, err := os.ReadFile(external)
	if err != nil {
		t.Fatalf(
			"read external target: %v",
			err,
		)
	}

	if string(got) != sentinel {
		t.Fatalf(
			"external target changed: got=%q want=%q",
			got,
			sentinel,
		)
	}

	d4Found014AssertNoTemps(
		t,
		path,
	)
}

func TestD4Found014ReadRegularFileRejectsSymlink(
	t *testing.T,
) {
	directory, path :=
		d4Found014OpenTestDirectory(t)

	external := filepath.Join(
		t.TempDir(),
		"external.json",
	)

	if err := os.WriteFile(
		external,
		[]byte("external\n"),
		0o600,
	); err != nil {
		t.Fatalf(
			"create external: %v",
			err,
		)
	}

	const name = "read-link.json"

	if err := os.Symlink(
		external,
		filepath.Join(
			path,
			name,
		),
	); err != nil {
		t.Fatalf(
			"create read symlink: %v",
			err,
		)
	}

	if _, _, err := ReadRegularFile(
		directory,
		name,
	); err == nil {
		t.Fatal(
			"ReadRegularFile followed hostile symlink",
		)
	}
}

func TestD4Found014CompletedTempDoesNotPublishFinal(
	t *testing.T,
) {
	directory, path :=
		d4Found014OpenTestDirectory(t)

	const finalName = "authoritative.json"

	old := []byte(
		"old-authoritative\n",
	)

	if err := AtomicReplace(
		directory,
		finalName,
		old,
		0o600,
		-1,
		-1,
	); err != nil {
		t.Fatalf(
			"seed AtomicReplace: %v",
			err,
		)
	}

	newPayload := []byte(
		"new-complete-but-unpublished\n",
	)

	tempName, err := writeCompletedTemp(
		directory,
		newPayload,
		0o600,
		-1,
		-1,
	)
	if err != nil {
		t.Fatalf(
			"writeCompletedTemp: %v",
			err,
		)
	}

	t.Cleanup(func() {
		_ = os.Remove(
			filepath.Join(
				path,
				tempName,
			),
		)
	})

	gotFinal, err := os.ReadFile(
		filepath.Join(
			path,
			finalName,
		),
	)
	if err != nil {
		t.Fatalf(
			"read prior authoritative final: %v",
			err,
		)
	}

	if !bytes.Equal(
		gotFinal,
		old,
	) {
		t.Fatalf(
			"prior final changed before publication: got=%q want=%q",
			gotFinal,
			old,
		)
	}

	tempRaw, err := os.ReadFile(
		filepath.Join(
			path,
			tempName,
		),
	)
	if err != nil {
		t.Fatalf(
			"read completed temp: %v",
			err,
		)
	}

	if !bytes.Equal(
		tempRaw,
		newPayload,
	) {
		t.Fatalf(
			"completed temp=%q want=%q",
			tempRaw,
			newPayload,
		)
	}
}

func TestD4Found014AtomicReplaceReadersSeeWholeVersionsOnly(
	t *testing.T,
) {
	directory, path :=
		d4Found014OpenTestDirectory(t)

	const name = "mutable.json"

	first := bytes.Repeat(
		[]byte("A"),
		512*1024,
	)

	second := bytes.Repeat(
		[]byte("B"),
		512*1024,
	)

	if err := AtomicReplace(
		directory,
		name,
		first,
		0o640,
		-1,
		-1,
	); err != nil {
		t.Fatalf(
			"initial AtomicReplace: %v",
			err,
		)
	}

	stop := make(
		chan struct{},
	)

	readerDone := make(
		chan struct{},
	)

	readErr := make(
		chan error,
		1,
	)

	target := filepath.Join(
		path,
		name,
	)

	go func() {
		defer close(readerDone)

		for {
			select {
			case <-stop:
				return

			default:
			}

			raw, err := os.ReadFile(
				target,
			)
			if err != nil {
				select {
				case readErr <- fmt.Errorf(
					"reader error: %w",
					err,
				):
				default:
				}
				return
			}

			if !bytes.Equal(
				raw,
				first,
			) &&
				!bytes.Equal(
					raw,
					second,
				) {
				select {
				case readErr <- fmt.Errorf(
					"reader observed partial/mixed version length=%d",
					len(raw),
				):
				default:
				}
				return
			}
		}
	}()

	for index := 0; index < 32; index++ {
		payload := first

		if index%2 == 0 {
			payload = second
		}

		if err := AtomicReplace(
			directory,
			name,
			payload,
			0o640,
			-1,
			-1,
		); err != nil {
			close(stop)
			<-readerDone

			t.Fatalf(
				"AtomicReplace iteration %d: %v",
				index,
				err,
			)
		}
	}

	close(stop)
	<-readerDone

	select {
	case err := <-readErr:
		t.Fatal(err)

	default:
	}

	final, mode, err := ReadRegularFile(
		directory,
		name,
	)
	if err != nil {
		t.Fatalf(
			"read final replacement: %v",
			err,
		)
	}

	if !bytes.Equal(
		final,
		first,
	) &&
		!bytes.Equal(
			final,
			second,
		) {
		t.Fatalf(
			"final replacement is not a complete version",
		)
	}

	if got := mode.Perm(); got != 0o640 {
		t.Fatalf(
			"replacement mode=%#o want=%#o",
			got,
			os.FileMode(0o640),
		)
	}

	d4Found014AssertNoTemps(
		t,
		path,
	)
}

func TestD4Found014RejectsNonRegularDestination(
	t *testing.T,
) {
	directory, path :=
		d4Found014OpenTestDirectory(t)

	const name = "directory-destination"

	if err := os.Mkdir(
		filepath.Join(
			path,
			name,
		),
		0o700,
	); err != nil {
		t.Fatalf(
			"create hostile destination directory: %v",
			err,
		)
	}

	if err := AtomicReplace(
		directory,
		name,
		[]byte("attack"),
		0o600,
		-1,
		-1,
	); err == nil {
		t.Fatal(
			"AtomicReplace accepted directory destination",
		)
	}

	if err := AtomicCreate(
		directory,
		name,
		[]byte("attack"),
		0o600,
		-1,
		-1,
	); err == nil {
		t.Fatal(
			"AtomicCreate accepted directory destination",
		)
	}

	d4Found014AssertNoTemps(
		t,
		path,
	)
}
