package liveworld

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

type runtimeImagePreparer interface {
	Prepare(context.Context, kubernetesClusterIdentity, verifiedBuildProvenance) error
}

type imagePreparationRunner interface {
	Run(context.Context, string, ...string) ([]byte, error)
}

type execImagePreparationRunner struct {
	commandContext func(context.Context, string, ...string) *exec.Cmd
}

func (r execImagePreparationRunner) Run(ctx context.Context, binary string, args ...string) ([]byte, error) {
	if ctx == nil {
		return nil, fmt.Errorf("image preparation context is required")
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	command := r.commandContext
	if command == nil {
		command = exec.CommandContext
	}
	cmd := command(ctx, binary, args...)
	if cmd == nil {
		return nil, fmt.Errorf("image preparation command unavailable")
	}
	out := &boundedDockerStdout{limit: 4 << 20}
	cmd.Stdout = out
	cmd.Stderr = io.Discard
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil || out.overflow {
		return nil, fmt.Errorf("image preparation command failed")
	}
	return out.Bytes(), nil
}

type kindRuntimeImagePreparer struct{ runner imagePreparationRunner }

var kindTargetName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
var runtimeRepository = regexp.MustCompile(`^[a-z0-9][a-z0-9._:/-]*$`)

// Canonicalize the store name only; the semantic bundle and workload image are unchanged.
func canonicalRuntimeReference(ref string) (string, string, error) {
	digest, err := immutableImageDigest(ref)
	if err != nil {
		return "", "", err
	}
	repo := strings.Split(ref, "@")[0]
	if !runtimeRepository.MatchString(repo) {
		return "", "", fmt.Errorf("invalid runtime repository")
	}
	if colon := strings.LastIndex(repo, ":"); colon > strings.LastIndex(repo, "/") {
		repo = repo[:colon]
	}
	parts := strings.Split(repo, "/")
	if len(parts) == 1 || (!strings.ContainsAny(parts[0], ".:") && parts[0] != "localhost") {
		repo = "docker.io/" + repo
	}
	if strings.HasPrefix(repo, "index.docker.io/") {
		repo = "docker.io/" + strings.TrimPrefix(repo, "index.docker.io/")
	}
	if !strings.Contains(repo, "/") {
		repo = "docker.io/" + repo
	}
	if strings.HasPrefix(repo, "docker.io/") && strings.Count(repo, "/") == 1 {
		repo = "docker.io/library/" + strings.TrimPrefix(repo, "docker.io/")
	}
	return repo + "@" + digest, digest, nil
}

func (p kindRuntimeImagePreparer) Prepare(ctx context.Context, target kubernetesClusterIdentity, verified verifiedBuildProvenance) (err error) {
	// Collapse all backend diagnostics at this boundary.
	defer func() {
		if err != nil {
			err = fmt.Errorf("prepare Kind runtime image failed")
		}
	}()
	if ctx == nil || validateKubernetesClusterIdentity(target) != nil {
		return fmt.Errorf("invalid target")
	}
	contextKind := strings.HasPrefix(target.KubectlContext, "kind-")
	clusterKind := strings.HasPrefix(target.KubernetesCluster, "kind-")
	if !contextKind && !clusterKind {
		return nil
	}
	// Reuse the observed kubeconfig cluster identity, including for renamed contexts.
	name := strings.TrimPrefix(target.KubernetesCluster, "kind-")
	if !clusterKind || !kindTargetName.MatchString(name) || (contextKind && target.KubectlContext != target.KubernetesCluster) {
		return fmt.Errorf("ambiguous Kind target")
	}
	if p.runner == nil {
		return fmt.Errorf("runner required")
	}
	if err := validateVerifiedBuildProvenance(buildProvenanceRequest{ClaimedGeneratorRevision: verified.GeneratorRevision, RuntimeImageReference: verified.RuntimeImageReference}, verified); err != nil {
		return err
	}
	required, digest, err := canonicalRuntimeReference(verified.RuntimeImageReference)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	run := p.runner.Run
	// The name alone is not authority: independently prove the local Kind cluster
	// has the same live kube-system UID already observed via Arena's explicit context.
	config, err := run(ctx, "kind", "get", "kubeconfig", "--name", name)
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "arena-kind-image-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir) // Only this invocation's private files.
	configPath := filepath.Join(dir, "kubeconfig")
	if err := os.WriteFile(configPath, config, 0600); err != nil {
		return err
	}
	uid, err := run(ctx, "kubectl", "--kubeconfig", configPath, "--context", "kind-"+name, "get", "namespace", "kube-system", "-o", "jsonpath={.metadata.uid}")
	if err != nil || strings.TrimSpace(string(uid)) != target.KubeSystemUID {
		return fmt.Errorf("Kind identity mismatch")
	}
	raw, err := run(ctx, "kind", "get", "nodes", "--name", name)
	if err != nil {
		return err
	}
	nodes := strings.Fields(string(raw))
	if len(nodes) == 0 {
		return fmt.Errorf("no Kind nodes")
	}
	sort.Strings(nodes)
	for i, node := range nodes {
		if !kindTargetName.MatchString(node) || (i > 0 && nodes[i-1] == node) {
			return fmt.Errorf("invalid Kind nodes")
		}
		label, err := run(ctx, "docker", "inspect", "--format", `{{ index .Config.Labels "io.x-k8s.kind.cluster" }}`, node)
		if err != nil || strings.TrimSpace(string(label)) != name {
			return fmt.Errorf("Kind node membership mismatch")
		}
	}
	live, err := run(ctx, "kubectl", "--kubeconfig", configPath, "--context", "kind-"+name, "get", "nodes", "-o", "jsonpath={.items[*].metadata.name}")
	liveNodes := strings.Fields(string(live))
	sort.Strings(liveNodes)
	if err != nil || strings.Join(liveNodes, "\n") != strings.Join(nodes, "\n") {
		return fmt.Errorf("Kind node coverage mismatch")
	}
	// Inspect every node before any import or alias mutation; never overwrite a
	// conflicting destination, even if another node needs content delivery.
	var loadNodes []string
	for _, node := range nodes {
		images, err := p.images(ctx, node)
		if err != nil {
			return err
		}
		if got, ok := images[required]; ok && got != digest {
			return fmt.Errorf("destination mismatch")
		}
		if matchingImage(images, digest) == "" {
			loadNodes = append(loadNodes, node)
		}
	}
	if len(loadNodes) > 0 {
		archive := filepath.Join(dir, "runtime.tar")
		if _, err := run(ctx, "docker", "image", "save", "--output", archive, verified.RuntimeImageReference); err != nil {
			return err
		}
		if _, err := run(ctx, "kind", "load", "image-archive", "--name", name, "--nodes", strings.Join(loadNodes, ","), archive); err != nil {
			return err
		}
	}
	for _, node := range nodes {
		images, err := p.images(ctx, node)
		if err != nil {
			return err
		}
		if got, ok := images[required]; ok {
			if got != digest {
				return fmt.Errorf("destination mismatch")
			}
			continue
		}
		source := matchingImage(images, digest)
		if source == "" {
			return fmt.Errorf("verified descriptor unavailable")
		}
		// Re-read immediately before tagging to reject a source that changed.
		check, err := p.images(ctx, node)
		if err != nil || check[source] != digest {
			return fmt.Errorf("source mismatch")
		}
		if _, err := run(ctx, "docker", "exec", node, "ctr", "-n", "k8s.io", "images", "tag", source, required); err != nil {
			return err
		}
		after, err := p.images(ctx, node)
		if err != nil || after[required] != digest {
			return fmt.Errorf("binding verification failed")
		}
	}
	return nil
}

func matchingImage(images map[string]string, digest string) string {
	refs := make([]string, 0, len(images))
	for ref, actual := range images {
		if actual == digest {
			refs = append(refs, ref)
		}
	}
	sort.Strings(refs)
	if len(refs) == 0 {
		return ""
	}
	return refs[0]
}

func (p kindRuntimeImagePreparer) images(ctx context.Context, node string) (map[string]string, error) {
	raw, err := p.runner.Run(ctx, "docker", "exec", node, "ctr", "-n", "k8s.io", "images", "list")
	if err != nil {
		return nil, err
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	header := strings.Fields(lines[0])
	if len(header) < 3 || header[0] != "REF" || header[1] != "TYPE" || header[2] != "DIGEST" {
		return nil, fmt.Errorf("invalid image inventory")
	}
	images := map[string]string{}
	for _, line := range lines[1:] {
		fields := strings.Fields(line)
		if len(fields) < 3 || strings.HasPrefix(fields[0], "-") {
			return nil, fmt.Errorf("invalid image descriptor")
		}
		if _, err := immutableImageDigest("image@" + fields[2]); err != nil {
			return nil, err
		}
		if _, exists := images[fields[0]]; exists {
			return nil, fmt.Errorf("duplicate image name")
		}
		images[fields[0]] = fields[2]
	}
	return images, nil
}
