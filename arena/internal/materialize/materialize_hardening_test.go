package materialize

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"sort"
	"strings"
	"testing"
)

func TestGate02ResolvedArenaImagesReplaceStage1Placeholder(
	t *testing.T,
) {
	source := gate02Bundle(t)
	profile := gate02Profile()

	result, err := Materialize(
		source,
		"ep-digest",
		profile,
	)
	if err != nil {
		t.Fatalf(
			"materialize digest preservation world: %v",
			err,
		)
	}

	stage1Image := "image: __ARENA_NODE_IMAGE__"

	resolvedImage := "image: " +
		profile.ArenaNodeImage

	stage1Count := 0
	resolvedCount := 0

	for path, raw := range source.Files {
		if !strings.HasPrefix(
			path,
			"manifests/services/",
		) ||
			!strings.HasSuffix(
				path,
				"/deployment.yaml",
			) {
			continue
		}

		stage1Count += strings.Count(
			string(raw),
			stage1Image,
		)
	}

	for path, raw := range result.Files {
		if !strings.HasPrefix(
			path,
			"manifests/services/",
		) ||
			!strings.HasSuffix(
				path,
				"/deployment.yaml",
			) {
			continue
		}

		text := string(raw)

		if strings.Contains(
			text,
			stage1Image,
		) {
			t.Fatalf(
				"%s retained unresolved Stage-1 Arena image",
				path,
			)
		}

		resolvedCount += strings.Count(
			text,
			resolvedImage,
		)

	}

	if stage1Count == 0 {
		t.Fatal(
			"source bundle contains no logical Arena images",
		)
	}

	if resolvedCount != stage1Count {
		t.Fatalf(
			"resolved Arena image count=%d want exact Stage-1 count=%d",
			resolvedCount,
			stage1Count,
		)
	}
}

func TestGate02DeploymentProfileRejectsMalformedImmutableImages(
	t *testing.T,
) {
	invalid := []string{
		"latest",
		"redis:7",
		"redis:7@sha256:abc",
		"redis:7@sha256:" + strings.Repeat("A", 64),
		"https://registry.example/redis@sha256:" +
			strings.Repeat("a", 64),
	}

	for _, image := range invalid {
		t.Run(
			image,
			func(t *testing.T) {
				profile := gate02Profile()
				profile.RedisImage = image

				if err := profile.Validate(); err == nil {
					t.Fatalf(
						"malformed immutable image unexpectedly accepted: %q",
						image,
					)
				}
			},
		)
	}
}

func TestGate02MaterializedHashMatchesIndependentDefinition(
	t *testing.T,
) {
	source := gate02Bundle(t)

	result, err := Materialize(
		source,
		"ep-hash",
		gate02Profile(),
	)
	if err != nil {
		t.Fatalf(
			"materialize independent-hash world: %v",
			err,
		)
	}

	got := independentFilesSHA256(
		result.Files,
	)

	if got != result.MaterializedBundleSHA256 {
		t.Fatalf(
			"materialized bundle hash=%q independently recomputed=%q",
			result.MaterializedBundleSHA256,
			got,
		)
	}
}

func TestGate02MaterializedHashChangesAfterSingleByteMutation(
	t *testing.T,
) {
	source := gate02Bundle(t)

	result, err := Materialize(
		source,
		"ep-mutate",
		gate02Profile(),
	)
	if err != nil {
		t.Fatalf(
			"materialize mutation world: %v",
			err,
		)
	}

	before := independentFilesSHA256(
		result.Files,
	)

	if before != result.MaterializedBundleSHA256 {
		t.Fatalf(
			"pre-mutation independent hash=%q result=%q",
			before,
			result.MaterializedBundleSHA256,
		)
	}

	mutated := cloneBundleFiles(
		result.Files,
	)

	path := "observation.json"

	raw, ok := mutated[path]
	if !ok || len(raw) == 0 {
		t.Fatalf(
			"mutation target %s missing or empty",
			path,
		)
	}

	raw = append(
		[]byte(nil),
		raw...,
	)

	raw[len(raw)-1] ^= 0x01
	mutated[path] = raw

	after := independentFilesSHA256(
		mutated,
	)

	if before == after {
		t.Fatal(
			"single-byte mutation did not change materialized bundle hash",
		)
	}
}

func TestGate02MaterializedHashIsNotSerializedIntoItsOwnFiles(
	t *testing.T,
) {
	source := gate02Bundle(t)

	result, err := Materialize(
		source,
		"ep-selfref",
		gate02Profile(),
	)
	if err != nil {
		t.Fatalf(
			"materialize self-reference world: %v",
			err,
		)
	}

	for path, raw := range result.Files {
		if strings.Contains(
			string(raw),
			result.MaterializedBundleSHA256,
		) {
			t.Fatalf(
				"%s serializes materialized bundle hash and creates self-reference",
				path,
			)
		}
	}
}

func independentFilesSHA256(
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

	hasher := sha256.New()

	var length [8]byte

	for _, path := range paths {
		pathBytes := []byte(path)

		binary.BigEndian.PutUint64(
			length[:],
			uint64(len(pathBytes)),
		)

		_, _ = hasher.Write(
			length[:],
		)

		_, _ = hasher.Write(
			pathBytes,
		)

		raw := files[path]

		binary.BigEndian.PutUint64(
			length[:],
			uint64(len(raw)),
		)

		_, _ = hasher.Write(
			length[:],
		)

		_, _ = hasher.Write(
			raw,
		)
	}

	return hex.EncodeToString(
		hasher.Sum(nil),
	)
}
