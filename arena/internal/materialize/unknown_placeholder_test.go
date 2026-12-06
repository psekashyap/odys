package materialize

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"sort"
	"strings"
	"testing"
)

const (
	d4found016UnknownPlaceholder = "__ARENA_UNKNOWN_RUNTIME__"

	d4found016InjectionPath = "manifests/namespace.yaml"

	d4found016WorldBundleHashDomain = "arena.world.bundle.v1"
)

func TestD4Found016MaterializeRejectsUnknownRuntimePlaceholder(
	t *testing.T,
) {
	source := gate02Bundle(t)

	raw, ok := source.Files[d4found016InjectionPath]
	if !ok {
		t.Fatalf(
			"injection target %q missing",
			d4found016InjectionPath,
		)
	}

	const metadataAnchor = "metadata:\n"

	if strings.Count(
		string(raw),
		metadataAnchor,
	) != 1 {
		t.Fatalf(
			"injection target %q metadata anchor count=%d want=1",
			d4found016InjectionPath,
			strings.Count(
				string(raw),
				metadataAnchor,
			),
		)
	}

	injection :=
		"metadata:\n" +
			"  annotations:\n" +
			"    arena.aiops/hostile-placeholder: \"" +
			d4found016UnknownPlaceholder +
			"\"\n"

	mutated := strings.Replace(
		string(raw),
		metadataAnchor,
		injection,
		1,
	)

	if !strings.Contains(
		mutated,
		d4found016UnknownPlaceholder,
	) {
		t.Fatal(
			"hostile fixture failed to inject unknown runtime placeholder",
		)
	}

	source.Files[d4found016InjectionPath] = []byte(mutated)

	// Keep the hostile bundle internally consistent.
	//
	// The point of this test is unknown-placeholder handling,
	// not a stale WorldBundleSHA256. Recompute identity using the
	// frozen D4FOUND-015 V1 framing after mutating the manifest.
	source.WorldBundleSHA256 =
		d4found016CanonicalWorldBundleSHA256(
			source.Files,
		)

	result, err := Materialize(
		source,
		"ep-d4found016",
		gate02Profile(),
	)

	if err == nil {
		materializedRaw, exists :=
			result.Files[d4found016InjectionPath]

		if !exists {
			t.Fatalf(
				"materializer accepted hostile bundle but omitted injection target %q",
				d4found016InjectionPath,
			)
		}

		if !strings.Contains(
			string(materializedRaw),
			d4found016UnknownPlaceholder,
		) {
			t.Fatalf(
				"materializer accepted hostile bundle but unknown runtime placeholder unexpectedly disappeared from %q",
				d4found016InjectionPath,
			)
		}

		t.Fatalf(
			"materializer accepted unknown runtime placeholder %q and retained it in %q",
			d4found016UnknownPlaceholder,
			d4found016InjectionPath,
		)
	}

	for _, want := range []string{
		"unknown runtime placeholder",
		d4found016UnknownPlaceholder,
		d4found016InjectionPath,
	} {
		if !strings.Contains(
			err.Error(),
			want,
		) {
			t.Fatalf(
				"materialization rejection error=%q missing %q",
				err,
				want,
			)
		}
	}
}

func d4found016CanonicalWorldBundleSHA256(
	files map[string][]byte,
) string {
	paths := make(
		[]string,
		0,
		len(files),
	)

	for path := range files {
		paths = append(
			paths,
			path,
		)
	}

	sort.Strings(paths)

	hash := sha256.New()

	_, _ = hash.Write(
		[]byte(
			d4found016WorldBundleHashDomain,
		),
	)

	var lengthBuffer [8]byte

	binary.BigEndian.PutUint64(
		lengthBuffer[:],
		uint64(len(paths)),
	)

	_, _ = hash.Write(
		lengthBuffer[:],
	)

	for _, path := range paths {
		pathBytes := []byte(path)

		binary.BigEndian.PutUint64(
			lengthBuffer[:],
			uint64(len(pathBytes)),
		)

		_, _ = hash.Write(
			lengthBuffer[:],
		)

		_, _ = hash.Write(
			pathBytes,
		)

		raw := files[path]

		binary.BigEndian.PutUint64(
			lengthBuffer[:],
			uint64(len(raw)),
		)

		_, _ = hash.Write(
			lengthBuffer[:],
		)

		_, _ = hash.Write(
			raw,
		)
	}

	return fmt.Sprintf(
		"%x",
		hash.Sum(nil),
	)
}
