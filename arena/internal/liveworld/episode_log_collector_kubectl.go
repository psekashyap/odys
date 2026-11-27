package liveworld

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

const episodeRuntimeContainerName = "arena-node"

const episodeOwnedPodSelector = "arena.aiops/owned=true"

type kubectlEpisodeLogCollector struct {
	runner kubectlRunner

	contextName string
}

type episodeLogPodListProjection struct {
	Items []episodeLogPodProjection `json:"items"`
}

type episodeLogPodProjection struct {
	Kind string `json:"kind"`

	Metadata episodeLogPodMetadataProjection `json:"metadata"`

	Spec episodeLogPodSpecProjection `json:"spec"`

	Status episodeLogPodStatusProjection `json:"status"`
}

type episodeLogPodMetadataProjection struct {
	Name string `json:"name"`

	UID string `json:"uid"`

	CreationTimestamp time.Time `json:"creationTimestamp"`
}

type episodeLogPodStatusProjection struct {
	ContainerStatuses []episodeLogContainerStatusProjection `json:"containerStatuses"`
}

type episodeLogContainerStatusProjection struct {
	Name string `json:"name"`

	RestartCount int `json:"restartCount"`

	ContainerID string `json:"containerID"`

	State struct {
		Running *struct {
			StartedAt time.Time `json:"startedAt"`
		} `json:"running"`
		Terminated *struct {
			ContainerID string    `json:"containerID"`
			FinishedAt  time.Time `json:"finishedAt"`
		} `json:"terminated"`
		Waiting *struct{} `json:"waiting"`
	} `json:"state"`

	LastState struct {
		Terminated *struct {
			ContainerID string `json:"containerID"`
		} `json:"terminated"`
	} `json:"lastState"`
}

// ErrEpisodeLogPodTurnover reports a log collection that cannot prove the
// pods it read are the pods that logged during the window (F1-07).
var ErrEpisodeLogPodTurnover = errors.New(
	"episode runtime pod identity is not continuous across the window",
)

// episodeRuntimePod is one pod running the arena-node container, with the
// identity facts log completeness is proven from.
type episodeRuntimePod struct {
	name string
	uid  string
	// created is the pod's creation; runningSince is when its current
	// arena-node container started.
	created      time.Time
	runningSince time.Time
}

// continuousSince reports whether this pod's current arena-node instance
// has been the one logging since start. kubectl reads the logs of the
// current container of a pod that exists now, so a pod created, or a
// container (re)started, after start means an earlier instance logged part
// of the window and its lines are not in this read: the pod identity is
// not continuous and the capture cannot be COMPLETE. Missing identity facts
// prove nothing and fail the same way.
func (p episodeRuntimePod) continuousSince(start time.Time) error {
	if p.uid == "" || p.created.IsZero() || p.runningSince.IsZero() {
		return fmt.Errorf("%w: pod %s reports no identity", ErrEpisodeLogPodTurnover, p.name)
	}
	if p.created.After(start) || p.runningSince.After(start) {
		return fmt.Errorf("%w: pod %s is not the instance that was running when the window opened",
			ErrEpisodeLogPodTurnover, p.name)
	}

	return nil
}

// episodeLogCollection is one window's log read: the raw lines and the UIDs
// of the runtime pods they were read from.
type episodeLogCollection struct {
	Lines []string
	Pods  []string
}

type episodeLogPodSpecProjection struct {
	Containers []episodeLogContainerProjection `json:"containers"`
}

type episodeLogContainerProjection struct {
	Name string `json:"name"`
}

type episodeTransportLogRecord struct {
	timestamp time.Time
	pod       string
	ordinal   int
	raw       string
}

// Collect reads the arena-node logs of every runtime pod for the window.
// It proves pod identity continuity first (F1-07): a replaced, recreated or
// restarted runtime pod means lines logged earlier in the window by another
// instance are gone from what kubectl can read now, so the read fails with
// ErrEpisodeLogPodTurnover and the capture is never COMPLETE. The UIDs of
// the pods read are returned, so a caller holding the window's own pod set
// can verify that no pod vanished altogether.
func (c kubectlEpisodeLogCollector) Collect(
	ctx context.Context,
	identity episodeTelemetryIdentity,
	start time.Time,
	end time.Time,
) (episodeLogCollection, error) {
	var empty episodeLogCollection

	if ctx == nil {
		return empty, fmt.Errorf(
			"episode log collection context is required",
		)
	}

	if err := ctx.Err(); err != nil {
		return empty, fmt.Errorf(
			"episode log collection canceled",
		)
	}

	if c.runner == nil {
		return empty, fmt.Errorf(
			"episode log kubectl runner is required",
		)
	}

	if c.contextName == "" ||
		strings.TrimSpace(
			c.contextName,
		) != c.contextName {

		return empty, fmt.Errorf(
			"episode log kubectl context is invalid",
		)
	}

	if err :=
		validateEpisodeTelemetryIdentity(
			identity,
		); err != nil {

		return empty, err
	}

	if identity.KubectlContext !=
		c.contextName {

		return empty, fmt.Errorf(
			"episode log kubectl context does not match episode identity",
		)
	}

	if start.IsZero() ||
		end.IsZero() {

		return empty, fmt.Errorf(
			"episode log collection window is required",
		)
	}

	if end.Before(start) {
		return empty, fmt.Errorf(
			"episode log collection window end precedes start",
		)
	}

	pods, err :=
		c.runtimePods(
			ctx,
			identity.Namespace,
		)
	if err != nil {
		return empty, err
	}

	if len(pods) == 0 {
		return empty, fmt.Errorf(
			"episode log collection found no runtime pods",
		)
	}

	uids := make([]string, 0, len(pods))
	for _, pod := range pods {
		if err := pod.continuousSince(start); err != nil {
			return empty, err
		}
		uids = append(uids, pod.uid)
	}
	sort.Strings(uids)

	records :=
		make(
			[]episodeTransportLogRecord,
			0,
		)

	for _, pod := range pods {
		if err := ctx.Err(); err != nil {
			return empty, fmt.Errorf(
				"episode log collection canceled",
			)
		}

		result, runErr :=
			c.runner.Run(
				ctx,
				"logs",
				"-n",
				identity.Namespace,
				pod.name,
				"-c",
				episodeRuntimeContainerName,
				"--since-time",
				start.Format(
					time.RFC3339Nano,
				),
				"--timestamps=true",
			)
		if runErr != nil {
			// Do not propagate kubectl/backend details.
			return empty, fmt.Errorf(
				"collect episode runtime logs",
			)
		}

		podRecords, parseErr :=
			parseEpisodeTransportLogs(
				pod.name,
				result.Stdout,
				start,
				end,
			)
		if parseErr != nil {
			return empty, parseErr
		}

		records = append(
			records,
			podRecords...,
		)
	}

	sort.SliceStable(
		records,
		func(i, j int) bool {
			if !records[i].
				timestamp.
				Equal(
					records[j].
						timestamp,
				) {

				return records[i].
					timestamp.
					Before(
						records[j].
							timestamp,
					)
			}

			if records[i].pod !=
				records[j].pod {

				return records[i].pod <
					records[j].pod
			}

			return records[i].ordinal <
				records[j].ordinal
		},
	)

	lines :=
		make(
			[]string,
			0,
			len(records),
		)

	for _, record := range records {
		lines = append(
			lines,
			record.raw,
		)
	}

	return episodeLogCollection{Lines: lines, Pods: uids}, nil
}

func (c kubectlEpisodeLogCollector) runtimePods(
	ctx context.Context,
	namespace string,
) ([]episodeRuntimePod, error) {
	result, err :=
		c.runner.Run(
			ctx,
			"get",
			"pods",
			"-n",
			namespace,
			"-l",
			episodeOwnedPodSelector,
			"--output",
			"json",
		)
	if err != nil {
		// Deliberately collapse kubectl diagnostics.
		return nil, fmt.Errorf(
			"discover episode runtime pods",
		)
	}

	var projection episodeLogPodListProjection

	if err :=
		json.Unmarshal(
			result.Stdout,
			&projection,
		); err != nil {

		return nil, fmt.Errorf(
			"decode episode runtime pod projection",
		)
	}

	return runtimePodsOf(projection.Items)
}

// runtimePodsOf selects the pods that run the arena-node container, sorted
// by name, with their identity facts.
func runtimePodsOf(items []episodeLogPodProjection) ([]episodeRuntimePod, error) {
	podSet :=
		make(
			map[string]episodeRuntimePod,
		)

	for _, pod := range items {

		hasRuntime :=
			false

		for _, container := range pod.Spec.Containers {

			if container.Name ==
				episodeRuntimeContainerName {

				hasRuntime = true
				break
			}
		}

		if !hasRuntime {
			continue
		}

		if pod.Metadata.Name == "" ||
			strings.TrimSpace(
				pod.Metadata.Name,
			) != pod.Metadata.Name {

			return nil, fmt.Errorf(
				"episode runtime pod projection contains invalid name",
			)
		}

		runtime := episodeRuntimePod{
			name:    pod.Metadata.Name,
			uid:     pod.Metadata.UID,
			created: pod.Metadata.CreationTimestamp,
		}
		for _, status := range pod.Status.ContainerStatuses {
			if status.Name == episodeRuntimeContainerName && status.State.Running != nil {
				runtime.runningSince = status.State.Running.StartedAt
			}
		}

		podSet[pod.Metadata.Name] =
			runtime
	}

	pods :=
		make(
			[]episodeRuntimePod,
			0,
			len(podSet),
		)

	for _, pod := range podSet {
		pods = append(
			pods,
			pod,
		)
	}

	sort.Slice(
		pods,
		func(i, j int) bool { return pods[i].name < pods[j].name },
	)

	return pods, nil
}

// RuntimePodUIDs returns the UIDs of the runtime (arena-node) pods among raw
// Kubernetes objects, such as one in-window snapshot. ok is false when a
// runtime pod carries no UID or an object is not decodable, so its identity
// cannot be tracked.
func RuntimePodUIDs(objects []EpisodeKubernetesObject) (uids []string, ok bool) {
	items := make([]episodeLogPodProjection, 0, len(objects))
	for _, o := range objects {
		var pod episodeLogPodProjection
		if err := json.Unmarshal(o.JSON, &pod); err != nil {
			return nil, false
		}
		if pod.Kind == "Pod" {
			items = append(items, pod)
		}
	}
	pods, err := runtimePodsOf(items)
	if err != nil {
		return nil, false
	}
	for _, pod := range pods {
		if pod.uid == "" {
			return nil, false
		}
		uids = append(uids, pod.uid)
	}
	sort.Strings(uids)

	return uids, true
}

func parseEpisodeTransportLogs(
	pod string,
	raw []byte,
	start time.Time,
	end time.Time,
) ([]episodeTransportLogRecord, error) {
	lines :=
		strings.Split(
			string(raw),
			"\n",
		)

	records :=
		make(
			[]episodeTransportLogRecord,
			0,
			len(lines),
		)

	ordinal :=
		0

	for _, line := range lines {
		if line == "" {
			continue
		}

		separator :=
			strings.IndexByte(
				line,
				' ',
			)

		if separator <= 0 ||
			separator ==
				len(line)-1 {

			return nil, fmt.Errorf(
				"episode runtime log transport line is malformed",
			)
		}

		timestampRaw :=
			line[:separator]

		applicationRaw :=
			line[separator+1:]

		at, err :=
			time.Parse(
				time.RFC3339Nano,
				timestampRaw,
			)
		if err != nil {
			return nil, fmt.Errorf(
				"episode runtime log transport timestamp is invalid",
			)
		}

		if at.Before(start) ||
			at.After(end) {

			continue
		}

		records = append(
			records,
			episodeTransportLogRecord{
				timestamp: at,

				pod: pod,

				ordinal: ordinal,

				raw: applicationRaw,
			},
		)

		ordinal++
	}

	return records, nil
}
