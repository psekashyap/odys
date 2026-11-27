package liveworld

import (
	"context"
	"fmt"
	"net"
	"regexp"
	"strings"
)

// datastoreAddressResolver reads the cluster IP of one Service.
type datastoreAddressResolver interface {
	ClusterIP(ctx context.Context, namespace, service string) (string, error)
}

var datastoreServiceNamePattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)

// kubectlDatastoreAddressResolver is a read-only `kubectl get service`
// through the live-world read runner and its explicit context. It never
// creates, exposes or forwards anything.
type kubectlDatastoreAddressResolver struct {
	runner kubectlRunner
}

func (r kubectlDatastoreAddressResolver) ClusterIP(ctx context.Context, namespace, service string) (string, error) {
	if r.runner == nil {
		return "", fmt.Errorf("datastore address kubectl runner is required")
	}
	if !datastoreServiceNamePattern.MatchString(namespace) || !datastoreServiceNamePattern.MatchString(service) {
		return "", fmt.Errorf("datastore address request is invalid")
	}

	result, err := r.runner.Run(ctx, "get", "service", service, "-n", namespace, "-o", "jsonpath={.spec.clusterIP}")
	if err != nil {
		// Do not propagate kubectl diagnostics.
		return "", fmt.Errorf("read datastore service address")
	}
	ip := net.ParseIP(strings.TrimSpace(string(result.Stdout)))
	if ip == nil {
		return "", fmt.Errorf("datastore service has no cluster IP")
	}

	return ip.String(), nil
}

// DatastoreAddresses returns the cluster IP of each named world datastore
// Service in the episode namespace. A datastore whose address cannot be read
// is left out, never guessed: tooling that needs it fails closed.
func (s *EpisodeSession) DatastoreAddresses(ctx context.Context, datastores []string) map[string]string {
	out := map[string]string{}
	if s.deps.DatastoreAddresses == nil || !s.prepared {
		return out
	}
	namespace := s.Namespace()
	for _, name := range datastores {
		if ip, err := s.deps.DatastoreAddresses.ClusterIP(ctx, namespace, name); err == nil {
			out[name] = ip
		}
	}

	return out
}
