// Command episode-inspect is a thin inspection surface over the finalized
// local episode-store archive. It has two structurally separate modes:
//
//	episode-inspect --brain-safe <episode-store-root> <episode-id>
//	episode-inspect --evaluator  <episode-store-root> <episode-id>
//
// The Brain-safe mode lives in brain.go and opens the archive through
// LocalStore.OpenBrain only. The evaluator mode lives in evaluator.go and
// opens it through LocalStore.OpenEvaluator. There is no generic archive or
// member reader, no forensic mode for unfinalized archives and no debug flag:
// finalization, integrity and seal checks are the episode-store readers' own.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/psekashyap/odys/arena/internal/episodestore"
)

// Exit statuses.
const (
	exitOK      = 0
	exitArchive = 1 // the archive could not be opened or is not finalized
	exitUsage   = 2 // bad command line
)

const usage = "usage: episode-inspect (--brain-safe | --evaluator) <episode-store-root> <episode-id>"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run is the entry logic. It writes JSON to stdout only on success and a
// stable one-line error code to stderr on failure; no archive content or
// error detail is ever printed on failure.
func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("episode-inspect", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	brainSafe := fs.Bool("brain-safe", false, "")
	evaluatorMode := fs.Bool("evaluator", false, "")
	if err := fs.Parse(args); err != nil {
		return usageError(stderr, "bad_flags")
	}
	if *brainSafe == *evaluatorMode {
		if *brainSafe {
			return usageError(stderr, "modes_are_mutually_exclusive")
		}

		return usageError(stderr, "mode_required")
	}
	if fs.NArg() != 2 {
		return usageError(stderr, "bad_arguments")
	}
	root, id := fs.Arg(0), fs.Arg(1)

	store, err := episodestore.NewLocalStore(root, nil)
	if err != nil {
		return archiveError(stderr, err)
	}

	var out any
	if *brainSafe {
		out, err = inspectBrainSafe(store, id)
	} else {
		out, err = inspectEvaluator(store, id)
	}
	if err != nil {
		return archiveError(stderr, err)
	}

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(out); err != nil {
		return archiveError(stderr, err)
	}
	if _, err := stdout.Write(buf.Bytes()); err != nil {
		return exitArchive
	}

	return exitOK
}

func usageError(stderr io.Writer, code string) int {
	fmt.Fprintf(stderr, "episode-inspect: %s\n%s\n", code, usage)

	return exitUsage
}

// archiveError maps an episode-store reader error onto a stable code. The error text
// itself is never printed.
func archiveError(stderr io.Writer, err error) int {
	code := "archive_error"
	switch {
	case errors.Is(err, episodestore.ErrNotFinalized):
		code = "not_finalized"
	case errors.Is(err, episodestore.ErrCorruptArchive):
		code = "corrupt_archive"
	case errors.Is(err, episodestore.ErrUnsupportedSchema):
		code = "unsupported_schema"
	case errors.Is(err, episodestore.ErrInvalidEpisode):
		code = "invalid_episode"
	}
	fmt.Fprintf(stderr, "episode-inspect: %s\n", code)

	return exitArchive
}
