// Package kubectl is the shared, importable kubectl execution adapter for
// fault actuation. It carries the same execution mechanism the repository
// already uses (the kubectl binary with an explicit context, stderr never
// surfaced in errors) behind a small typed surface, so actuator logic never
// builds raw kubectl argument lists.
//
// There is no client-go and no second Kubernetes auth stack: credentials are
// whatever the operator's kubectl context already provides.
package kubectl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Result is the raw output of one kubectl invocation.
type Result struct {
	Stdout []byte
	Stderr []byte
}

// Runner executes kubectl with the given arguments.
type Runner interface {
	Run(ctx context.Context, args ...string) (Result, error)
}

// Options select the kubectl binary and context for one invocation.
type Options struct {
	Binary                 string
	ContextName            string
	RequireExplicitContext bool
}

// PreflightError is returned when an invocation is refused before any
// process starts. Its text is exactly what callers have always seen.
type PreflightError struct{ msg string }

func (e *PreflightError) Error() string { return e.msg }

// Invoke is the single shared kubectl execution primitive: an optional
// explicit --context placed first, a hard refusal when an explicit context is
// required but absent, and stdout/stderr captured. It returns the raw process
// error unwrapped; callers apply their own error policy. Stderr is never put
// in an error here.
func Invoke(ctx context.Context, o Options, args ...string) (Result, error) {
	return invoke(ctx, o, nil, false, args)
}

// InvokeWithStdin is Invoke with the given bytes on standard input.
func InvokeWithStdin(ctx context.Context, o Options, stdin []byte, args ...string) (Result, error) {
	return invoke(ctx, o, stdin, true, args)
}

func invoke(ctx context.Context, o Options, stdin []byte, hasStdin bool, args []string) (Result, error) {
	if ctx == nil {
		return Result{}, &PreflightError{"kubectl context is required"}
	}

	binary := o.Binary
	if binary == "" {
		binary = "kubectl"
	}

	commandArgs := append([]string(nil), args...)
	if o.ContextName != "" {
		commandArgs = append([]string{"--context", o.ContextName}, commandArgs...)
	} else if o.RequireExplicitContext {
		return Result{}, &PreflightError{"explicit kubectl context is required"}
	}

	command := exec.CommandContext(ctx, binary, commandArgs...)
	if hasStdin {
		command.Stdin = bytes.NewReader(stdin)
	}

	var stdout, stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr

	err := command.Run()

	return Result{Stdout: append([]byte(nil), stdout.Bytes()...), Stderr: append([]byte(nil), stderr.Bytes()...)}, err
}

// ExecRunner is the Runner over Invoke, with the error policy of the
// arena-ctl read runner: cancellation is reported as such, and no stderr
// crosses into an error.
type ExecRunner struct {
	Binary                 string
	ContextName            string
	RequireExplicitContext bool
}

func (r ExecRunner) options() Options {
	return Options{Binary: r.Binary, ContextName: r.ContextName, RequireExplicitContext: r.RequireExplicitContext}
}

func (r ExecRunner) Run(ctx context.Context, args ...string) (Result, error) {
	res, err := Invoke(ctx, r.options(), args...)

	var pre *PreflightError
	switch {
	case err == nil:
		return res, nil
	case errors.As(err, &pre):
		return res, err
	}

	if ctxErr := ctx.Err(); ctxErr != nil {
		return res, fmt.Errorf("kubectl command canceled: %w", ctxErr)
	}

	// Never include stderr: Kubernetes diagnostics may carry data that
	// must not cross boundaries.
	return res, fmt.Errorf("kubectl command failed: %w", err)
}

var (
	namePattern  = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]{0,251}[a-z0-9])?$`)
	imagePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/:@+-]{0,299}$`)
	annoKeyRe    = regexp.MustCompile(`^[a-z0-9]([a-z0-9./-]{0,251}[a-z0-9])?$`)
)

// ErrInvalidArgument is returned for any name, image or key that is not a
// plain Kubernetes-safe token.
var ErrInvalidArgument = errors.New("kubectl adapter: invalid argument")

func bad(what string) error { return fmt.Errorf("%w: %s", ErrInvalidArgument, what) }

// Pod is the minimal pod projection actuators need.
type Pod struct {
	Name        string
	UID         string
	Phase       string
	Ready       bool
	Terminating bool
	// Images maps each container to the image its pod spec runs, so the
	// serving set can be checked by revision, not only by readiness.
	Images map[string]string
	// ReadyAt is when the pod's Ready condition last became true, zero when
	// it is not Ready or the cluster reported no transition time. It is how
	// a fault's real end can be dated after the fact: a pod that replaced a
	// crashed one became the workload's capacity at that instant, not when
	// something later got around to looking (DB5-008).
	ReadyAt time.Time
	// ImageIDs maps each container to the image identity the kubelet
	// reports it is actually running (status.containerStatuses[].imageID),
	// empty until the container has been created. It is how a pinned image
	// digest is verified on the running workload, not only on the template
	// (DEF-010).
	ImageIDs map[string]string
}

// AllowedEnv is the complete list of environment variables this adapter will
// ever read or write on a workload. There is deliberately no arbitrary env
// injection.
var AllowedEnv = []string{"ARENA_RUNTIME_CONTROL"}

func envAllowed(name string) bool {
	for _, n := range AllowedEnv {
		if n == name {
			return true
		}
	}

	return false
}

// Deployment is the minimal deployment projection actuators need.
type Deployment struct {
	Selector    string // label selector, "k=v,k2=v2"
	Images      map[string]string
	Annotations map[string]string
	// TemplateAnnotations are the pod template's annotations (a change to
	// them is a template change: the controller rolls the pods).
	TemplateAnnotations map[string]string
	// Env holds, per container, only the AllowedEnv variables that carry a
	// literal value. Every other variable (and every secret reference) is
	// dropped at parse time.
	Env map[string]map[string]string
	// Identity and ownership facts (DEF-010): the object UID, its labels,
	// whether it is being deleted, and the desired replica count (1 when
	// the spec leaves it to the API default).
	UID      string
	Labels   map[string]string
	Deleting bool
	Replicas int
}

// Namespace is the minimal namespace projection: identity and ownership.
type Namespace struct {
	Name     string
	UID      string
	Labels   map[string]string
	Deleting bool
}

// GetNamespace reads one namespace's identity and labels. found=false when
// it does not exist.
func (a *Adapter) GetNamespace(ctx context.Context, name string) (Namespace, bool, error) {
	if err := checkName("namespace", name); err != nil {
		return Namespace{}, false, err
	}

	res, err := a.runner.Run(ctx, "get", "namespace", name, "--ignore-not-found", "-o", "json")
	if err != nil {
		return Namespace{}, false, err
	}
	if len(bytes.TrimSpace(res.Stdout)) == 0 {
		return Namespace{}, false, nil
	}

	var n struct {
		Metadata struct {
			Name              string            `json:"name"`
			UID               string            `json:"uid"`
			Labels            map[string]string `json:"labels"`
			DeletionTimestamp string            `json:"deletionTimestamp"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal(res.Stdout, &n); err != nil {
		return Namespace{}, false, fmt.Errorf("decode namespace: %w", err)
	}

	return Namespace{Name: n.Metadata.Name, UID: n.Metadata.UID, Labels: n.Metadata.Labels, Deleting: n.Metadata.DeletionTimestamp != ""}, true, nil
}

// Adapter is the typed kubectl surface.
type Adapter struct{ runner Runner }

func New(r Runner) (*Adapter, error) {
	if r == nil {
		return nil, fmt.Errorf("kubectl runner is required")
	}

	return &Adapter{runner: r}, nil
}

func checkName(kind, v string) error {
	if !namePattern.MatchString(v) {
		return bad(kind)
	}

	return nil
}

type podJSON struct {
	Metadata struct {
		Name              string `json:"name"`
		UID               string `json:"uid"`
		DeletionTimestamp string `json:"deletionTimestamp"`
	} `json:"metadata"`
	Spec struct {
		Containers []struct {
			Name  string `json:"name"`
			Image string `json:"image"`
		} `json:"containers"`
	} `json:"spec"`
	Status struct {
		Phase             string `json:"phase"`
		ContainerStatuses []struct {
			Name    string `json:"name"`
			ImageID string `json:"imageID"`
		} `json:"containerStatuses"`
		Conditions []struct {
			Type               string `json:"type"`
			Status             string `json:"status"`
			LastTransitionTime string `json:"lastTransitionTime"`
		} `json:"conditions"`
	} `json:"status"`
}

func (p podJSON) pod() Pod {
	out := Pod{Name: p.Metadata.Name, UID: p.Metadata.UID, Phase: p.Status.Phase, Terminating: p.Metadata.DeletionTimestamp != "", Images: map[string]string{}}
	for _, c := range p.Spec.Containers {
		out.Images[c.Name] = c.Image
	}
	for _, c := range p.Status.ContainerStatuses {
		if c.ImageID != "" {
			if out.ImageIDs == nil {
				out.ImageIDs = map[string]string{}
			}
			out.ImageIDs[c.Name] = c.ImageID
		}
	}
	for _, c := range p.Status.Conditions {
		if c.Type == "Ready" && c.Status == "True" {
			out.Ready = true
			if at, err := time.Parse(time.RFC3339, c.LastTransitionTime); err == nil {
				out.ReadyAt = at.UTC()
			}
		}
	}

	return out
}

// GetPod reads one exact pod. found=false when it does not exist.
func (a *Adapter) GetPod(ctx context.Context, ns, name string) (Pod, bool, error) {
	if err := errors.Join(checkName("namespace", ns), checkName("pod", name)); err != nil {
		return Pod{}, false, err
	}

	res, err := a.runner.Run(ctx, "get", "pod", name, "-n", ns, "--ignore-not-found", "-o", "json")
	if err != nil {
		return Pod{}, false, err
	}
	if len(bytes.TrimSpace(res.Stdout)) == 0 {
		return Pod{}, false, nil
	}

	var p podJSON
	if err := json.Unmarshal(res.Stdout, &p); err != nil {
		return Pod{}, false, fmt.Errorf("decode pod: %w", err)
	}

	return p.pod(), true, nil
}

// ListPods lists pods by label selector, sorted by name.
func (a *Adapter) ListPods(ctx context.Context, ns, selector string) ([]Pod, error) {
	if err := checkName("namespace", ns); err != nil {
		return nil, err
	}
	if !regexp.MustCompile(`^[A-Za-z0-9._/=,-]{1,500}$`).MatchString(selector) {
		return nil, bad("selector")
	}

	res, err := a.runner.Run(ctx, "get", "pods", "-n", ns, "-l", selector, "-o", "json")
	if err != nil {
		return nil, err
	}

	var list struct {
		Items []podJSON `json:"items"`
	}
	if err := json.Unmarshal(res.Stdout, &list); err != nil {
		return nil, fmt.Errorf("decode pod list: %w", err)
	}

	pods := make([]Pod, 0, len(list.Items))
	for _, it := range list.Items {
		pods = append(pods, it.pod())
	}
	sort.Slice(pods, func(i, j int) bool { return pods[i].Name < pods[j].Name })

	return pods, nil
}

// DeletePod deletes exactly one named pod without waiting for termination.
func (a *Adapter) DeletePod(ctx context.Context, ns, name string) error {
	if err := errors.Join(checkName("namespace", ns), checkName("pod", name)); err != nil {
		return err
	}

	_, err := a.runner.Run(ctx, "delete", "pod", name, "-n", ns, "--wait=false")

	return err
}

// GetDeployment reads the selector, container images and annotations.
func (a *Adapter) GetDeployment(ctx context.Context, ns, name string) (Deployment, error) {
	if err := errors.Join(checkName("namespace", ns), checkName("deployment", name)); err != nil {
		return Deployment{}, err
	}

	res, err := a.runner.Run(ctx, "get", "deployment", name, "-n", ns, "-o", "json")
	if err != nil {
		return Deployment{}, err
	}

	var d struct {
		Metadata struct {
			UID               string            `json:"uid"`
			Labels            map[string]string `json:"labels"`
			DeletionTimestamp string            `json:"deletionTimestamp"`
			Annotations       map[string]string `json:"annotations"`
		} `json:"metadata"`
		Spec struct {
			Replicas *int `json:"replicas"`
			Selector struct {
				MatchLabels map[string]string `json:"matchLabels"`
			} `json:"selector"`
			Template struct {
				Metadata struct {
					Annotations map[string]string `json:"annotations"`
				} `json:"metadata"`
				Spec struct {
					Containers []struct {
						Name  string `json:"name"`
						Image string `json:"image"`
						Env   []struct {
							Name  string `json:"name"`
							Value string `json:"value"`
						} `json:"env"`
					} `json:"containers"`
				} `json:"spec"`
			} `json:"template"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(res.Stdout, &d); err != nil {
		return Deployment{}, fmt.Errorf("decode deployment: %w", err)
	}

	out := Deployment{Images: map[string]string{}, Annotations: d.Metadata.Annotations, Env: map[string]map[string]string{},
		UID: d.Metadata.UID, Labels: d.Metadata.Labels, Deleting: d.Metadata.DeletionTimestamp != "", Replicas: 1}
	if d.Spec.Replicas != nil {
		out.Replicas = *d.Spec.Replicas
	}
	if out.Annotations == nil {
		out.Annotations = map[string]string{}
	}
	out.TemplateAnnotations = map[string]string{}
	for k, v := range d.Spec.Template.Metadata.Annotations {
		out.TemplateAnnotations[k] = v
	}
	pairs := make([]string, 0, len(d.Spec.Selector.MatchLabels))
	for k, v := range d.Spec.Selector.MatchLabels {
		pairs = append(pairs, k+"="+v)
	}
	sort.Strings(pairs)
	out.Selector = strings.Join(pairs, ",")
	for _, c := range d.Spec.Template.Spec.Containers {
		out.Images[c.Name] = c.Image
		for _, e := range c.Env {
			if envAllowed(e.Name) {
				if out.Env[c.Name] == nil {
					out.Env[c.Name] = map[string]string{}
				}
				out.Env[c.Name][e.Name] = e.Value
			}
		}
	}

	return out, nil
}

// SetImage sets exactly one container's image on one deployment.
func (a *Adapter) SetImage(ctx context.Context, ns, deployment, container, image string) error {
	if err := errors.Join(checkName("namespace", ns), checkName("deployment", deployment), checkName("container", container)); err != nil {
		return err
	}
	if !imagePattern.MatchString(image) {
		return bad("image")
	}

	_, err := a.runner.Run(ctx, "set", "image", "deployment/"+deployment, container+"="+image, "-n", ns)

	return err
}

// Annotate writes one annotation on one deployment.
func (a *Adapter) Annotate(ctx context.Context, ns, deployment, key, value string) error {
	if err := errors.Join(checkName("namespace", ns), checkName("deployment", deployment)); err != nil {
		return err
	}
	if !annoKeyRe.MatchString(key) || strings.ContainsAny(value, "\x00\n\r") || len(value) > 2048 {
		return bad("annotation")
	}

	_, err := a.runner.Run(ctx, "annotate", "deployment/"+deployment, key+"="+value, "--overwrite", "-n", ns)

	return err
}

// PatchTemplateAnnotation sets one annotation on a deployment's POD TEMPLATE
// (a strategic merge of exactly that key): a template change, so the
// Deployment controller rolls the pods under the deployment's own strategy.
// Nothing else in the template changes.
func (a *Adapter) PatchTemplateAnnotation(ctx context.Context, ns, deployment, key, value string) error {
	if err := errors.Join(checkName("namespace", ns), checkName("deployment", deployment)); err != nil {
		return err
	}
	if !annoKeyRe.MatchString(key) || strings.ContainsAny(value, "\x00\n\r") || len(value) > 256 {
		return bad("annotation")
	}
	patch, err := json.Marshal(map[string]any{"spec": map[string]any{"template": map[string]any{
		"metadata": map[string]any{"annotations": map[string]string{key: value}}}}})
	if err != nil {
		return bad("annotation")
	}

	_, err = a.runner.Run(ctx, "patch", "deployment/"+deployment, "-n", ns, "--type=strategic", "-p", string(patch))

	return err
}

// Scale sets one deployment's desired replica count (bounded to 0..10).
func (a *Adapter) Scale(ctx context.Context, ns, deployment string, replicas int) error {
	if err := errors.Join(checkName("namespace", ns), checkName("deployment", deployment)); err != nil {
		return err
	}
	if replicas < 0 || replicas > 10 {
		return bad("replicas")
	}

	_, err := a.runner.Run(ctx, "scale", "deployment/"+deployment, fmt.Sprintf("--replicas=%d", replicas), "-n", ns)

	return err
}

// ExecIn runs one argv (no shell) inside a container and returns stdout.
func (a *Adapter) ExecIn(ctx context.Context, ns, pod, container string, argv ...string) ([]byte, error) {
	if err := errors.Join(checkName("namespace", ns), checkName("pod", pod), checkName("container", container)); err != nil {
		return nil, err
	}
	if len(argv) == 0 {
		return nil, bad("empty command")
	}
	for _, s := range argv {
		// No shell is involved; arguments are still bounded and free of
		// control characters.
		if len(s) == 0 || len(s) > 4096 || strings.ContainsAny(s, "\x00\n\r") {
			return nil, bad("command argument")
		}
	}

	args := append([]string{"exec", "-n", ns, pod, "-c", container, "--"}, argv...)
	res, err := a.runner.Run(ctx, args...)

	return res.Stdout, err
}

var envValueRe = regexp.MustCompile(`^[a-z0-9._-]{1,63}$`)

// SetEnv sets one allowlisted environment variable on one container.
func (a *Adapter) SetEnv(ctx context.Context, ns, deployment, container, name, value string) error {
	if err := errors.Join(checkName("namespace", ns), checkName("deployment", deployment), checkName("container", container)); err != nil {
		return err
	}
	if !envAllowed(name) || !envValueRe.MatchString(value) {
		return bad("env")
	}

	_, err := a.runner.Run(ctx, "set", "env", "deployment/"+deployment, "-c", container, name+"="+value, "-n", ns)

	return err
}

// UnsetEnv removes one allowlisted environment variable from one container.
func (a *Adapter) UnsetEnv(ctx context.Context, ns, deployment, container, name string) error {
	if err := errors.Join(checkName("namespace", ns), checkName("deployment", deployment), checkName("container", container)); err != nil {
		return err
	}
	if !envAllowed(name) {
		return bad("env")
	}

	_, err := a.runner.Run(ctx, "set", "env", "deployment/"+deployment, "-c", container, name+"-", "-n", ns)

	return err
}

// RemoveAnnotation deletes one annotation from one deployment.
func (a *Adapter) RemoveAnnotation(ctx context.Context, ns, deployment, key string) error {
	if err := errors.Join(checkName("namespace", ns), checkName("deployment", deployment)); err != nil {
		return err
	}
	if !annoKeyRe.MatchString(key) {
		return bad("annotation")
	}

	_, err := a.runner.Run(ctx, "annotate", "deployment/"+deployment, key+"-", "-n", ns)

	return err
}

// RolloutStatus waits, within timeoutSec, for a deployment rollout to finish.
func (a *Adapter) RolloutStatus(ctx context.Context, ns, deployment string, timeoutSec int) error {
	if err := errors.Join(checkName("namespace", ns), checkName("deployment", deployment)); err != nil {
		return err
	}
	if timeoutSec < 1 || timeoutSec > 1800 {
		return bad("timeout")
	}

	_, err := a.runner.Run(ctx, "rollout", "status", "deployment/"+deployment, "-n", ns, fmt.Sprintf("--timeout=%ds", timeoutSec))

	return err
}
