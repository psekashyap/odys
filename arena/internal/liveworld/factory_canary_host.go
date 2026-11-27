package liveworld

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"time"

	"github.com/psekashyap/odys/arena/internal/kubectl"
)

// The Factory-v4 canary safety controller (cmd/arena-factory-canary) runs no
// process of its own: what it observes in the cluster and on the host, and
// the arena-gate episodes it starts, go through this package's execution
// stack -- the shared kubectl adapter and the docker CLI image inspector --
// like every other live-world control-plane process.

// ArenaNamespace is one arena world namespace.
type ArenaNamespace struct {
	Name        string
	Terminating bool
}

// ListArenaNamespaces lists the namespaces of kubeContext whose name
// matches pattern, read-only (kubectl get namespaces), sorted by name.
func ListArenaNamespaces(ctx context.Context, kubeContext string, pattern *regexp.Regexp) ([]ArenaNamespace, error) {
	if kubeContext == "" || pattern == nil {
		return nil, errors.New("an explicit kube context and namespace pattern are required")
	}
	res, err := kubectl.ExecRunner{ContextName: kubeContext, RequireExplicitContext: true}.Run(ctx, "get", "namespaces", "-o", "json")
	if err != nil {
		return nil, err
	}
	var list struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Status struct {
				Phase string `json:"phase"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal(res.Stdout, &list); err != nil {
		return nil, fmt.Errorf("decode namespaces: %w", err)
	}
	var out []ArenaNamespace
	for _, ns := range list.Items {
		if pattern.MatchString(ns.Metadata.Name) {
			out = append(out, ArenaNamespace{Name: ns.Metadata.Name, Terminating: ns.Status.Phase == "Terminating"})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })

	return out, nil
}

// RuntimeImageID is the local image ID of reference, through the same
// docker image inspector the build provenance verifier uses.
func RuntimeImageID(ctx context.Context, reference string) (string, error) {
	image, err := dockerRuntimeImageInspector{runner: dockerCLIImageInspectRunner{}}.Inspect(ctx, reference)
	if err != nil {
		return "", err
	}

	return image.ImageID, nil
}

// RunArenaGateProcess runs one arena-gate invocation to completion with the
// given extra environment, its output to out. Cancelling ctx interrupts it
// (SIGINT, so it tears its world down) and kills it only if it has not
// exited within interruptGrace.
func RunArenaGateProcess(ctx context.Context, binary string, args, env []string, out io.Writer, interruptGrace time.Duration) error {
	if binary == "" || interruptGrace <= 0 {
		return errors.New("an arena-gate binary and a positive interrupt grace are required")
	}
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdout, cmd.Stderr = out, out
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = interruptGrace

	return cmd.Run()
}
