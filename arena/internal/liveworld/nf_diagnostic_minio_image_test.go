package liveworld

import "testing"

// D4-BLK-4 diagnostic substitute: unset keeps the pinned image; only the
// exact allowlisted reference selects the substitute; anything else refuses.
func TestNFDiagnosticMinIOImageIsAllowlisted(t *testing.T) {
	env := func(v string, set bool) func(string) (string, bool) {
		return func(k string) (string, bool) {
			switch k {
			case EnvMinIOImageContract: // C10: no contract selected
				return "", false
			case EnvDiagnosticMinIOImage:
				return v, set
			}
			t.Fatalf("read %s", k)
			return "", false
		}
	}
	if got, err := minIOImageForDeploy(env("", false)); err != nil || got != currentMinIOImage {
		t.Fatalf("unset: %q %v", got, err)
	}
	if got, err := minIOImageForDeploy(env("", true)); err != nil || got != currentMinIOImage {
		t.Fatalf("empty: %q %v", got, err)
	}
	if got, err := minIOImageForDeploy(env(DiagnosticMinIOImage, true)); err != nil || got != DiagnosticMinIOImage {
		t.Fatalf("allowlisted: %q %v", got, err)
	}
	for _, bad := range []string{"cgr.dev/chainguard/minio:latest", "minio/minio", DiagnosticMinIOImage + " ", currentMinIOImage} {
		if got, err := minIOImageForDeploy(env(bad, true)); err == nil {
			t.Fatalf("%q accepted as %q", bad, got)
		}
	}
}
