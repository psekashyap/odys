package d9live_test

import (
	"context"
	"errors"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory/d9live"
	"github.com/psekashyap/odys/arena/internal/factory/d9live/d9livetest"
	"github.com/psekashyap/odys/arena/internal/liveworld"
)

// F09-MINIO-CONTRACT-1 (C10): the run configuration names the MinIO image
// contract; only the two versioned contracts are accepted, and a selected
// one is recorded in the readiness report.
func TestC10RunConfigMinIOImageContract(t *testing.T) {
	for _, v := range []string{"", liveworld.MinIOImageContractV1, liveworld.MinIOImageContractV2} {
		f := d9livetest.New(t)
		f.Cfg.MinIOImageContract = v
		f.Save()
		inv := f.Invocation(d9live.ScopeCheck)
		inv.Getenv = func(string) string { return "" }
		b, err := d9live.Build(context.Background(), inv)
		if err != nil {
			t.Fatalf("%q refused: %v", v, err)
		}
		has := false
		for _, c := range b.Report.Checks {
			has = has || (c.Name == "minio_image_contract" && c.Status == "PASS")
		}
		if has != (v != "") {
			t.Fatalf("%q: minio_image_contract recorded %t", v, has)
		}
	}
	for _, v := range []string{"arena.minio-image.v3", liveworld.MinIOImageV2, "v2", liveworld.MinIOImageContractV2 + " "} {
		f := d9livetest.New(t)
		f.Cfg.MinIOImageContract = v
		f.Save()
		inv := f.Invocation(d9live.ScopeCheck)
		inv.Getenv = func(string) string { return "" }
		b, err := d9live.Build(context.Background(), inv)
		if !errors.Is(err, d9live.ErrRefused) {
			t.Fatalf("%q accepted", v)
		}
		checkStatus(t, b, "run_config", "REFUSED")
	}
}
