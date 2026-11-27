package liveworld

import "testing"

// The campaign host probe must identify a kind node's runtime image by the
// ctr DIGEST column, the identity the deploy path verifies (it equals the
// docker image ID; crictl repoDigests may be empty after kind load).
func TestCtrImageDigestIsTheDeployPathIdentity(t *testing.T) {
	const ref = "registry.example.invalid/retired-project/arena-dependencies/arena-runtime:day7-f4-e23ef8f287a0"
	out := "REF TYPE DIGEST SIZE PLATFORMS LABELS\n" +
		ref + " application/vnd.oci.image.manifest.v1+json sha256:1c6eb3d6a1ba4d3c3b7eaadfdfc234ed9dd53d186e9a73e8742e659ad8fe1837 15.7 MiB linux/amd64 io.cri-containerd.image=managed\n" +
		ref + "-other application/vnd.oci.image.manifest.v1+json sha256:aaaa 1 MiB linux/amd64 -\n"
	if got := ctrImageDigest(out, ref); got != "sha256:1c6eb3d6a1ba4d3c3b7eaadfdfc234ed9dd53d186e9a73e8742e659ad8fe1837" {
		t.Fatalf("digest %q", got)
	}
	if got := ctrImageDigest(out, ref+"-absent"); got != "" {
		t.Fatalf("absent image reported %q", got)
	}
}
