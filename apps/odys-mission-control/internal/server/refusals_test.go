package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/envelope"
)

func TestRefusalCountsAreWrittenAndStopped(t *testing.T) {
	p := filepath.Join(t.TempDir(), "brain-REFUSALS.json")
	stop, err := StartRefusalCounts(p, "brain", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(p); err != nil || !strings.Contains(string(b), `"windows":[]`) {
		t.Fatalf("no first file: %s %v", b, err)
	}
	envelope.WriteError(httptest.NewRecorder(), http.StatusUnauthorized, "unauthorized")
	stop()
	b, _ := os.ReadFile(p)
	if !strings.Contains(string(b), `"unauthorized":1`) || !strings.Contains(string(b), `"server":"brain"`) {
		t.Fatalf("%s", b)
	}
	envelope.WriteError(httptest.NewRecorder(), http.StatusUnauthorized, "unauthorized")
	if b2, _ := os.ReadFile(p); string(b2) != string(b) {
		t.Fatal("counted after stop")
	}
}

func TestRefusalCountsNeedAnAbsolutePlainFile(t *testing.T) {
	if stop, err := StartRefusalCounts("", "brain", time.Hour); err != nil || stop == nil {
		t.Fatalf("an empty path must count nothing and succeed: %v", err)
	}
	dir := t.TempDir()
	link := filepath.Join(dir, "link.json")
	_ = os.Symlink(filepath.Join(dir, "elsewhere.json"), link)
	for _, p := range []string{"relative.json", link, dir, filepath.Join(dir, "missing", "x.json")} {
		if _, err := StartRefusalCounts(p, "brain", time.Hour); err == nil {
			t.Errorf("%s accepted", p)
		}
	}
}
