package qualification

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMeasuredExecutableBuildMatchesRunningConsumer(t *testing.T) {
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	measured, err := ExecutableBuild(path)
	if err != nil {
		t.Fatal(err)
	}
	current, err := CurrentBuild()
	if err != nil {
		t.Fatal(err)
	}
	if measured != current {
		t.Fatalf("measured %+v current %+v", measured, current)
	}
	bad := filepath.Join(t.TempDir(), "not-go-executable")
	if err := os.WriteFile(bad, []byte("untrusted binary"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ExecutableBuild(bad); err == nil {
		t.Fatal("non-Go consumer admitted")
	}
	if _, err := ExecutableBuild(bad + ".missing"); err == nil {
		t.Fatal("missing consumer admitted")
	}
}
