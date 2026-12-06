package worldgen

import "testing"

func TestD4Found015CanonicalBundleSHA256RejectsPathContentShiftCollision(
	t *testing.T,
) {
	first := map[string][]byte{
		"configs/a.yaml": []byte("X"),
	}

	second := map[string][]byte{
		"configs/a.yamlX": []byte{},
	}

	firstSHA := canonicalBundleSHA256(
		first,
	)

	secondSHA := canonicalBundleSHA256(
		second,
	)

	if firstSHA == secondSHA {
		t.Fatalf(
			"canonical world-bundle hash is boundary-ambiguous: first=%s second=%s",
			firstSHA,
			secondSHA,
		)
	}
}
