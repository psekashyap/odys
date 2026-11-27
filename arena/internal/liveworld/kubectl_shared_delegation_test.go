package liveworld

import (
	"context"
	"os"
	"strings"
	"testing"
)

// Characterization: both arena-ctl runners are thin wrappers over the shared
// internal/kubectl primitive, with their historical types, fields and error
// text preserved.
func TestKubectlRunnersDelegateToSharedPrimitive(t *testing.T) {
	for _, name := range []string{"kubectl_apply.go"} {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "os/exec") || strings.Contains(string(b), "exec.CommandContext") {
			t.Errorf("%s still builds kubectl processes itself", name)
		}
	}

	src, err := os.ReadFile("kubectl_adapters.go")
	if err != nil {
		t.Fatal(err)
	}
	body := string(src)
	start := strings.Index(body, "func (r execKubectlRunner) Run(")
	end := strings.Index(body, "type kubectlWorldChecker struct")
	if start < 0 || end < start || strings.Contains(body[start:end], "exec.CommandContext") {
		t.Fatal("execKubectlRunner.Run must delegate to the shared runner")
	}
}

func TestKubectlRunnerErrorTextPreserved(t *testing.T) {
	ctx := context.Background()

	if _, err := (execKubectlRunner{binary: "/bin/echo", requireExplicitContext: true}).Run(ctx, "x"); err == nil || err.Error() != "explicit kubectl context is required" {
		t.Fatalf("read runner: %v", err)
	}
	if _, err := (execKubectlStdinRunner{binary: "/bin/echo", requireExplicitContext: true}).RunWithStdin(ctx, nil, "x"); err == nil || err.Error() != "explicit kubectl context is required" {
		t.Fatalf("stdin runner: %v", err)
	}

	_, err := (execKubectlRunner{binary: "/bin/sh"}).Run(ctx, "-c", "exit 3")
	if err == nil || !strings.HasPrefix(err.Error(), "kubectl command failed: ") {
		t.Fatalf("read runner failure text: %v", err)
	}
	_, err = (execKubectlStdinRunner{binary: "/bin/sh"}).RunWithStdin(ctx, nil, "-c", "exit 3")
	if err == nil || !strings.HasPrefix(err.Error(), "run kubectl: ") {
		t.Fatalf("stdin runner failure text: %v", err)
	}
}
