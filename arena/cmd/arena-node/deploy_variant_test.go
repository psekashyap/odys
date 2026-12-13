package main

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/deployvariant"
	"github.com/psekashyap/odys/arena/internal/intervention"
)

func TestDEF010GoodBuildBusinessHookUnchanged(t *testing.T) {
	if got := withDeployVariant(nil, deployvariant.Variant{}, false); got != nil {
		t.Fatalf("good build without control gained a hook: %T", got)
	}
	reg := intervention.NewRegistry(nil)
	base := businessIntervention(reg)
	if got := withDeployVariant(base, deployvariant.Variant{}, false); got != base {
		t.Fatal("good build hook is not the registry itself")
	}
	if _, ok := withDeployVariant(base, deployvariant.BadV1, true).(*deployvariant.Hook); !ok {
		t.Fatal("bad variant not installed")
	}
}

func TestDEF010UnknownVariantRefusesToStart(t *testing.T) {
	t.Setenv(deployvariant.EnvVariant, "bad-v9")
	err := run(context.Background(), []string{"-config", "/nonexistent/arena.yaml"}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "deploy variant") {
		t.Fatalf("unknown variant did not refuse start before anything else: %v", err)
	}
	t.Setenv(deployvariant.EnvVariant, "bad-v1")
	err = run(context.Background(), []string{"-config", "/nonexistent/arena.yaml"}, io.Discard)
	if err == nil || strings.Contains(err.Error(), "deploy variant") {
		t.Fatalf("registered variant refused: %v", err)
	}
}
