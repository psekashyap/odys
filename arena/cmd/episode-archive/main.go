// Command episode-archive is the compact operator status surface over the
// CP6 local episode store:
//
//	episode-archive list   <episode-store-root>
//	episode-archive verify <episode-store-root> <episode-id>
//
// list prints one tab-separated line per episode directory: episode ID,
// archive status (FINALIZED, INCOMPLETE or CORRUPT), archive SHA-256 when
// finalized, and the RunEnvelope state when one is recorded. It prints no
// truth, outcome, BrainView or observation content.
//
// verify opens the episode through the CP6 evaluator reader, which checks
// authoritative completion (COMPLETE present, no FINALIZING guard), the
// archive SHA-256 against sidecar and marker, the tar/zstd structure and
// manifest, and the CP5 truth seal. It prints the verified archive SHA-256
// and exits non-zero on any failure. There is no tar, hash or seal logic
// here: all of it is the store's own.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"

	"github.com/psekashyap/odys/arena/internal/episodestore"
	"github.com/psekashyap/odys/arena/internal/fault/controlstate"
)

const (
	exitOK     = 0
	exitFailed = 1 // verification failed or the store could not be read
	exitUsage  = 2
)

const usage = "usage: episode-archive list <episode-store-root> | episode-archive verify <episode-store-root> <episode-id>"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	switch {
	case len(args) == 2 && args[0] == "list":
		return list(args[1], stdout, stderr)
	case len(args) == 3 && args[0] == "verify":
		return verify(args[1], args[2], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "episode-archive: bad_arguments\n%s\n", usage)

		return exitUsage
	}
}

// openStore opens an existing store only; it never creates one at a
// mistyped path.
func openStore(root string) (*episodestore.LocalStore, error) {
	info, err := os.Stat(filepath.Join(root, "episodes"))
	if err != nil || !info.IsDir() {
		return nil, fmt.Errorf("%w: no episode store at this root", episodestore.ErrInvalidEpisode)
	}

	return episodestore.NewLocalStore(root, nil)
}

// code maps a CP6 error onto a stable code; the error text is never printed.
func code(err error) string {
	switch {
	case errors.Is(err, episodestore.ErrNotFinalized):
		return "not_finalized"
	case errors.Is(err, episodestore.ErrCorruptArchive):
		return "corrupt_archive"
	case errors.Is(err, episodestore.ErrUnsupportedSchema):
		return "unsupported_schema"
	case errors.Is(err, episodestore.ErrInvalidEpisode):
		return "invalid_episode"
	default:
		return "archive_error"
	}
}

// listRow is the whole list surface: identifiers and operational status.
type listRow struct {
	EpisodeID     string
	Archive       string
	ArchiveSHA256 string
	RunEnvelope   string
}

func list(root string, stdout, stderr io.Writer) int {
	store, err := openStore(root)
	if err != nil {
		fmt.Fprintf(stderr, "episode-archive: %s\n", code(err))

		return exitFailed
	}
	entries, err := os.ReadDir(filepath.Join(root, "episodes"))
	if err != nil {
		fmt.Fprintln(stderr, "episode-archive: archive_error")

		return exitFailed
	}
	var ids []string
	for _, e := range entries {
		if e.IsDir() && controlstate.ValidEpisodeID(e.Name()) {
			ids = append(ids, e.Name())
		}
	}
	sort.Strings(ids)

	fmt.Fprintln(stdout, "EPISODE\tARCHIVE\tARCHIVE_SHA256\tRUN_ENVELOPE")
	for _, id := range ids {
		row := statusOf(store, id)
		fmt.Fprintf(stdout, "%s\t%s\t%s\t%s\n", row.EpisodeID, row.Archive, row.ArchiveSHA256, row.RunEnvelope)
	}

	return exitOK
}

func statusOf(store *episodestore.LocalStore, id string) listRow {
	row := listRow{EpisodeID: id, Archive: "FINALIZED", ArchiveSHA256: "-", RunEnvelope: "-"}
	if a, err := store.OpenEvaluator(id); err == nil {
		row.ArchiveSHA256 = a.ArchiveSHA256()
	} else if errors.Is(err, episodestore.ErrNotFinalized) {
		row.Archive = "INCOMPLETE"
	} else {
		row.Archive = "CORRUPT"
	}
	if env, err := store.Envelope(id); err == nil {
		row.RunEnvelope = string(env.State)
	} else if !errors.Is(err, episodestore.ErrEnvelopeNotFound) {
		row.RunEnvelope = "UNREADABLE"
	}

	return row
}

func verify(root, id string, stdout, stderr io.Writer) int {
	store, err := openStore(root)
	if err != nil {
		fmt.Fprintf(stderr, "episode-archive: verify: %s\n", code(err))

		return exitFailed
	}
	a, err := store.OpenEvaluator(id)
	if err != nil {
		fmt.Fprintf(stderr, "episode-archive: verify: %s\n", code(err))

		return exitFailed
	}
	fmt.Fprintf(stdout, "episode_id: %s\ncompletion: AUTHORITATIVE\narchive_sha256: %s\narchive_structure: VALID\ntruth_seal: VERIFIED\nresult: VERIFIED\n",
		id, a.ArchiveSHA256())

	return exitOK
}
