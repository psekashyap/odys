// Command arena-factory-reference derives the Factory-v4 topology reference
// set from a frozen dataset's selected corpus (factory.DeriveReferenceSet):
// it reads the frozen corpus read-only and verifies its pinned digest,
// reads every selected attempt's evidence bundle from a local directory of
// already-verified copies (<attempt_id>.bundle.tar.zst), verifies each
// bundle's selected SHA-256 again, and publishes the reference set
// write-once, mode 0444, outside the frozen dataset. A missing or
// mismatching bundle fails the whole derivation: nothing is skipped.
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "arena-factory-reference: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	flags := flag.NewFlagSet("arena-factory-reference", flag.ContinueOnError)
	datasetDir := flags.String("dataset-dir", "", "frozen dataset directory (read-only)")
	version := flags.String("dataset-version", "", "frozen dataset version")
	corpusSHA := flags.String("corpus-sha256", "", "pinned corpus-selection.jsonl SHA-256")
	bundles := flags.String("bundles", "", "directory of verified <attempt_id>.bundle.tar.zst copies")
	out := flags.String("out", "", "reference set file to publish (write-once)")
	expect := flags.Int("expect-worlds", 0, "the number of selected worlds the corpus must have")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *datasetDir == "" || *bundles == "" || *out == "" || *expect < 1 {
		return errors.New("-dataset-dir, -bundles, -out and -expect-worlds are required")
	}

	corpus, err := factory.ReadFrozenCorpus(*datasetDir, *version, *corpusSHA)
	if err != nil {
		return err
	}
	if len(corpus.Rows) != *expect {
		return fmt.Errorf("corpus selects %d worlds, expected %d", len(corpus.Rows), *expect)
	}
	raw, err := factory.DeriveReferenceSet(corpus, func(row factory.CorpusWorldRow) (worldgen.WorldSpec, error) {
		bundle, err := os.ReadFile(filepath.Join(*bundles, row.AttemptID+".bundle.tar.zst"))
		if err != nil {
			return worldgen.WorldSpec{}, err
		}

		return factory.WorldFromAttemptBundle(bundle, row.BundleSHA256)
	})
	if err != nil {
		return err
	}
	sum, err := factory.WriteReferenceSetFile(*out, raw, *datasetDir)
	if err != nil {
		return err
	}
	fmt.Printf("reference_set\t%s\tsha256=%s\tworlds=%d\tsource_corpus_sha256=%s\n", *out, sum, len(corpus.Rows), corpus.CorpusSHA256)

	return nil
}
