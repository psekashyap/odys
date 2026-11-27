package liveworld

// R2 cross-version differential (byte identity of the stage files with the
// BRAIN_5S plane OFF). This exact file is compiled into the 72427b7 tree and
// the R2 tree. It drives the real production finalize backend (Prometheus
// range client over real HTTP, file telemetry/log/proof recorders) with the
// 72427b7 episode-finalize arguments, which are exactly what an OFF
// environment passes (no -brain-* flag), for the baseline and the
// observation-window capture, and writes the recorded stage files' digests
// to $R2XV_OUT. Skipped without R2XV_OUT.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// r2xvProm is a deterministic Prometheus query_range: three series of the
// queried namespace, one sample per grid instant, value a function of the
// instant.
type r2xvProm struct{}

func (r2xvProm) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	st, _ := time.Parse(time.RFC3339Nano, q.Get("start"))
	en, _ := time.Parse(time.RFC3339Nano, q.Get("end"))
	stepS, _ := strconv.ParseFloat(q.Get("step"), 64)
	stepMS := int64(stepS * 1000)
	if stepMS <= 0 {
		http.Error(w, "bad step", http.StatusBadRequest)

		return
	}
	ns := "arena-unknown"
	if i := strings.Index(q.Get("query"), `namespace="`); i >= 0 {
		rest := q.Get("query")[i+len(`namespace="`):]
		ns = rest[:strings.Index(rest, `"`)]
	}
	var b strings.Builder
	b.WriteString(`{"status":"success","data":{"resultType":"matrix","result":[`)
	for i, svc := range []string{"svc-001", "svc-002", "svc-003"} {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `{"metric":{"__name__":"http_requests_total","namespace":%q,"service":%q},"values":[`, ns, svc)
		n := 0
		for ms := st.UnixMilli(); ms <= en.UnixMilli(); ms += stepMS {
			if n > 0 {
				b.WriteString(",")
			}
			fmt.Fprintf(&b, `[%s,"%d"]`, strconv.FormatFloat(float64(ms)/1000, 'f', -1, 64), (ms/1000)%997+int64(i))
			n++
		}
		b.WriteString("]}")
	}
	b.WriteString("]}}")
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(b.String()))
}

func TestR2XVStageFiles(t *testing.T) {
	out := os.Getenv("R2XV_OUT")
	if out == "" {
		t.Skip("R2XV_OUT not set")
	}
	srv := httptest.NewServer(r2xvProm{})
	defer srv.Close()
	root := t.TempDir()
	b := v7PhaseBackend(root, "unused", "xv_event")
	b.finalizer = episodeFinalizer{
		querier:  prometheusRangeClient{baseURL: srv.URL, client: &http.Client{}},
		recorder: fileEpisodeTelemetryRecorder{root: root},
	}
	base := time.Date(2026, 11, 15, 1, 23, 17, 996363833, time.UTC)
	for _, c := range []struct {
		phase EpisodeCapturePhase
		start time.Time
	}{{EpisodeCaptureBaseline, base.Add(-5 * time.Minute)}, {EpisodeCaptureFinal, base}} {
		if _, _, err := b.FinalizeEpisode(context.Background(), v7PhaseArgs(c.phase, c.start)); err != nil {
			t.Fatalf("%s: %v", c.phase, err)
		}
	}
	var lines []string
	_ = filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		sum := sha256.Sum256(raw)
		lines = append(lines, fmt.Sprintf("%s  %d  %s", hex.EncodeToString(sum[:]), len(raw), filepath.ToSlash(rel)))
		dst := filepath.Join(out, "stage", rel)
		_ = os.MkdirAll(filepath.Dir(dst), 0o700)

		return os.WriteFile(dst, raw, 0o600)
	})
	if len(lines) == 0 {
		t.Fatal("no stage files recorded")
	}
	sort.Strings(lines)
	if err := os.WriteFile(filepath.Join(out, "stage-files.sha256"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}
