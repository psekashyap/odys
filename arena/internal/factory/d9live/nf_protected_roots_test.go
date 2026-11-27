package d9live_test

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory/d9live"
	"github.com/psekashyap/odys/arena/internal/factory/d9live/d9livetest"
)

// HOME-PATH: the historical state trees are protected under the running
// user's home (not only the original VM's), and the configured
// host.protected_roots are enforced by the static check as well.
func TestNFProtectedRootsFollowTheHostHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	cases := []struct {
		name string
		edit func(f *d9livetest.Fixture)
	}{
		{"root contains the host's Day 8 state", func(f *d9livetest.Fixture) { f.Cfg.Root = home }},
		{"root inside a configured protected root", func(f *d9livetest.Fixture) {
			f.Cfg.Host.ProtectedRoots = append(f.Cfg.Host.ProtectedRoots, filepath.Dir(f.Cfg.Root))
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := d9livetest.New(t)
			tc.edit(f)
			f.Save()
			b, err := build(t, f, d9live.ScopeCheck)
			if !errors.Is(err, d9live.ErrRefused) {
				t.Fatalf("not refused: %v", err)
			}
			if c := checkStatus(t, b, "run_config", "REFUSED"); !strings.Contains(c.Detail, "protected root") {
				t.Fatalf("refused for another reason: %s", c.Detail)
			}
		})
	}
}
