package releasegate

import (
	"net/http"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/httpx"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/safefs"
)

// Web takes the strict snapshot a release requires of the built web
// application in dir, digests exactly the bytes it will serve
// (release.WebAssetsFromFiles) and returns a handler serving only those
// bytes. The caller binds the digest to its release.
func Web(dir string) (http.Handler, string, error) {
	if dir == "" {
		return nil, "", refuse("release mode requires --web-dir: the signed web-assets commitment is always enforced")
	}
	snap, err := safefs.Take(dir, safefs.DefaultLimits)
	if err != nil {
		return nil, "", err
	}
	if !snap.Strict() {
		return nil, "", refuse("release mode needs the strict web snapshot (Linux amd64/arm64)")
	}
	_, digest, err := release.WebAssetsFromFiles(snap.Files())
	if err != nil {
		return nil, "", err
	}
	h, err := httpx.StaticFS(snap)
	if err != nil {
		return nil, "", err
	}

	return h, digest, nil
}
