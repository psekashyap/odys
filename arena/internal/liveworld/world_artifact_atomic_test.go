package liveworld

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestD4Found014DRecorderRejectsAncestorSymlink(
	t *testing.T,
) {
	base := t.TempDir()
	external := t.TempDir()

	externalRoot := filepath.Join(
		external,
		"artifact-root",
	)

	if err := os.Mkdir(
		externalRoot,
		0o700,
	); err != nil {
		t.Fatalf(
			"mkdir external root: %v",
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
			"create hostile ancestor symlink: %v",
			err,
		)
	}

	recorder := fileWorldArtifactRecorder{
		root: filepath.Join(
			redirect,
			"artifact-root",
		),
	}

	err := recorder.Record(
		context.Background(),
		r39BArtifact(t),
	)

	if err == nil {
		t.Fatal(
			"world artifact recorder followed hostile ancestor symlink",
		)
	}

	if _, statErr := os.Stat(
		filepath.Join(
			externalRoot,
			"worlds",
		),
	); !errors.Is(
		statErr,
		os.ErrNotExist,
	) {
		t.Fatalf(
			"external root changed through ancestor symlink: %v",
			statErr,
		)
	}
}

func TestD4Found014DConcurrentIdenticalReplayIsIdempotent(
	t *testing.T,
) {
	root := t.TempDir()

	recorder := fileWorldArtifactRecorder{
		root: root,
	}

	artifact := r39BArtifact(t)

	const writers = 16

	start := make(
		chan struct{},
	)

	results := make(
		chan error,
		writers,
	)

	var wg sync.WaitGroup

	for index := 0; index < writers; index++ {
		wg.Add(1)

		go func() {
			defer wg.Done()

			<-start

			results <- recorder.Record(
				context.Background(),
				artifact,
			)
		}()
	}

	close(start)

	wg.Wait()
	close(results)

	for err := range results {
		if err != nil {
			t.Fatalf(
				"concurrent identical Record failed: %v",
				err,
			)
		}
	}

	worlds := filepath.Join(
		root,
		"worlds",
	)

	entries, err := os.ReadDir(worlds)
	if err != nil {
		t.Fatalf(
			"read worlds directory: %v",
			err,
		)
	}

	finalName :=
		"materialized-" +
			artifact.MaterializedBundleSHA256 +
			".json"

	finalCount := 0

	for _, entry := range entries {
		switch {
		case entry.Name() == finalName:
			finalCount++

		case strings.HasPrefix(
			entry.Name(),
			".arena-tmp-",
		):
			t.Fatalf(
				"temporary immutable artifact leaked: %q",
				entry.Name(),
			)

		default:
			t.Fatalf(
				"unexpected worlds entry: %q",
				entry.Name(),
			)
		}
	}

	if finalCount != 1 {
		t.Fatalf(
			"authoritative final count=%d want=1",
			finalCount,
		)
	}

	raw, err := os.ReadFile(
		filepath.Join(
			worlds,
			finalName,
		),
	)
	if err != nil {
		t.Fatalf(
			"read authoritative final: %v",
			err,
		)
	}

	var got controlPlaneWorldArtifact

	if err := json.Unmarshal(
		raw,
		&got,
	); err != nil {
		t.Fatalf(
			"decode authoritative final: %v",
			err,
		)
	}

	if got.MaterializedBundleSHA256 !=
		artifact.MaterializedBundleSHA256 {
		t.Fatalf(
			"materialized SHA=%q want=%q",
			got.MaterializedBundleSHA256,
			artifact.MaterializedBundleSHA256,
		)
	}

	info, err := os.Stat(
		filepath.Join(
			worlds,
			finalName,
		),
	)
	if err != nil {
		t.Fatalf(
			"stat authoritative final: %v",
			err,
		)
	}

	if gotMode := info.Mode().Perm(); gotMode != 0o600 {
		t.Fatalf(
			"authoritative final mode=%#o want=%#o",
			gotMode,
			os.FileMode(0o600),
		)
	}
}

func TestD4Found014DConcurrentConflictingIdentityHasOneWinner(
	t *testing.T,
) {
	root := t.TempDir()

	recorder := fileWorldArtifactRecorder{
		root: root,
	}

	base := r39BArtifact(t)

	const writers = 12

	start := make(
		chan struct{},
	)

	type result struct {
		namespace string
		err       error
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

			artifact := base

			artifact.Namespace = fmt.Sprintf(
				"arena-conflict-%02d",
				index,
			)

			<-start

			results <- result{
				namespace: artifact.Namespace,
				err: recorder.Record(
					context.Background(),
					artifact,
				),
			}
		}()
	}

	close(start)

	wg.Wait()
	close(results)

	successes := 0
	collisions := 0
	winnerNamespace := ""

	for result := range results {
		switch {
		case result.err == nil:
			successes++
			winnerNamespace =
				result.namespace

		case strings.Contains(
			result.err.Error(),
			"identity collision",
		):
			collisions++

		default:
			t.Fatalf(
				"unexpected conflicting Record error: %v",
				result.err,
			)
		}
	}

	if successes != 1 {
		t.Fatalf(
			"successful conflicting writers=%d want=1",
			successes,
		)
	}

	if collisions != writers-1 {
		t.Fatalf(
			"identity collisions=%d want=%d",
			collisions,
			writers-1,
		)
	}

	finalPath := filepath.Join(
		root,
		"worlds",
		"materialized-"+
			base.MaterializedBundleSHA256+
			".json",
	)

	raw, err := os.ReadFile(finalPath)
	if err != nil {
		t.Fatalf(
			"read winning artifact: %v",
			err,
		)
	}

	var got controlPlaneWorldArtifact

	if err := json.Unmarshal(
		raw,
		&got,
	); err != nil {
		t.Fatalf(
			"decode winning artifact: %v",
			err,
		)
	}

	if got.Namespace != winnerNamespace {
		t.Fatalf(
			"winning final namespace=%q reported winner=%q",
			got.Namespace,
			winnerNamespace,
		)
	}

	entries, err := os.ReadDir(
		filepath.Join(
			root,
			"worlds",
		),
	)
	if err != nil {
		t.Fatalf(
			"read worlds after conflicting race: %v",
			err,
		)
	}

	for _, entry := range entries {
		if strings.HasPrefix(
			entry.Name(),
			".arena-tmp-",
		) {
			t.Fatalf(
				"temporary artifact leaked after conflicting race: %q",
				entry.Name(),
			)
		}
	}
}

func TestD4Found014DPreexistingFinalSymlinkStillCannotRedirect(
	t *testing.T,
) {
	root := t.TempDir()

	worlds := filepath.Join(
		root,
		"worlds",
	)

	if err := os.Mkdir(
		worlds,
		0o700,
	); err != nil {
		t.Fatalf(
			"mkdir worlds: %v",
			err,
		)
	}

	artifact := r39BArtifact(t)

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
			"write external target: %v",
			err,
		)
	}

	finalPath := filepath.Join(
		worlds,
		"materialized-"+
			artifact.MaterializedBundleSHA256+
			".json",
	)

	if err := os.Symlink(
		external,
		finalPath,
	); err != nil {
		t.Fatalf(
			"create final symlink: %v",
			err,
		)
	}

	err := (fileWorldArtifactRecorder{
		root: root,
	}).Record(
		context.Background(),
		artifact,
	)

	if err == nil {
		t.Fatal(
			"preexisting final symlink unexpectedly accepted",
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
}
