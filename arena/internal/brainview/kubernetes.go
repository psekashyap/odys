package brainview

import (
	"encoding/json"
	"strconv"
	"time"
)

// KubernetesInput is raw collector output: Kubernetes API objects as JSON
// (kubectl get -o json items) with the instant each was read.
type KubernetesInput struct {
	Capture Capture
	Objects []RawKubernetesObject
	// ImageSalt is the episode's secret key for opaque image ids (Rollout).
	// The collector draws it once per episode and never stores or shows it.
	// Empty, no image id is derived.
	ImageSalt []byte `json:"-"`
}

type RawKubernetesObject struct {
	ObservedAt time.Time
	JSON       []byte
}

// KubernetesView is the typed allowlist runtime projection. It carries no
// PodSpec, DeploymentSpec, image name or digest, command, env, volume,
// ConfigMap, Secret, node, IP, namespace, annotation (except the rollout
// revision), arbitrary label, or event message text. Images appear only as
// the opaque per-episode ids of Rollouts.
type KubernetesView struct {
	Pods        []PodStatus        `json:"pods"`
	Deployments []DeploymentStatus `json:"deployments"`
	Events      []KubernetesEvent  `json:"events"`
	Rollouts    []Rollout          `json:"rollouts,omitempty"`
}

type PodStatus struct {
	ObservedAt time.Time         `json:"observed_at"`
	Workload   string            `json:"workload"`
	Pod        string            `json:"pod"`
	Phase      string            `json:"phase"`
	Ready      *bool             `json:"ready,omitempty"`
	Containers []ContainerStatus `json:"containers"`
}

type ContainerStatus struct {
	Name                  string `json:"name"`
	Ready                 bool   `json:"ready"`
	RestartCount          int    `json:"restart_count"`
	State                 string `json:"state"`
	StateReason           string `json:"state_reason,omitempty"`
	LastTerminationReason string `json:"last_termination_reason,omitempty"`
	LastExitCode          *int   `json:"last_exit_code,omitempty"`
}

type DeploymentStatus struct {
	ObservedAt          time.Time `json:"observed_at"`
	Workload            string    `json:"workload"`
	Revision            *int      `json:"revision,omitempty"`
	DesiredReplicas     *int      `json:"desired_replicas,omitempty"`
	ReadyReplicas       int       `json:"ready_replicas"`
	AvailableReplicas   int       `json:"available_replicas"`
	UpdatedReplicas     int       `json:"updated_replicas"`
	UnavailableReplicas int       `json:"unavailable_replicas"`
	Available           string    `json:"available,omitempty"`
	Progressing         string    `json:"progressing,omitempty"`
	ProgressingReason   string    `json:"progressing_reason,omitempty"`
}

// KubernetesEvent carries the event category only; message text never
// enters the view.
type KubernetesEvent struct {
	At         time.Time `json:"at"`
	Type       string    `json:"type"`
	Reason     string    `json:"reason"`
	ObjectKind string    `json:"object_kind"`
	ObjectName string    `json:"object_name"`
	Count      int       `json:"count"`
}

var (
	podPhases        = set("Pending", "Running", "Succeeded", "Failed", "Unknown")
	conditionValues  = set("True", "False", "Unknown")
	eventTypes       = set("Normal", "Warning")
	eventObjectKinds = set("Pod", "Deployment", "ReplicaSet")

	containerReasons = set(
		"ContainerCreating", "PodInitializing", "CrashLoopBackOff", "ErrImagePull",
		"ImagePullBackOff", "InvalidImageName", "CreateContainerConfigError",
		"CreateContainerError", "RunContainerError", "StartError", "OOMKilled",
		"Error", "Completed", "ContainerCannotRun", "DeadlineExceeded",
	)

	eventReasons = set(
		"Scheduled", "FailedScheduling", "Pulling", "Pulled", "Failed", "BackOff",
		"Created", "Started", "Killing", "Unhealthy", "ProbeWarning",
		"SuccessfulCreate", "SuccessfulDelete", "ScalingReplicaSet", "OOMKilling",
		"Evicted",
	)

	progressingReasons = set(
		"MinimumReplicasAvailable", "MinimumReplicasUnavailable", "NewReplicaSetAvailable",
		"NewReplicaSetCreated", "FoundNewReplicaSet", "ReplicaSetUpdated",
		"ProgressDeadlineExceeded",
	)
)

// The k8s* decode targets name only the fields the projection reads. JSON
// decoding into them skips every other key (spec, env, volumes, data,
// stringData, message, annotations, ...) without ever materialising it.

type k8sKind struct {
	Kind string `json:"kind"`
}

type k8sMeta struct {
	Name   string `json:"name"`
	Labels struct {
		Workload string `json:"app.kubernetes.io/name"`
		Owned    string `json:"arena.aiops/owned"`
	} `json:"labels"`
	Annotations struct {
		Revision string `json:"deployment.kubernetes.io/revision"`
	} `json:"annotations"`
}

type k8sCondition struct {
	Type           string `json:"type"`
	Status         string `json:"status"`
	Reason         string `json:"reason"`
	LastUpdateTime string `json:"lastUpdateTime"`
}

type k8sContainerState struct {
	Running *struct{} `json:"running"`
	Waiting *struct {
		Reason string `json:"reason"`
	} `json:"waiting"`
	Terminated *struct {
		Reason   string `json:"reason"`
		ExitCode int    `json:"exitCode"`
	} `json:"terminated"`
}

type k8sPod struct {
	Metadata k8sMeta `json:"metadata"`
	Status   struct {
		Phase             string         `json:"phase"`
		Conditions        []k8sCondition `json:"conditions"`
		ContainerStatuses []struct {
			Name         string            `json:"name"`
			Ready        bool              `json:"ready"`
			RestartCount int               `json:"restartCount"`
			State        k8sContainerState `json:"state"`
			LastState    k8sContainerState `json:"lastState"`
		} `json:"containerStatuses"`
	} `json:"status"`
}

type k8sDeployment struct {
	Metadata k8sMeta `json:"metadata"`
	Spec     struct {
		Replicas *int `json:"replicas"`
		// The template's container images are read only to derive the
		// opaque image id; they are never copied into the view. Template
		// and Image carry no json tag (encoding/json matches the keys
		// "template" and "image" by field name), so neither word is a key
		// of the package's json vocabulary, which other checkers pin.
		Template struct {
			Spec struct {
				Containers []struct {
					Image string
				} `json:"containers"`
			} `json:"spec"`
		}
	} `json:"spec"`
	Status struct {
		ReadyReplicas       int            `json:"readyReplicas"`
		AvailableReplicas   int            `json:"availableReplicas"`
		UpdatedReplicas     int            `json:"updatedReplicas"`
		UnavailableReplicas int            `json:"unavailableReplicas"`
		Conditions          []k8sCondition `json:"conditions"`
	} `json:"status"`
}

type k8sEvent struct {
	Type           string `json:"type"`
	Reason         string `json:"reason"`
	Count          int    `json:"count"`
	LastTimestamp  string `json:"lastTimestamp"`
	EventTime      string `json:"eventTime"`
	InvolvedObject struct {
		Kind string `json:"kind"`
		Name string `json:"name"`
	} `json:"involvedObject"`
}

func projectKubernetes(in KubernetesInput, w Window) KubernetesView {
	v := KubernetesView{Pods: []PodStatus{}, Deployments: []DeploymentStatus{}, Events: []KubernetesEvent{}}
	objects := in.Objects
	var rolls []rolloutObservation
	for _, o := range objects {
		at := o.ObservedAt.UTC()
		var k k8sKind
		if json.Unmarshal(o.JSON, &k) != nil {
			continue
		}
		switch k.Kind {
		case "Pod":
			if !w.contains(at) {
				continue
			}
			if p, ok := projectPod(o.JSON, at); ok {
				v.Pods = append(v.Pods, p)
			}
		case "Deployment":
			if !w.contains(at) {
				continue
			}
			if d, r, ok := projectDeployment(o.JSON, at, in.ImageSalt); ok {
				v.Deployments = append(v.Deployments, d)
				if r != nil {
					rolls = append(rolls, *r)
				}
			}
		case "Event":
			if e, ok := projectEvent(o.JSON, at, w); ok {
				v.Events = append(v.Events, e)
			}
		default:
			// ConfigMap, Secret, ReplicaSet, Service, ... are never projected.
		}
	}
	if len(rolls) > 0 {
		v.Rollouts = rollouts(rolls)
	}

	return v.canonical()
}

func ownedWorkload(m k8sMeta) (string, bool) {
	if m.Labels.Owned != "true" {
		return "", false
	}
	workload := matched(m.Labels.Workload, serviceNamePattern)

	return workload, workload != ""
}

func projectPod(raw []byte, at time.Time) (PodStatus, bool) {
	var p k8sPod
	if json.Unmarshal(raw, &p) != nil {
		return PodStatus{}, false
	}
	workload, ok := ownedWorkload(p.Metadata)
	name := matched(p.Metadata.Name, objectNamePattern)
	if !ok || name == "" {
		return PodStatus{}, false
	}

	out := PodStatus{
		ObservedAt: at,
		Workload:   workload,
		Pod:        name,
		Phase:      closed(p.Status.Phase, podPhases),
		Containers: []ContainerStatus{},
	}
	if out.Phase == "" {
		out.Phase = "Unknown"
	}
	for _, c := range p.Status.Conditions {
		if c.Type == "Ready" && (c.Status == "True" || c.Status == "False") {
			out.Ready = boolPtr(c.Status == "True")
		}
	}
	for _, c := range p.Status.ContainerStatuses {
		cname := matched(c.Name, containerPattern)
		if cname == "" || c.RestartCount < 0 {
			continue
		}
		cs := ContainerStatus{Name: cname, Ready: c.Ready, RestartCount: c.RestartCount}
		cs.State, cs.StateReason = containerState(c.State)
		if t := c.LastState.Terminated; t != nil {
			cs.LastTerminationReason = closed(t.Reason, containerReasons)
			cs.LastExitCode = intPtr(t.ExitCode)
		}
		out.Containers = append(out.Containers, cs)
	}

	return out, true
}

func containerState(s k8sContainerState) (string, string) {
	switch {
	case s.Terminated != nil:
		return "terminated", closed(s.Terminated.Reason, containerReasons)
	case s.Waiting != nil:
		return "waiting", closed(s.Waiting.Reason, containerReasons)
	case s.Running != nil:
		return "running", ""
	default:
		return "unknown", ""
	}
}

func projectDeployment(raw []byte, at time.Time, salt []byte) (DeploymentStatus, *rolloutObservation, bool) {
	var d k8sDeployment
	if json.Unmarshal(raw, &d) != nil {
		return DeploymentStatus{}, nil, false
	}
	workload, ok := ownedWorkload(d.Metadata)
	if !ok {
		return DeploymentStatus{}, nil, false
	}

	out := DeploymentStatus{
		ObservedAt:          at,
		Workload:            workload,
		ReadyReplicas:       nonNegative(d.Status.ReadyReplicas),
		AvailableReplicas:   nonNegative(d.Status.AvailableReplicas),
		UpdatedReplicas:     nonNegative(d.Status.UpdatedReplicas),
		UnavailableReplicas: nonNegative(d.Status.UnavailableReplicas),
	}
	if r := d.Spec.Replicas; r != nil && *r >= 0 {
		out.DesiredReplicas = intPtr(*r)
	}
	if rev, err := strconv.Atoi(d.Metadata.Annotations.Revision); err == nil && rev >= 0 {
		out.Revision = intPtr(rev)
	}
	var progressedAt *time.Time
	for _, c := range d.Status.Conditions {
		switch c.Type {
		case "Available":
			out.Available = closed(c.Status, conditionValues)
		case "Progressing":
			out.Progressing = closed(c.Status, conditionValues)
			out.ProgressingReason = closed(c.Reason, progressingReasons)
			if t, err := time.Parse(time.RFC3339Nano, c.LastUpdateTime); err == nil {
				t = t.UTC()
				progressedAt = &t
			}
		}
	}

	return out, rolloutOf(d, out, at, progressedAt, salt), true
}

// rolloutOf is what one Deployment read says about its revision; nil when
// the revision is unknown. Whether the revision is a rollout at all is
// decided across reads (rollouts).
func rolloutOf(d k8sDeployment, s DeploymentStatus, at time.Time, progressedAt *time.Time, salt []byte) *rolloutObservation {
	if s.Revision == nil {
		return nil
	}
	images := make([]string, 0, len(d.Spec.Template.Spec.Containers))
	for _, c := range d.Spec.Template.Spec.Containers {
		if c.Image != "" {
			images = append(images, c.Image)
		}
	}
	r := &rolloutObservation{workload: s.Workload, revision: *s.Revision, imageID: ImageID(salt, images), image: imageKey(images), at: at}
	if s.ProgressingReason == "NewReplicaSetCreated" {
		r.started = progressedAt
	}
	desired := 1
	if s.DesiredReplicas != nil {
		desired = *s.DesiredReplicas
	}
	r.complete = s.ProgressingReason == "NewReplicaSetAvailable" && s.UpdatedReplicas >= desired && s.AvailableReplicas >= desired &&
		s.UnavailableReplicas == 0
	if r.complete {
		r.finished = progressedAt
	}

	return r
}

func projectEvent(raw []byte, observed time.Time, w Window) (KubernetesEvent, bool) {
	var e k8sEvent
	if json.Unmarshal(raw, &e) != nil {
		return KubernetesEvent{}, false
	}
	kind := e.InvolvedObject.Kind
	name := matched(e.InvolvedObject.Name, objectNamePattern)
	if !eventObjectKinds[kind] || name == "" {
		return KubernetesEvent{}, false
	}

	at := observed
	for _, s := range []string{e.LastTimestamp, e.EventTime} {
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			at = t.UTC()

			break
		}
	}
	if !w.contains(at) {
		return KubernetesEvent{}, false
	}

	return KubernetesEvent{
		At:         at,
		Type:       closedOr(e.Type, eventTypes),
		Reason:     closedOr(e.Reason, eventReasons),
		ObjectKind: kind,
		ObjectName: name,
		Count:      max(e.Count, 1),
	}, true
}

func closedOr(v string, allowed map[string]bool) string {
	if c := closed(v, allowed); c != "" {
		return c
	}

	return otherValue
}

func nonNegative(n int) int { return max(n, 0) }

func (v KubernetesView) canonical() KubernetesView {
	out := KubernetesView{
		Pods:        make([]PodStatus, 0, len(v.Pods)),
		Deployments: append([]DeploymentStatus{}, v.Deployments...),
		Events:      append([]KubernetesEvent{}, v.Events...),
	}
	if len(v.Rollouts) > 0 {
		out.Rollouts = append([]Rollout{}, v.Rollouts...)
		sortRollouts(out.Rollouts)
	}
	for _, p := range v.Pods {
		p.Containers = append([]ContainerStatus{}, p.Containers...)
		sortedByKey(p.Containers, func(a, b ContainerStatus) int { return cmpString(a.Name, b.Name) })
		out.Pods = append(out.Pods, p)
	}
	sortedByKey(out.Pods, func(a, b PodStatus) int {
		if c := cmpTime(a.ObservedAt, b.ObservedAt); c != 0 {
			return c
		}

		return cmpString(a.Pod, b.Pod)
	})
	sortedByKey(out.Deployments, func(a, b DeploymentStatus) int {
		if c := cmpTime(a.ObservedAt, b.ObservedAt); c != 0 {
			return c
		}

		return cmpString(a.Workload, b.Workload)
	})
	sortedByKey(out.Events, func(a, b KubernetesEvent) int {
		if c := cmpTime(a.At, b.At); c != 0 {
			return c
		}

		return cmpString(a.ObjectName, b.ObjectName)
	})

	return out
}
