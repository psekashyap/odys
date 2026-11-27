package qualsup

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/psekashyap/odys/arena/internal/kubectl"
)

// Root-cause classes of a cleanup failure. Every class is derived from
// collected evidence; with no matching evidence the cause is UNKNOWN.
const (
	CauseClean                   = "CLEAN"
	CauseActiveNotTornDown       = "NAMESPACE_ACTIVE_TEARDOWN_NOT_DONE"
	CauseTerminatingPVCFinalizer = "NAMESPACE_TERMINATING_PVC_PROTECTION"
	CauseTerminatingPodStuck     = "NAMESPACE_TERMINATING_POD_STUCK"
	CauseTerminatingFinalizer    = "NAMESPACE_TERMINATING_NAMESPACE_FINALIZER"
	CauseRBACForbidden           = "RBAC_FORBIDDEN"
	CauseResourceExhaustion      = "RESOURCE_EXHAUSTION"
	CauseFaultNotRemoved         = "FAULT_NOT_REMOVED"
	CauseCollectionFailed        = "EVIDENCE_COLLECTION_FAILED"
	CauseUnknown                 = "UNKNOWN"
)

// NamespaceEvidence is what a read-only collection found for one namespace.
type NamespaceEvidence struct {
	Namespace   string   `json:"namespace"`
	Exists      bool     `json:"exists"`
	Phase       string   `json:"phase,omitempty"`
	Terminating bool     `json:"terminating"`
	Finalizers  []string `json:"finalizers,omitempty"`
	Conditions  []string `json:"conditions,omitempty"`
	Pods        []string `json:"pods,omitempty"`
	StuckPods   []string `json:"stuck_pods,omitempty"`
	PVCs        []string `json:"pvcs,omitempty"`
	PVCHeld     []string `json:"pvcs_with_protection_finalizer,omitempty"`
	Events      []string `json:"events,omitempty"`
	Errors      []string `json:"collection_errors,omitempty"`
}

// FaultRecord is one ground-truth journal entry of the case.
type FaultRecord struct {
	Path     string `json:"path"`
	Actuator string `json:"actuator,omitempty"`
	Removed  bool   `json:"removed"`
}

// Forensics collects namespace evidence (read-only).
type Forensics interface {
	Collect(ctx context.Context, namespace string) NamespaceEvidence
}

// KubeForensics reads with `kubectl get` through the one sanctioned
// execution stack (kubectl.Invoke, explicit context). It never mutates.
type KubeForensics struct {
	Kubectl, Context string
}

type kobj struct {
	Metadata struct {
		Name              string   `json:"name"`
		DeletionTimestamp *string  `json:"deletionTimestamp"`
		Finalizers        []string `json:"finalizers"`
	} `json:"metadata"`
	Spec struct {
		Finalizers []string `json:"finalizers"`
	} `json:"spec"`
	Status struct {
		Phase      string `json:"phase"`
		Conditions []struct {
			Type    string `json:"type"`
			Status  string `json:"status"`
			Reason  string `json:"reason"`
			Message string `json:"message"`
		} `json:"conditions"`
	} `json:"status"`
	Reason  string `json:"reason"`
	Message string `json:"message"`
}

// Collect gathers the namespace, its pods and PVCs and its events.
func (k KubeForensics) Collect(ctx context.Context, ns string) NamespaceEvidence {
	o := kubectl.Options{Binary: k.Kubectl, ContextName: k.Context, RequireExplicitContext: true}
	get := func(args ...string) ([]byte, error) {
		r, err := kubectl.Invoke(ctx, o, args...)
		if err != nil {
			return r.Stdout, fmt.Errorf("%v: %s", err, strings.TrimSpace(string(r.Stderr)))
		}

		return r.Stdout, nil
	}
	nsRaw, err := get("get", "namespace", ns, "-o", "json", "--ignore-not-found")
	var parts [3][]byte
	parts[0] = nsRaw
	var errs []string
	if err != nil {
		errs = append(errs, "namespace: "+err.Error())
	}
	if len(strings.TrimSpace(string(nsRaw))) > 0 {
		if raw, err := get("get", "pods,persistentvolumeclaims", "-n", ns, "-o", "json"); err == nil {
			parts[1] = raw
		} else {
			errs = append(errs, "pods/pvcs: "+err.Error())
		}
		if raw, err := get("get", "events", "-n", ns, "-o", "json"); err == nil {
			parts[2] = raw
		} else {
			errs = append(errs, "events: "+err.Error())
		}
	}
	ev := ParseNamespaceEvidence(ns, parts[0], parts[1], parts[2])
	ev.Errors = append(ev.Errors, errs...)

	return ev
}

// ParseNamespaceEvidence parses `kubectl get -o json` outputs (pure; the
// offline tests feed recorded JSON).
func ParseNamespaceEvidence(ns string, nsJSON, objsJSON, eventsJSON []byte) NamespaceEvidence {
	ev := NamespaceEvidence{Namespace: ns}
	if len(strings.TrimSpace(string(nsJSON))) == 0 {
		return ev
	}
	var n kobj
	if err := json.Unmarshal(nsJSON, &n); err != nil {
		ev.Errors = append(ev.Errors, "namespace json: "+err.Error())
		ev.Exists = true

		return ev
	}
	ev.Exists, ev.Phase, ev.Terminating = true, n.Status.Phase, n.Metadata.DeletionTimestamp != nil || n.Status.Phase == "Terminating"
	ev.Finalizers = append(append([]string{}, n.Spec.Finalizers...), n.Metadata.Finalizers...)
	for _, c := range n.Status.Conditions {
		if c.Status == "True" {
			ev.Conditions = append(ev.Conditions, c.Type+": "+c.Message)
		}
	}
	var list struct {
		Items []struct {
			Kind string `json:"kind"`
			kobj
		} `json:"items"`
	}
	if len(objsJSON) > 0 {
		if err := json.Unmarshal(objsJSON, &list); err != nil {
			ev.Errors = append(ev.Errors, "objects json: "+err.Error())
		}
	}
	for _, it := range list.Items {
		switch it.Kind {
		case "Pod":
			ev.Pods = append(ev.Pods, it.Metadata.Name)
			if it.Metadata.DeletionTimestamp != nil {
				ev.StuckPods = append(ev.StuckPods, it.Metadata.Name)
			}
		case "PersistentVolumeClaim":
			ev.PVCs = append(ev.PVCs, it.Metadata.Name)
			for _, f := range it.Metadata.Finalizers {
				if f == "kubernetes.io/pvc-protection" {
					ev.PVCHeld = append(ev.PVCHeld, it.Metadata.Name)
				}
			}
		}
	}
	var evs struct {
		Items []kobj `json:"items"`
	}
	if len(eventsJSON) > 0 {
		if err := json.Unmarshal(eventsJSON, &evs); err != nil {
			ev.Errors = append(ev.Errors, "events json: "+err.Error())
		}
	}
	for _, e := range evs.Items {
		ev.Events = append(ev.Events, e.Reason+": "+e.Message)
	}

	return ev
}

// RootCause classifies a namespace that should be gone, from evidence
// only. faults are the case's ground-truth journal entries.
func RootCause(ev NamespaceEvidence, faults []FaultRecord) (string, []string) {
	var causes, why []string
	add := func(c, w string) { causes, why = append(causes, c), append(why, w) }
	for _, f := range faults {
		if !f.Removed {
			add(CauseFaultNotRemoved, fmt.Sprintf("journal %s (%s) records no removal", f.Path, f.Actuator))
		}
	}
	text := strings.ToLower(strings.Join(append(append([]string{}, ev.Events...), ev.Errors...), "\n"))
	if strings.Contains(text, "forbidden") {
		add(CauseRBACForbidden, "a Forbidden response in the events or the collection")
	}
	for _, w := range []string{"evicted", "oomkill", "insufficient", "diskpressure", "no space left"} {
		if strings.Contains(text, w) {
			add(CauseResourceExhaustion, "resource pressure in the events: "+w)

			break
		}
	}
	switch {
	case len(ev.Errors) > 0 && !ev.Exists:
		add(CauseCollectionFailed, strings.Join(ev.Errors, "; "))
	case !ev.Exists:
		if len(causes) == 0 {
			return CauseClean, []string{"namespace " + ev.Namespace + " is absent"}
		}
	case !ev.Terminating:
		add(CauseActiveNotTornDown, fmt.Sprintf("namespace %s is %s (no deletion requested)", ev.Namespace, ev.Phase))
	case len(ev.PVCHeld) > 0:
		add(CauseTerminatingPVCFinalizer, "terminating; PVCs held by kubernetes.io/pvc-protection: "+strings.Join(ev.PVCHeld, ","))
	case len(ev.StuckPods) > 0:
		add(CauseTerminatingPodStuck, "terminating; pods being deleted: "+strings.Join(ev.StuckPods, ","))
	case len(ev.Finalizers) > 0:
		add(CauseTerminatingFinalizer, "terminating; namespace finalizers "+strings.Join(ev.Finalizers, ",")+"; conditions "+strings.Join(ev.Conditions, " | "))
	}
	if len(causes) == 0 {
		return CauseUnknown, []string{"no collected evidence explains the namespace state: " + fmt.Sprintf("%+v", ev)}
	}
	sort.SliceStable(causes, func(i, j int) bool { return causes[i] < causes[j] })

	return strings.Join(dedupe(causes), "+"), why
}

func dedupe(xs []string) []string {
	var out []string
	for i, x := range xs {
		if i == 0 || x != xs[i-1] {
			out = append(out, x)
		}
	}

	return out
}

// FaultJournal reads every ground-truth journal entry under the case root's
// episode stages (run/journal/<episode>/*.json).
func FaultJournal(root string) []FaultRecord {
	paths, _ := filepath.Glob(filepath.Join(root, "episodes", "P*", "run", "journal", "*", "*.json"))
	sort.Strings(paths)
	var out []FaultRecord
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		r := FaultRecord{Path: p}
		var j map[string]any
		if err == nil && json.Unmarshal(raw, &j) == nil {
			r.Actuator, _ = j["fault_id"].(string)
			if r.Actuator == "" {
				r.Actuator, _ = j["actuator_id"].(string)
			}
			_, r.Removed = j["removed_at"]
		}
		out = append(out, r)
	}

	return out
}

// CaseNamespaces are the world namespaces the case's own stages ran in
// (config/RUNNER.json "namespace" of every Gate-A and episode stage): the
// only namespaces a recovery may act on.
func CaseNamespaces(root string) []string {
	var out []string
	for _, pat := range []string{filepath.Join(root, "episodes", "P*", "config", "RUNNER.json"), filepath.Join(root, "episodes", "P*", "gate-a", "config", "RUNNER.json")} {
		paths, _ := filepath.Glob(pat)
		for _, p := range paths {
			raw, err := os.ReadFile(p)
			var rc struct {
				Namespace string `json:"namespace"`
			}
			if err == nil && json.Unmarshal(raw, &rc) == nil && rc.Namespace != "" {
				out = append(out, rc.Namespace)
			}
		}
	}
	sort.Strings(out)

	return dedupe(out)
}
