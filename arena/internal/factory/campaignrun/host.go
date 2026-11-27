package campaignrun

import (
	"sort"
	"strings"

	"github.com/psekashyap/odys/arena/internal/factory/campaign"
	"github.com/psekashyap/odys/arena/internal/factory/canary"
)

// NodeStatus is one Kubernetes node's read-only status.
type NodeStatus struct {
	Name     string   `json:"name"`
	Ready    bool     `json:"ready"`
	Pressure []string `json:"pressure"`
}

// HostReport is one read-only look at the host and cluster. A probe that
// could not observe something records it in Errors (fail closed, H24).
type HostReport struct {
	CPUs             int               `json:"cpus"`
	MemTotalGiB      float64           `json:"mem_total_gib"`
	MemAvailableGiB  float64           `json:"mem_available_gib"`
	DiskPath         string            `json:"disk_path"`
	DiskFreeGiB      float64           `json:"disk_free_gib"`
	DiskUsedPct      float64           `json:"disk_used_pct"`
	InotifyInstances int               `json:"inotify_max_user_instances"`
	InotifyWatches   int               `json:"inotify_max_user_watches"`
	NodeInotify      map[string]int    `json:"node_inotify_max_user_instances"`
	Nodes            []NodeStatus      `json:"nodes"`
	KubeSystemUID    string            `json:"kube_system_uid"`
	ImageOnNodes     map[string]string `json:"runtime_image_on_nodes"`
	PrometheusReady  bool              `json:"prometheus_ready"`
	Errors           []string          `json:"errors,omitempty"`
}

// InotifyVerdict is the inotify preflight result. It is RED whenever the
// host or any node is not exactly the authority value; the remedy is a
// human action, never the controller's.
type InotifyVerdict struct {
	Current             int            `json:"host_current"`
	Nodes               map[string]int `json:"nodes_current"`
	Required            int            `json:"required"`
	Mode                string         `json:"mode"`
	Authority           string         `json:"authority"`
	Preflight           string         `json:"preflight"`
	HumanActionRequired bool           `json:"human_action_required"`
	AutoRemediation     bool           `json:"auto_remediation"`
}

// Inotify evaluates the sealed inotify floor.
func Inotify(c campaign.SelectorConfigV2, r HostReport) InotifyVerdict {
	h := c.Controller.HostFloors
	v := InotifyVerdict{Current: r.InotifyInstances, Nodes: r.NodeInotify, Required: h.InotifyMaxUserInstances, Mode: h.InotifyMode,
		Authority: h.InotifyAuthority, Preflight: "GREEN"}
	ok := r.InotifyInstances == h.InotifyMaxUserInstances
	for _, n := range c.Cohort.Nodes {
		if r.NodeInotify[n] != h.InotifyMaxUserInstances {
			ok = false
		}
	}
	if !ok {
		v.Preflight, v.HumanActionRequired = "RED", true
	}

	return v
}

// Probe phases for host floors.
const (
	FloorsPreflight = "PREFLIGHT"
	FloorsExecute   = "EXECUTE"
)

// EvaluateHost applies the sealed host and cohort floors: H21 (cohort
// identity), H22 (runtime image absent on a node), H24 (cannot observe)
// and H25 (resource floors, node readiness, inotify).
func EvaluateHost(c campaign.SelectorConfigV2, r HostReport, floors string, g int64, imageID string) []Stop {
	var stops []Stop
	add := func(id RuleID, format string, args ...any) {
		stops = append(stops, NewStop(id, g, floors, format, args...))
	}
	for _, e := range r.Errors {
		add(H24, "host probe could not observe: %s", e)
	}
	h, co := c.Controller.HostFloors, c.Cohort
	if r.CPUs != co.HostCPUs || r.MemTotalGiB < float64(co.HostMemTotalGiBMin) {
		add(H21, "host %d CPUs / %.1f GiB; cohort %s is %d CPUs / >= %d GiB", r.CPUs, r.MemTotalGiB, co.ID, co.HostCPUs, co.HostMemTotalGiBMin)
	}
	if r.KubeSystemUID != co.KubeSystemUID {
		add(H21, "kube-system uid %q, cohort %q", r.KubeSystemUID, co.KubeSystemUID)
	}
	names := make([]string, 0, len(r.Nodes))
	ready := 0
	for _, n := range r.Nodes {
		names = append(names, n.Name)
		if n.Ready && len(n.Pressure) == 0 {
			ready++
		} else {
			add(H25, "node %s ready=%t pressure=%v", n.Name, n.Ready, n.Pressure)
		}
	}
	sort.Strings(names)
	want := append([]string(nil), co.Nodes...)
	sort.Strings(want)
	if strings.Join(names, ",") != strings.Join(want, ",") {
		add(H21, "nodes %v, cohort %v", names, want)
	}
	if ready < h.NodesReady {
		add(H25, "%d of %d nodes ready without pressure", ready, h.NodesReady)
	}
	diskMin, memMin := float64(h.PreflightDiskFreeGiBMin), float64(h.PreflightMemAvailableGiBMin)
	if floors == FloorsExecute {
		diskMin, memMin = float64(h.ExecuteDiskFreeGiBMin), float64(h.ExecuteMemAvailableGiBMin)
	}
	if r.DiskFreeGiB < diskMin || (floors == FloorsPreflight && r.DiskUsedPct > float64(h.PreflightDiskUsedPctMax)) {
		add(H25, "disk %s free %.1f GiB (min %.0f), used %.1f%% (max %d%%)", r.DiskPath, r.DiskFreeGiB, diskMin, r.DiskUsedPct, h.PreflightDiskUsedPctMax)
	}
	if r.MemAvailableGiB < memMin {
		add(H25, "memory available %.1f GiB (min %.0f)", r.MemAvailableGiB, memMin)
	}
	if floors == FloorsPreflight {
		if iv := Inotify(c, r); iv.Preflight != "GREEN" {
			add(H25, "HOST_INOTIFY_PREFLIGHT=RED current=%d nodes=%v REQUIRED=%d (%s) HUMAN_ACTION_REQUIRED=YES; the controller never changes it",
				iv.Current, iv.Nodes, iv.Required, iv.Authority)
		}
		if r.InotifyWatches < h.InotifyMaxUserWatchesMin {
			add(H25, "inotify max_user_watches %d < %d", r.InotifyWatches, h.InotifyMaxUserWatchesMin)
		}
		if !r.PrometheusReady {
			add(H25, "Prometheus is not ready")
		}
		if h.RuntimeImageOnEveryNode {
			for _, n := range co.Nodes {
				if r.ImageOnNodes[n] != imageID || imageID == "" {
					add(H22, "runtime image on %s is %q, sealed %q", n, r.ImageOnNodes[n], imageID)
				}
			}
		}
	}
	sortStops(stops)

	return stops
}

// Observation is one controller observation: the canary-equivalent safety
// facts plus the host report and protected-root digests (PREFLIGHT and
// POSTFLIGHT only).
type Observation struct {
	Canary           canary.Observation `json:"canary"`
	Host             *HostReport        `json:"host,omitempty"`
	ProtectedRoots   map[string]string  `json:"protected_roots,omitempty"`
	OtherControllers []string           `json:"other_controllers,omitempty"`
}

// MapCanaryViolations maps the unchanged canary rules onto the campaign's
// hard-stop rules.
func MapCanaryViolations(g int64, phase string, vs []canary.Violation) []Stop {
	var stops []Stop
	for _, v := range vs {
		id := H24
		switch v.Code {
		case canary.ViolationConcurrentWorlds:
			id = H06
		case canary.ViolationStuckCleanup:
			id = H09
		case canary.ViolationArchiveFinalization:
			id = H10
		case canary.ViolationSidecarProduction:
			id = H13
		case canary.ViolationVerdictRewritten:
			id = H16
		case canary.ViolationAuthorityMismatch:
			id = H22
		case canary.ViolationFrozenDatasetMutated:
			id = H14
			if strings.HasPrefix(v.Detail, "dataset-v1.1-pre-v4/") {
				id = H15
			}
		case canary.ViolationOldCampaignActive:
			id = H23
		case canary.ViolationEpisodeFailed:
			id = H27
		case canary.ViolationRunawayEpisode, canary.ViolationObservationFailed:
			id = H24
		}
		stops = append(stops, NewStop(id, g, phase, "%s: %s", v.Code, v.Detail))
	}

	return stops
}

// EvaluateObservation applies every observation rule: the canary rules
// (worlds, authority, frozen datasets, Day-6), controller concurrency
// (H07), unauthorized writes (H26) and the host floors.
func EvaluateObservation(c campaign.SelectorConfigV2, auth canary.Authority, limits canary.Limits, o Observation, initRoots map[string]string, g int64, floors string) []Stop {
	stops := MapCanaryViolations(g, o.Canary.Phase, canary.Evaluate(auth, limits, o.Canary))
	for _, other := range o.OtherControllers {
		stops = append(stops, NewStop(H07, g, o.Canary.Phase, "another controller or arena-gate is running: %s", other))
	}
	if o.ProtectedRoots != nil {
		for root, want := range initRoots {
			if got := o.ProtectedRoots[root]; got != want {
				stops = append(stops, NewStop(H26, g, o.Canary.Phase, "protected root %s changed (%s -> %s)", root, want, got))
			}
		}
	}
	if o.Host != nil {
		stops = append(stops, EvaluateHost(c, *o.Host, floors, g, auth.RuntimeImageID)...)
	}

	return stops
}
