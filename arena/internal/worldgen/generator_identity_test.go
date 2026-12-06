package worldgen

import (
	"bytes"
	"reflect"
	"strings"
	"testing"
)

func TestA04R1Stage1GenerationHasNoExecutionImageIdentity(
	t *testing.T,
) {
	inputType := reflect.TypeOf(
		GenerationInput{},
	)

	if _, exists := inputType.FieldByName(
		"ArenaNodeImageDigest",
	); exists {
		t.Errorf(
			"GenerationInput still owns ArenaNodeImageDigest",
		)
	}

	worldType := reflect.TypeOf(
		WorldSpec{},
	)

	if _, exists := worldType.FieldByName(
		"ArenaNodeImageDigest",
	); exists {
		t.Errorf(
			"WorldSpec still owns ArenaNodeImageDigest",
		)
	}

	bundle, err := Generate(
		baseGenerationInput(
			48001,
			"small_sparse",
		),
	)
	if err != nil {
		t.Fatalf(
			"generate Stage-1 world: %v",
			err,
		)
	}

	for path, raw := range bundle.Files {
		if !strings.HasPrefix(
			path,
			"manifests/",
		) {
			continue
		}

		if bytes.Contains(
			raw,
			[]byte("@sha256:"),
		) {
			t.Errorf(
				"Stage-1 manifest %s contains execution image digest",
				path,
			)
		}
	}
}
