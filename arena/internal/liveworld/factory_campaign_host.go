package liveworld

import (
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
)

// The bounded Factory-v4 campaign controller (internal/factory/campaignrun)
// runs no process of its own: the two kind-node facts its host preflight
// reads go through this package, like the canary's host reads. Both are
// read-only (docker exec ... cat / crictl inspecti); nothing here writes a
// sysctl, a file or a cluster object.

var kindNodePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,62}$`)

// KindNodeInotifyInstances reads one kind node's
// fs.inotify.max_user_instances.
func KindNodeInotifyInstances(ctx context.Context, node string) (int, error) {
	if !kindNodePattern.MatchString(node) {
		return 0, fmt.Errorf("kind node name %q", node)
	}
	out, err := exec.CommandContext(ctx, "docker", "exec", node, "cat", "/proc/sys/fs/inotify/max_user_instances").Output()
	if err != nil {
		return 0, err
	}

	return strconv.Atoi(strings.TrimSpace(string(out)))
}

// KindNodeImageDigest returns the digest a kind node's containerd lists for
// reference -- the same "ctr -n k8s.io images list" DIGEST column the
// deploy path's kindRuntimeImagePreparer verifies, which equals the docker
// image ID a node received through kind load. ("" when absent.)
func KindNodeImageDigest(ctx context.Context, node, reference string) (string, error) {
	if !kindNodePattern.MatchString(node) || reference == "" || strings.HasPrefix(reference, "-") {
		return "", fmt.Errorf("kind node %q / image reference %q", node, reference)
	}
	out, err := exec.CommandContext(ctx, "docker", "exec", node, "ctr", "-n", "k8s.io", "images", "list").Output()
	if err != nil {
		return "", err
	}
	return ctrImageDigest(string(out), reference), nil
}

// ctrImageDigest parses "ctr images list" output (REF TYPE DIGEST ...) the
// same way kindRuntimeImagePreparer.images does.
func ctrImageDigest(out, reference string) string {
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 3 && fields[0] == reference {
			return fields[2]
		}
	}

	return ""
}
