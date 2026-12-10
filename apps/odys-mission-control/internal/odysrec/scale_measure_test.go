//go:build odysmeasure

package odysrec

import (
	"os"
	"runtime"
	"strings"
	"testing"
	"time"
)

// TestMeasureLoad loads a staged records directory and reports the time,
// the live Go heap and the process RSS. It runs only when
// ODYS_MEASURE_RECORDS names the directory (ODYS_MEASURE_INDEX: its replay
// index): it measures a real campaign and is never part of a default run.
// Built only with -tags odysmeasure, so a default run neither compiles nor
// skips it (the check manifest counts every skipped test).
// The numbers behind MaxRecordFiles came from it.
func TestMeasureLoad(t *testing.T) {
	dir := os.Getenv("ODYS_MEASURE_RECORDS")
	if dir == "" {
		t.Skip("ODYS_MEASURE_RECORDS is not set")
	}
	o := Options{RecordsDir: dir}
	if ix := os.Getenv("ODYS_MEASURE_INDEX"); ix != "" {
		o.ReplayIndexes = []string{ix}
	}
	runtime.GC()
	start := time.Now()
	s, err := Load(o)
	if err != nil {
		t.Fatal(err)
	}
	took := time.Since(start)
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	status, _ := os.ReadFile("/proc/self/status")
	var rss, hwm string
	for _, l := range strings.Split(string(status), "\n") {
		if v, ok := strings.CutPrefix(l, "VmRSS:"); ok {
			rss = strings.TrimSpace(v)
		}
		if v, ok := strings.CutPrefix(l, "VmHWM:"); ok {
			hwm = strings.TrimSpace(v)
		}
	}
	t.Logf("records=%d refused=%d views=%d decisions=%d load=%s heap_live=%d MiB heap_sys=%d MiB rss=%s peak_rss=%s",
		len(s.records), len(s.refusals), len(s.views), len(s.summaries), took.Round(time.Millisecond), m.HeapAlloc>>20, m.HeapSys>>20, rss, hwm)
	runtime.KeepAlive(s)
}
