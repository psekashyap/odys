package liveworld

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strconv"

	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// GateAProbeURL uses the existing port-forward process/lifecycle stack, but
// addresses the exact observed pod. Operator-supplied URLs are never evidence
// that the immutable target received the qualification traffic.
func GateAProbeURL(ctx context.Context, kubeContext, namespace, pod string) (string, func(), error) {
	name := regexp.MustCompile(`^[a-z0-9][a-z0-9-]*[a-z0-9]$`)
	if !name.MatchString(namespace) || !name.MatchString(pod) {
		return "", nil, fmt.Errorf("invalid Gate-A namespace/pod")
	}
	url, release, err := (kubectlPortForwardStarter{contextName: kubeContext, resource: "pod/" + pod}).Start(ctx, namespace, pod, 8080)
	if err != nil {
		return "", nil, err
	}
	return url + "/work", release, nil
}

// GateAPostgresDSN forwards only the generated datastore service in the
// bound namespace. The fixed world fixture credentials never enter receipts.
func GateAPostgresDSN(ctx context.Context, kubeContext, namespace, datastore string) (string, func(), error) {
	name := regexp.MustCompile(`^[a-z0-9][a-z0-9-]*[a-z0-9]$`)
	if !name.MatchString(namespace) || !name.MatchString(datastore) {
		return "", nil, fmt.Errorf("invalid Gate-A datastore")
	}
	address, release, err := (kubectlPortForwardStarter{contextName: kubeContext}).Start(ctx, namespace, datastore, 5432)
	if err != nil {
		return "", nil, err
	}
	dsn, err := gateAForwardedPostgresDSN(address)
	if err != nil {
		release()
		return "", nil, err
	}
	return dsn, release, nil
}

// gateAForwardedPostgresDSN points the world's canonical PostgreSQL DSN
// (credentials, database, query parameters) at the local port-forward
// endpoint. The forwarded endpoint already carries its local port; the
// in-cluster 5432 is never appended to it (D7A-GATEA-PG-001).
func gateAForwardedPostgresDSN(forwarded string) (string, error) {
	u, err := url.Parse(forwarded)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("invalid Gate-A port-forward endpoint %q", forwarded)
	}
	host, port, err := net.SplitHostPort(u.Host)
	if err != nil || host == "" {
		return "", fmt.Errorf("invalid Gate-A port-forward endpoint %q", forwarded)
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return "", fmt.Errorf("invalid Gate-A port-forward port %q", port)
	}
	dsn, err := url.Parse(worldgen.PostgresDSN("gatea-forwarded"))
	if err != nil {
		return "", err
	}
	dsn.Host = net.JoinHostPort(host, port)
	return dsn.String(), nil
}
