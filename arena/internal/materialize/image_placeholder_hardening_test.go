package materialize

import "testing"

func TestA04MaterializerRejectsConcreteStage1Image(
	t *testing.T,
) {
	text := `spec:
  containers:
    - name: arena-node
      image: ghcr.io/example-owner/arena-runtime@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
`

	_, _, err := replaceManifestImage(
		text,
		logicalArenaNodeImage,
		"ghcr.io/example-owner/arena-runtime@sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
	)
	if err == nil {
		t.Fatal("materializer accepted concrete Stage-1 image")
	}
}

func TestA04MaterializerRejectsWrongStage1Placeholder(
	t *testing.T,
) {
	text := `spec:
  containers:
    - name: arena-node
      image: __ARENA_TRAFFIC_IMAGE__
`

	_, _, err := replaceManifestImage(
		text,
		logicalArenaNodeImage,
		"ghcr.io/example-owner/arena-runtime@sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
	)
	if err == nil {
		t.Fatal("materializer accepted wrong Stage-1 image placeholder")
	}
}

func TestA04MaterializerResolvesExactStage1Placeholder(
	t *testing.T,
) {
	text := `spec:
  containers:
    - name: arena-node
      image: __ARENA_NODE_IMAGE__
`

	want :=
		"ghcr.io/example-owner/arena-runtime@sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

	got, replacements, err := replaceManifestImage(
		text,
		logicalArenaNodeImage,
		want,
	)
	if err != nil {
		t.Fatalf("replace exact Stage-1 placeholder: %v", err)
	}

	if replacements != 1 {
		t.Fatalf("replacement count=%d want=1", replacements)
	}

	expected := "image: " + want
	if !containsText(got, expected) {
		t.Fatalf("resolved manifest missing %q", expected)
	}
}

func containsText(value, want string) bool {
	for index := 0; index+len(want) <= len(value); index++ {
		if value[index:index+len(want)] == want {
			return true
		}
	}
	return false
}
