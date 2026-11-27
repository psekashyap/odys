package targetedcanary

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
)

func TestSealedProjectionAndCanonicalReceiptPinsRemainDistinct(t *testing.T) {
	canonical := []byte("{\n  \"receipt\": \"original\"\n}\n")
	compact := []byte("{\"receipt\":\"original\"}")
	h := sha256.Sum256(compact)
	projection := hex.EncodeToString(h[:])
	if err := ValidateReceiptProjection(canonical, projection); err != nil {
		t.Fatal(err)
	}
	if err := ValidateReceiptProjection([]byte("{\"receipt\":\"other\"}"), projection); err == nil {
		t.Fatal("wrong receipt projected to sealed evidence")
	}
	dir := t.TempDir()
	refs := map[string]production.ArtifactRef{}
	for _, id := range []string{"F-ERROR-RATE", "F-SERVICE-LATENCY", "F-PG-LOCK-CONTENTION", "F-REDIS-LATENCY"} {
		p := filepath.Join(dir, id+".json")
		if err := os.WriteFile(p, canonical, 0600); err != nil {
			t.Fatal(err)
		}
		h := sha256.Sum256(canonical)
		refs[id] = production.ArtifactRef{Path: p, SHA256: hex.EncodeToString(h[:])}
	}
	if err := VerifyEpisodeReceiptStore(dir, refs); err != nil {
		t.Fatal(err)
	}
	// A scientifically identical compact projection is still the wrong raw
	// credential bytes. Neither canonical validation nor raw hashes relax.
	if err := os.WriteFile(filepath.Join(dir, "F-ERROR-RATE.json"), compact, 0600); err != nil {
		t.Fatal(err)
	}
	if err := VerifyEpisodeReceiptStore(dir, refs); err == nil {
		t.Fatal("canonical qualification file replaced by compact evidence")
	}
}

func TestSourceAuthorityAndArtifactBindings(t *testing.T) {
	a := production.TargetedCanaryAuthority{Build: production.CanaryBuild{GeneratorSHA: strings.Repeat("a", 40)}, SourceManifest: production.ArtifactRef{SHA256: strings.Repeat("b", 64)}}
	s := SourceAuthority{Schema: "d7a.targeted-canary-source-authority.v1", GeneratorSHA: a.Build.GeneratorSHA, SourceManifestSHA256: a.SourceManifest.SHA256, Build: a.Build}
	raw, _ := json.Marshal(s)
	if err := ValidateSourceAuthority(raw, a); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*SourceAuthority){func(s *SourceAuthority) { s.GeneratorSHA = strings.Repeat("c", 40) }, func(s *SourceAuthority) { s.SourceManifestSHA256 = strings.Repeat("c", 64) }, func(s *SourceAuthority) { s.Build.ArenaCtl.SHA256 = strings.Repeat("c", 64) }} {
		bad := s
		mutate(&bad)
		raw, _ := json.Marshal(bad)
		if ValidateSourceAuthority(raw, a) == nil {
			t.Fatal("wrong source/component authority admitted")
		}
	}
	p := filepath.Join(t.TempDir(), "artifact")
	if err := os.WriteFile(p, []byte("mutated"), 0400); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadPinned(production.ArtifactRef{Path: p, SHA256: strings.Repeat("b", 64)}); err == nil {
		t.Fatal("mutated artifact admitted")
	}
}

func TestCanaryAuthorityCannotOverrideQualificationBuild(t *testing.T) {
	build := qualification.BuildIdentity{ExecutableSHA256: strings.Repeat("a", 64), VCSRevision: strings.Repeat("b", 40), GoVersion: "go1.22.12"}
	in := Inputs{Authority: production.TargetedCanaryAuthority{Build: production.CanaryBuild{GeneratorSHA: build.VCSRevision, GoVersion: build.GoVersion, ArenaGate: production.ArtifactRef{SHA256: build.ExecutableSHA256}}}, Params: production.SealedParametersFile{Params: production.SealedParameters{ArenaGateSHA256: strings.Repeat("c", 64), GeneratorSHA: strings.Repeat("d", 40)}}}
	err := in.VerifyConsumer(build)
	if err == nil || !strings.Contains(err.Error(), "CANARY_QUALIFICATION_BUILD_MISMATCH") {
		t.Fatalf("old-build qualification was not refused before store/world access: %v", err)
	}
}

func TestMissingCanaryAuthorityFailsClosed(t *testing.T) {
	if _, err := Load("/missing/canary-authority", strings.Repeat("a", 64)); err == nil {
		t.Fatal("missing authority admitted")
	}
}
