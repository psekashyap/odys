package server

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/envelope"
)

// Refusal counting: minute windows, the last hour.
const (
	refusalWindow = time.Minute
	refusalKeep   = 60
)

// RefusalFlag registers --refusal-counts.
func RefusalFlag(fs *flag.FlagSet, s *string) {
	fs.StringVar(s, "refusal-counts", "", "absolute file to keep this server's security refusal counts in "+
		"(odys.refusal-counts.v1: reason code and minute only, the last hour; 0600); judged by ops/factory/v2/refusal_watch.py")
}

// StartRefusalCounts makes envelope.WriteError count this server's refusals
// and writes them to path every interval; the returned function writes the
// last counts and stops counting. An empty path counts nothing.
func StartRefusalCounts(path, name string, every time.Duration) (func(), error) {
	if path == "" {
		return func() {}, nil
	}
	if !filepath.IsAbs(path) {
		return nil, fmt.Errorf("--refusal-counts %s: not an absolute path", path)
	}
	if fi, err := os.Lstat(path); err == nil && !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("--refusal-counts %s: not a regular file", path)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	c := envelope.NewRefusalCounter(refusalWindow, refusalKeep, time.Now)
	if err := c.WriteFile(path, name); err != nil {
		return nil, fmt.Errorf("--refusal-counts: %w", err)
	}
	envelope.CountRefusals(c)
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				_ = c.WriteFile(path, name)
			case <-done:
				return
			}
		}
	}()
	var once sync.Once

	return func() {
		once.Do(func() {
			envelope.CountRefusals(nil)
			close(done)
			wg.Wait()
			_ = c.WriteFile(path, name)
		})
	}, nil
}
