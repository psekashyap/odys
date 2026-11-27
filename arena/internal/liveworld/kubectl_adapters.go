package liveworld

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	sharedkubectl "github.com/psekashyap/odys/arena/internal/kubectl"
	"github.com/psekashyap/odys/arena/internal/materialize"
	"github.com/psekashyap/odys/arena/internal/readiness"
)

type kubectlResult struct {
	Stdout []byte
	Stderr []byte
}

type kubectlRunner interface {
	Run(
		ctx context.Context,
		args ...string,
	) (kubectlResult, error)
}

type execKubectlRunner struct {
	binary                 string
	contextName            string
	requireExplicitContext bool
}

func (r execKubectlRunner) Run(
	ctx context.Context,
	args ...string,
) (kubectlResult, error) {
	result, err := sharedkubectl.ExecRunner{
		Binary:                 r.binary,
		ContextName:            r.contextName,
		RequireExplicitContext: r.requireExplicitContext,
	}.Run(ctx, args...)

	return kubectlResult{
		Stdout: result.Stdout,
		Stderr: result.Stderr,
	}, err
}

type kubectlWorldChecker struct {
	runner kubectlRunner
}

type deploymentListProjection struct {
	Items []deploymentProjection `json:"items"`
}

type deploymentProjection struct {
	Metadata deploymentMetadataProjection `json:"metadata"`
	Spec     deploymentSpecProjection     `json:"spec"`
	Status   deploymentStatusProjection   `json:"status"`
}

type deploymentMetadataProjection struct {
	Name       string `json:"name"`
	Generation int64  `json:"generation"`
}

type deploymentSpecProjection struct {
	Replicas *int32 `json:"replicas"`
}

type deploymentStatusProjection struct {
	ObservedGeneration int64 `json:"observedGeneration"`

	ReadyReplicas     int32 `json:"readyReplicas"`
	UpdatedReplicas   int32 `json:"updatedReplicas"`
	AvailableReplicas int32 `json:"availableReplicas"`

	Conditions []deploymentConditionProjection `json:"conditions"`
}

type deploymentConditionProjection struct {
	Type   string `json:"type"`
	Status string `json:"status"`
}

func (c kubectlWorldChecker) CheckWorld(
	ctx context.Context,
	world DeployedWorld,
) (readiness.KubernetesStatus, error) {
	if ctx == nil {
		return readiness.KubernetesStatus{}, fmt.Errorf(
			"Kubernetes readiness context is required",
		)
	}

	if c.runner == nil {
		return readiness.KubernetesStatus{}, fmt.Errorf(
			"kubectl runner is required",
		)
	}

	result, err := c.runner.Run(
		ctx,
		"get",
		"deployments",
		"--namespace",
		world.Namespace,
		"--output",
		"json",
	)
	if err != nil {
		return readiness.KubernetesStatus{}, fmt.Errorf(
			"query Kubernetes deployment readiness: %w",
			err,
		)
	}

	var list deploymentListProjection

	decoder := json.NewDecoder(
		bytes.NewReader(
			result.Stdout,
		),
	)

	if err := decoder.Decode(
		&list,
	); err != nil {
		return readiness.KubernetesStatus{}, fmt.Errorf(
			"decode Kubernetes deployment projection: %w",
			err,
		)
	}

	if decoder.More() {
		return readiness.KubernetesStatus{}, fmt.Errorf(
			"Kubernetes deployment projection contains trailing JSON",
		)
	}

	byName := make(
		map[string]deploymentProjection,
		len(list.Items),
	)

	for _, deployment := range list.Items {
		if deployment.Metadata.Name == "" {
			return readiness.KubernetesStatus{}, fmt.Errorf(
				"Kubernetes deployment projection contains unnamed deployment",
			)
		}

		if _, exists := byName[deployment.Metadata.Name]; exists {
			return readiness.KubernetesStatus{}, fmt.Errorf(
				"Kubernetes deployment projection contains duplicate deployment identity %q",
				deployment.Metadata.Name,
			)
		}

		byName[deployment.Metadata.Name] = deployment
	}

	status := readiness.KubernetesStatus{
		ExpectedWorkloads: len(
			world.ExpectedWorkloads,
		),
	}

	for _, expectedName := range world.ExpectedWorkloads {
		deployment, exists := byName[expectedName]

		if !exists {
			// An expected deployment that never materialized is an
			// explicit partial-world failure. It cannot disappear from
			// the readiness denominator.
			status.FailedWorkloads++

			continue
		}

		if deploymentHasReplicaFailure(
			deployment,
		) {
			status.FailedWorkloads++

			continue
		}

		if deploymentFullyReady(
			deployment,
		) {
			status.ReadyWorkloads++
		}
	}

	expectedRoutes, routableRoutes, err := c.checkWorldRoutes(
		ctx,
		world,
	)
	if err != nil {
		return readiness.KubernetesStatus{}, err
	}

	status.RoutesVerified = true
	status.ExpectedRoutes = expectedRoutes
	status.RoutableRoutes = routableRoutes

	return status, nil
}

// worldServicePattern is the Arena service identity: every such expected
// workload must be reachable through a Service of the same name.
var worldServicePattern = regexp.MustCompile(`^svc-[0-9]{3}$`)

type routeListProjection struct {
	Items []routeItemProjection `json:"items"`
}

type routeItemProjection struct {
	Kind     string                  `json:"kind"`
	Metadata routeMetadataProjection `json:"metadata"`
	Spec     routeServiceSpec        `json:"spec"`

	Endpoints []routeEndpointProjection `json:"endpoints"`
}

type routeMetadataProjection struct {
	Name   string            `json:"name"`
	Labels map[string]string `json:"labels"`
}

type routeServiceSpec struct {
	Type     string            `json:"type"`
	Selector map[string]string `json:"selector"`
}

type routeEndpointProjection struct {
	Conditions struct {
		Ready       *bool `json:"ready"`
		Terminating *bool `json:"terminating"`
	} `json:"conditions"`
}

// checkWorldRoutes counts the Services the world routes through and those
// with at least one ready, non-terminating endpoint. A route is every
// selector-backed Service in the namespace plus every expected Arena service
// workload (which must have a same-named Service). The first semantic probe
// is a real request across the call graph and async queues, so it may only
// be sent once every route has a ready endpoint (D6-PCR-03, G9).
func (c kubectlWorldChecker) checkWorldRoutes(
	ctx context.Context,
	world DeployedWorld,
) (int, int, error) {
	result, err := c.runner.Run(
		ctx,
		"get",
		"services,endpointslices",
		"--namespace",
		world.Namespace,
		"--output",
		"json",
	)
	if err != nil {
		return 0, 0, fmt.Errorf(
			"query Kubernetes service routes: %w",
			err,
		)
	}

	var list routeListProjection

	decoder := json.NewDecoder(
		bytes.NewReader(
			result.Stdout,
		),
	)

	if err := decoder.Decode(
		&list,
	); err != nil {
		return 0, 0, fmt.Errorf(
			"decode Kubernetes service route projection: %w",
			err,
		)
	}

	if decoder.More() {
		return 0, 0, fmt.Errorf(
			"Kubernetes service route projection contains trailing JSON",
		)
	}

	routes := make(map[string]struct{})
	readyEndpoints := make(map[string]int)

	for _, item := range list.Items {
		switch item.Kind {
		case "Service":
			if item.Metadata.Name == "" {
				return 0, 0, fmt.Errorf(
					"Kubernetes route projection contains unnamed Service",
				)
			}

			if item.Spec.Type != "ExternalName" &&
				len(item.Spec.Selector) > 0 {
				routes[item.Metadata.Name] = struct{}{}
			}

		case "EndpointSlice":
			service := item.Metadata.Labels["kubernetes.io/service-name"]

			for _, endpoint := range item.Endpoints {
				ready := endpoint.Conditions.Ready != nil &&
					*endpoint.Conditions.Ready

				terminating := endpoint.Conditions.Terminating != nil &&
					*endpoint.Conditions.Terminating

				if service != "" && ready && !terminating {
					readyEndpoints[service]++
				}
			}

		default:
			return 0, 0, fmt.Errorf(
				"Kubernetes route projection contains unexpected kind %q",
				item.Kind,
			)
		}
	}

	for _, name := range world.ExpectedWorkloads {
		if worldServicePattern.MatchString(name) {
			routes[name] = struct{}{}
		}
	}

	routable := 0

	for name := range routes {
		if readyEndpoints[name] > 0 {
			routable++
		}
	}

	return len(routes), routable, nil
}

func deploymentHasReplicaFailure(
	deployment deploymentProjection,
) bool {
	for _, condition := range deployment.Status.Conditions {
		if condition.Type == "ReplicaFailure" &&
			condition.Status == "True" {
			return true
		}
	}

	return false
}

func deploymentFullyReady(
	deployment deploymentProjection,
) bool {
	desired := int32(1)

	if deployment.Spec.Replicas != nil {
		desired = *deployment.Spec.Replicas
	}

	if desired <= 0 {
		return false
	}

	if deployment.Metadata.Generation <= 0 {
		return false
	}

	if deployment.Status.ObservedGeneration <
		deployment.Metadata.Generation {
		return false
	}

	if deployment.Status.ReadyReplicas != desired {
		return false
	}

	if deployment.Status.UpdatedReplicas != desired {
		return false
	}

	if deployment.Status.AvailableReplicas != desired {
		return false
	}

	return true
}

// portForwardStarter starts one loopback port-forward and hands its
// lifetime to the caller: the returned release stops the forward and waits
// for the kubectl process to exit. Every successful Start must be released by
// its caller, and release is safe to call more than once. A forward never
// outlives the operation that needed it, whatever context it was started
// under.
type portForwardStarter interface {
	Start(
		ctx context.Context,
		namespace string,
		service string,
		remotePort int,
	) (string, func(), error)
}

type kubectlServiceURLResolver struct {
	starter portForwardStarter
}

func (r kubectlServiceURLResolver) Resolve(
	ctx context.Context,
	namespace string,
	entryService string,
) (string, func(), error) {
	if ctx == nil {
		return "", nil, fmt.Errorf(
			"service URL resolution context is required",
		)
	}

	if r.starter == nil {
		return "", nil, fmt.Errorf(
			"port-forward starter is required",
		)
	}

	baseURL, release, err := r.starter.Start(
		ctx,
		namespace,
		entryService,
		8080,
	)
	if err != nil {
		return "", nil, fmt.Errorf(
			"start semantic entry-service port-forward: %w",
			err,
		)
	}

	return baseURL, release, nil
}

type kubectlPortForwardStarter struct {
	// resource is used only by the private Gate-A exact-pod probe seam.
	resource       string
	binary         string
	contextName    string
	startupTimeout time.Duration
}

func (s kubectlPortForwardStarter) Start(
	ctx context.Context,
	namespace string,
	service string,
	remotePort int,
) (string, func(), error) {
	if ctx == nil {
		return "", nil, fmt.Errorf(
			"port-forward context is required",
		)
	}

	if err := ctx.Err(); err != nil {
		return "", nil, fmt.Errorf(
			"port-forward canceled before start: %w",
			err,
		)
	}

	if namespace == "" {
		return "", nil, fmt.Errorf(
			"port-forward namespace is required",
		)
	}

	if service == "" {
		return "", nil, fmt.Errorf(
			"port-forward service is required",
		)
	}

	if remotePort <= 0 ||
		remotePort > 65535 {
		return "", nil, fmt.Errorf(
			"invalid remote port %d",
			remotePort,
		)
	}

	binary := s.binary
	if binary == "" {
		binary = "kubectl"
	}

	startupTimeout := s.startupTimeout
	if startupTimeout <= 0 {
		startupTimeout = 10 * time.Second
	}

	// An empty local-port component asks kubectl to allocate an ephemeral
	// local port. The listener is explicitly restricted to loopback.
	commandArgs, err :=
		buildKubectlPortForwardArgs(
			s.contextName,
			namespace,
			service,
			remotePort,
		)
	if err != nil {
		return "", nil, err
	}
	if s.resource != "" {
		for i, arg := range commandArgs {
			if arg == "service/"+service {
				commandArgs[i] = s.resource
			}
		}
	}

	// The forward runs under its own context, derived from the caller's so
	// that cancellation still stops it, but owned by the returned release:
	// the caller's context may live far longer than the one operation the
	// forward serves (a whole deploy or episode), and a kubectl process must
	// never be left running past that operation.
	forwardCtx, cancelForward := context.WithCancel(ctx)

	command := exec.CommandContext(
		forwardCtx,
		binary,
		commandArgs...,
	)

	reader, writer := io.Pipe()

	command.Stdout = writer
	command.Stderr = writer

	if err := command.Start(); err != nil {
		cancelForward()
		_ = writer.Close()
		_ = reader.Close()

		return "", nil, fmt.Errorf(
			"start kubectl port-forward: %w",
			err,
		)
	}

	// exited is closed once the kubectl process has been reaped.
	exited := make(chan struct{})
	// ready is closed once Start has returned, after which output lines are
	// drained rather than queued, so a chatty forward can never block on a
	// full pipe while it is in use.
	ready := make(chan struct{})

	var releaseOnce sync.Once
	release := func() {
		releaseOnce.Do(func() {
			cancelForward()
			<-exited
		})
	}

	lines := make(
		chan string,
		16,
	)

	scanDone := make(
		chan error,
		1,
	)

	waitDone := make(
		chan error,
		1,
	)

	go func() {
		scanner := bufio.NewScanner(
			reader,
		)

		for scanner.Scan() {
			line := scanner.Text()

			select {
			case lines <- line:

			case <-ready:

			case <-forwardCtx.Done():
			}
		}

		scanDone <- scanner.Err()
	}()

	go func() {
		err := command.Wait()

		_ = writer.CloseWithError(
			err,
		)

		waitDone <- err
		close(exited)
	}()

	startupTimer := time.NewTimer(
		startupTimeout,
	)
	defer startupTimer.Stop()

	// Because --address is fixed to 127.0.0.1, only accept the matching
	// kubectl readiness line and the requested remote port.
	forwardPattern := regexp.MustCompile(
		`^Forwarding from 127\.0\.0\.1:([0-9]+) -> ` +
			regexp.QuoteMeta(
				strconv.Itoa(
					remotePort,
				),
			) +
			`$`,
	)

	// fail stops the forward before any error is returned, so a forward
	// that never became ready is never left behind either.
	fail := func(err error) (string, func(), error) {
		release()

		return "", nil, err
	}

	for {
		select {
		case <-ctx.Done():
			return fail(fmt.Errorf(
				"kubectl port-forward canceled before readiness: %w",
				ctx.Err(),
			))

		case <-startupTimer.C:
			return fail(fmt.Errorf(
				"kubectl port-forward did not become ready within %s",
				startupTimeout,
			))

		case err := <-waitDone:
			// Wait has returned; exited is closed right after.
			if err == nil {
				return fail(fmt.Errorf(
					"kubectl port-forward exited before becoming ready",
				))
			}

			return fail(fmt.Errorf(
				"kubectl port-forward exited before becoming ready: %w",
				err,
			))

		case err := <-scanDone:
			if err != nil &&
				!errors.Is(
					err,
					io.ErrClosedPipe,
				) {
				return fail(fmt.Errorf(
					"read kubectl port-forward startup output: %w",
					err,
				))
			}

			return fail(fmt.Errorf(
				"kubectl port-forward closed before becoming ready",
			))

		case line := <-lines:
			matches := forwardPattern.FindStringSubmatch(
				strings.TrimSpace(
					line,
				),
			)

			if len(matches) != 2 {
				continue
			}

			localPort, err := strconv.Atoi(
				matches[1],
			)
			if err != nil ||
				localPort <= 0 ||
				localPort > 65535 {
				continue
			}

			close(ready)

			return fmt.Sprintf(
				"http://127.0.0.1:%d",
				localPort,
			), release, nil
		}
	}
}

type kubectlClusterCapacityVerifier struct {
	runner kubectlRunner
}

type nodeListProjection struct {
	Items []nodeProjection `json:"items"`
}

type nodeProjection struct {
	Metadata nodeMetadataProjection `json:"metadata"`
	Spec     nodeSpecProjection     `json:"spec"`
	Status   nodeStatusProjection   `json:"status"`
}

type nodeMetadataProjection struct {
	Name string `json:"name"`
}

type nodeSpecProjection struct {
	Unschedulable bool                  `json:"unschedulable"`
	Taints        []nodeTaintProjection `json:"taints"`
}

type nodeTaintProjection struct {
	Effect string `json:"effect"`
}

type nodeStatusProjection struct {
	Allocatable nodeAllocatableProjection `json:"allocatable"`
}

type nodeAllocatableProjection struct {
	CPU    string `json:"cpu"`
	Memory string `json:"memory"`
	Pods   string `json:"pods"`
}

type observedClusterCapacity struct {
	CPUMilli  int64
	MemoryKiB int64
	Pods      int64
}

func (v kubectlClusterCapacityVerifier) Verify(
	ctx context.Context,
	capacity materialize.ClusterCapacitySpec,
) error {
	if ctx == nil {
		return fmt.Errorf(
			"cluster capacity context is required",
		)
	}

	if v.runner == nil {
		return fmt.Errorf(
			"kubectl runner is required for cluster capacity verification",
		)
	}

	if err := capacity.Validate(); err != nil {
		return fmt.Errorf(
			"validate declared cluster capacity: %w",
			err,
		)
	}

	result, err := v.runner.Run(
		ctx,
		"get",
		"nodes",
		"--output",
		"json",
	)
	if err != nil {
		return fmt.Errorf(
			"query Kubernetes node capacity: %w",
			err,
		)
	}

	var list nodeListProjection

	decoder := json.NewDecoder(
		bytes.NewReader(result.Stdout),
	)

	if err := decoder.Decode(&list); err != nil {
		return fmt.Errorf(
			"decode Kubernetes node capacity projection: %w",
			err,
		)
	}

	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		if err == nil {
			return fmt.Errorf(
				"Kubernetes node capacity projection contains trailing JSON",
			)
		}

		return fmt.Errorf(
			"decode trailing Kubernetes node capacity projection: %w",
			err,
		)
	}

	observed := observedClusterCapacity{}
	seenNames := make(
		map[string]struct{},
		len(list.Items),
	)

	for _, node := range list.Items {
		if node.Metadata.Name == "" {
			return fmt.Errorf(
				"Kubernetes node capacity projection contains unnamed node",
			)
		}

		if _, duplicate := seenNames[node.Metadata.Name]; duplicate {
			return fmt.Errorf(
				"Kubernetes node capacity projection contains duplicate node %q",
				node.Metadata.Name,
			)
		}

		seenNames[node.Metadata.Name] = struct{}{}

		if !nodeEligibleForArenaCapacity(node.Spec) {
			continue
		}

		cpuMilli, err := parseKubernetesCPUMilli(
			node.Status.Allocatable.CPU,
		)
		if err != nil {
			return fmt.Errorf(
				"parse node %q allocatable cpu: %w",
				node.Metadata.Name,
				err,
			)
		}

		memoryKiB, err := parseKubernetesMemoryKiB(
			node.Status.Allocatable.Memory,
		)
		if err != nil {
			return fmt.Errorf(
				"parse node %q allocatable memory: %w",
				node.Metadata.Name,
				err,
			)
		}

		pods, err := parseKubernetesPodQuantity(
			node.Status.Allocatable.Pods,
		)
		if err != nil {
			return fmt.Errorf(
				"parse node %q allocatable pods: %w",
				node.Metadata.Name,
				err,
			)
		}

		if err := addObservedCapacity(
			&observed.CPUMilli,
			cpuMilli,
			"cpu_milli",
		); err != nil {
			return err
		}

		if err := addObservedCapacity(
			&observed.MemoryKiB,
			memoryKiB,
			"memory_kib",
		); err != nil {
			return err
		}

		if err := addObservedCapacity(
			&observed.Pods,
			pods,
			"pods",
		); err != nil {
			return err
		}
	}

	requiredCPU := int64(
		capacity.CPUMilli,
	)

	if int64(capacity.MemoryMiB) >
		math.MaxInt64/1024 {
		return fmt.Errorf(
			"declared cluster memory capacity overflows KiB conversion",
		)
	}

	requiredMemoryKiB :=
		int64(capacity.MemoryMiB) * 1024

	requiredPods := int64(
		capacity.Pods,
	)

	reasons := make(
		[]string,
		0,
		3,
	)

	if observed.CPUMilli < requiredCPU {
		reasons = append(
			reasons,
			fmt.Sprintf(
				"cpu_milli observed=%d declared=%d",
				observed.CPUMilli,
				requiredCPU,
			),
		)
	}

	if observed.MemoryKiB < requiredMemoryKiB {
		reasons = append(
			reasons,
			fmt.Sprintf(
				"memory_mib observed_floor=%d declared=%d",
				observed.MemoryKiB/1024,
				capacity.MemoryMiB,
			),
		)
	}

	if observed.Pods < requiredPods {
		reasons = append(
			reasons,
			fmt.Sprintf(
				"pods observed=%d declared=%d",
				observed.Pods,
				requiredPods,
			),
		)
	}

	if len(reasons) != 0 {
		return fmt.Errorf(
			"real cluster capacity insufficient: %s",
			strings.Join(
				reasons,
				"; ",
			),
		)
	}

	return nil
}

func nodeEligibleForArenaCapacity(
	spec nodeSpecProjection,
) bool {
	if spec.Unschedulable {
		return false
	}

	for _, taint := range spec.Taints {
		switch taint.Effect {
		case "NoSchedule", "NoExecute":
			return false
		}
	}

	return true
}

func parseKubernetesCPUMilli(
	value string,
) (int64, error) {
	if value == "" {
		return 0, fmt.Errorf(
			"CPU quantity is empty",
		)
	}

	if strings.HasSuffix(
		value,
		"m",
	) {
		numeric := strings.TrimSuffix(
			value,
			"m",
		)

		milli, err := strconv.ParseInt(
			numeric,
			10,
			64,
		)
		if err != nil || milli < 0 {
			return 0, fmt.Errorf(
				"invalid CPU quantity %q",
				value,
			)
		}

		return milli, nil
	}

	cores, err := strconv.ParseInt(
		value,
		10,
		64,
	)
	if err != nil || cores < 0 {
		return 0, fmt.Errorf(
			"invalid CPU quantity %q",
			value,
		)
	}

	if cores > math.MaxInt64/1000 {
		return 0, fmt.Errorf(
			"CPU quantity %q overflows millicores",
			value,
		)
	}

	return cores * 1000, nil
}

func parseKubernetesMemoryKiB(
	value string,
) (int64, error) {
	if value == "" {
		return 0, fmt.Errorf(
			"memory quantity is empty",
		)
	}

	units := []struct {
		suffix     string
		multiplier int64
	}{
		{
			suffix:     "Ki",
			multiplier: 1,
		},
		{
			suffix:     "Mi",
			multiplier: 1024,
		},
		{
			suffix:     "Gi",
			multiplier: 1024 * 1024,
		},
		{
			suffix:     "Ti",
			multiplier: 1024 * 1024 * 1024,
		},
	}

	for _, unit := range units {
		if !strings.HasSuffix(
			value,
			unit.suffix,
		) {
			continue
		}

		numeric := strings.TrimSuffix(
			value,
			unit.suffix,
		)

		amount, err := strconv.ParseInt(
			numeric,
			10,
			64,
		)
		if err != nil || amount < 0 {
			return 0, fmt.Errorf(
				"invalid memory quantity %q",
				value,
			)
		}

		if amount >
			math.MaxInt64/unit.multiplier {
			return 0, fmt.Errorf(
				"memory quantity %q overflows KiB",
				value,
			)
		}

		return amount *
			unit.multiplier, nil
	}

	return 0, fmt.Errorf(
		"unsupported memory quantity %q",
		value,
	)
}

func parseKubernetesPodQuantity(
	value string,
) (int64, error) {
	if value == "" {
		return 0, fmt.Errorf(
			"pod quantity is empty",
		)
	}

	pods, err := strconv.ParseInt(
		value,
		10,
		64,
	)
	if err != nil || pods < 0 {
		return 0, fmt.Errorf(
			"invalid pod quantity %q",
			value,
		)
	}

	return pods, nil
}

func addObservedCapacity(
	total *int64,
	value int64,
	field string,
) error {
	if total == nil {
		return fmt.Errorf(
			"cluster capacity accumulator for %s is required",
			field,
		)
	}

	if value < 0 ||
		*total > math.MaxInt64-value {
		return fmt.Errorf(
			"observed cluster %s capacity overflow",
			field,
		)
	}

	*total += value

	return nil
}
