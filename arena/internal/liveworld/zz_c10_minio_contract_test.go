package liveworld

import (
	"strings"
	"testing"
)

// F09-MINIO-CONTRACT-1 (C10): the scientific MinIO image is one of two
// versioned, digest-pinned contracts; v1 (the Day 8 GAR pin) stays the
// default, v2 (the Chainguard build) only when explicitly selected; nothing
// else, and never together with the diagnostic switch.
func TestC10MinIOImageContracts(t *testing.T) {
	env := func(m map[string]string) func(string) (string, bool) {
		return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
	}
	for name, c := range map[string]struct {
		env  map[string]string
		want string
	}{
		"unset is v1":        {map[string]string{}, currentMinIOImage},
		"empty is v1":        {map[string]string{EnvMinIOImageContract: ""}, currentMinIOImage},
		"v1":                 {map[string]string{EnvMinIOImageContract: MinIOImageContractV1}, currentMinIOImage},
		"v2":                 {map[string]string{EnvMinIOImageContract: MinIOImageContractV2}, MinIOImageV2},
		"cleared diagnostic": {map[string]string{EnvMinIOImageContract: MinIOImageContractV2, EnvDiagnosticMinIOImage: ""}, MinIOImageV2},
	} {
		if got, err := minIOImageForDeploy(env(c.env)); err != nil || got != c.want {
			t.Fatalf("%s: %q %v", name, got, err)
		}
	}
	for name, m := range map[string]map[string]string{
		"unknown contract":         {EnvMinIOImageContract: "arena.minio-image.v3"},
		"an image, not a contract": {EnvMinIOImageContract: MinIOImageV2},
		"contract with spaces":     {EnvMinIOImageContract: MinIOImageContractV2 + " "},
		"contract and diagnostic":  {EnvMinIOImageContract: MinIOImageContractV1, EnvDiagnosticMinIOImage: DiagnosticMinIOImage},
	} {
		if got, err := minIOImageForDeploy(env(m)); err == nil {
			t.Fatalf("%s accepted as %q", name, got)
		}
	}
	// Both contracts are digest-pinned; v2 is exactly the image the
	// diagnostic lane qualified, and differs from v1.
	for _, img := range []string{currentMinIOImage, MinIOImageV2} {
		if i := strings.Index(img, "@sha256:"); i < 0 || len(img)-i-len("@sha256:") != 64 || strings.Contains(img[strings.LastIndex(img[:i], "/")+1:i], ":") {
			t.Fatalf("%q is not a digest-only pin", img)
		}
	}
	if MinIOImageV2 != DiagnosticMinIOImage || MinIOImageV2 == currentMinIOImage {
		t.Fatalf("v2 %q is not the qualified diagnostic image %q, or equals v1", MinIOImageV2, DiagnosticMinIOImage)
	}
}
