//go:build scanprofile

package brainplane_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/synth"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
)

// TestScanBudgetProfile is the evidence behind MaxScan (G4 closure), not a
// check: it is built only with -tags scanprofile and never runs in the
// gate. On the LABELLED SYNTHETIC stress fixture it times page requests
// whose filter matches rarely or never (so each request examines its whole
// scan budget), cold (a fresh store: every chunk a cache miss) and warm,
// at several budgets. Run with -cpuprofile to see where the time goes.
//
//	go test -tags scanprofile -run TestScanBudgetProfile -v -cpuprofile cpu.out ./internal/brainplane
func TestScanBudgetProfile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "stress")
	if _, err := synth.WriteStressBundle(dir, synth.StressOptions); err != nil {
		t.Fatal(err)
	}
	for _, budget := range []int{50_000, 10_000, 5_000} {
		restore := brainplane.SetLimits(brainplane.ChunkRecords, 32_768, budget)
		for _, pass := range []string{"cold", "warm"} {
			var ms []float64
			for rep := 0; rep < 2; rep++ {
				s, err := brainplane.Open(dir, true)
				if err != nil {
					t.Fatal(err)
				}
				m := http.NewServeMux()
				s.Register(m)
				var list struct {
					Data struct {
						Episodes []brainplane.EpisodeRef `json:"episodes"`
					} `json:"data"`
				}
				if _, b := testkit.Get(t, m, "/api/v1/brain/episodes", ""); json.Unmarshal(b, &list) != nil {
					t.Fatal("episode list")
				}
				for _, ep := range list.Data.Episodes {
					base := "/api/v1/brain/episodes/" + ep.EpisodeID + "/logs?limit=400&q=zz-no-record-holds-this&at_s="
					for i := 0; i < 20; i++ {
						at := fmt.Sprintf("%.3f", float64(i)*ep.Window.DurationS/20)
						if pass == "warm" { // fill the cache with the same request first
							testkit.Get(t, m, base+at, "")
						}
						t0 := time.Now()
						if code, b := testkit.Get(t, m, base+at, ""); code != 200 {
							t.Fatalf("%d %s", code, b)
						}
						ms = append(ms, float64(time.Since(t0).Microseconds())/1000)
					}
				}
				_ = s.Close()
			}
			sort.Float64s(ms)
			t.Logf("scan budget %6d %-4s: n=%d p50 %6.1f p95 %6.1f max %6.1f ms per request", budget, pass, len(ms), ms[len(ms)/2], ms[len(ms)*95/100], ms[len(ms)-1])
		}
		restore()
	}
}
