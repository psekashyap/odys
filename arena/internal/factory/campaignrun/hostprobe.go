package campaignrun

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory/canary"
	"github.com/psekashyap/odys/arena/internal/kubectl"
	"github.com/psekashyap/odys/arena/internal/liveworld"
)

// HostProbeConfig configures the production read-only observer.
type HostProbeConfig struct {
	KubeContext             string            `json:"kube_context"`
	WorldNamespaceRE        string            `json:"world_namespace_regex"`
	Nodes                   []string          `json:"nodes"`
	SourceRoot              string            `json:"source_root"`
	SourceManifestPath      string            `json:"source_manifest_path"`
	ArenaGatePath           string            `json:"arena_gate_path"`
	ArenaCtlPath            string            `json:"arena_ctl_path"`
	RuntimeImageRef         string            `json:"runtime_image_ref"`
	FrozenDatasetDirs       map[string]string `json:"frozen_dataset_dirs"`
	OldCampaignPausedMarker string            `json:"old_campaign_paused_marker"`
	OldCampaignDir          string            `json:"old_campaign_dir"`
	PrometheusURL           string            `json:"prometheus_url"`
	DiskPath                string            `json:"disk_path"`
	ProtectedRoots          []string          `json:"protected_roots"`
}

// HostProbe is the production Observer. Every action is a read: kubectl
// get (internal/kubectl), the kind-node reads of internal/liveworld, /proc
// and /sys reads, statfs, file hashing and one HTTP GET of Prometheus'
// readiness endpoint. It runs no process of its own and has no code path
// that writes a sysctl, a cluster object or a file.
type HostProbe struct {
	Cfg HostProbeConfig
}

const observeTimeout = 60 * time.Second

// Observe makes one read-only observation.
func (p *HostProbe) Observe(ctx context.Context, phase, floors string, _ *canary.Candidate, withRoots bool) Observation {
	o := canary.Observation{At: time.Now().UTC(), Phase: phase, Worlds: []string{}, Terminating: []string{}}
	fail := func(format string, args ...any) { o.Errors = append(o.Errors, fmt.Sprintf(format, args...)) }
	readCtx, cancel := context.WithTimeout(ctx, observeTimeout)
	defer cancel()
	re, err := regexp.Compile(p.Cfg.WorldNamespaceRE)
	if err != nil {
		fail("world namespace regex: %v", err)
	} else if worlds, err := liveworld.ListArenaNamespaces(readCtx, p.Cfg.KubeContext, re); err != nil {
		fail("list arena namespaces: %v", err)
	} else {
		for _, ns := range worlds {
			o.Worlds = append(o.Worlds, ns.Name)
			if ns.Terminating {
				o.Terminating = append(o.Terminating, ns.Name)
			}
		}
	}
	if phase != PhaseNameInit {
		if sum, _, err := sha256File(p.Cfg.SourceManifestPath); err != nil {
			fail("source manifest: %v", err)
		} else {
			o.SourceManifestSHA256 = sum
			if bad := p.verifySource(); bad != "" {
				o.SourceManifestSHA256 = "MUTATED:" + bad
			}
		}
		if o.ArenaGateSHA256, _, err = sha256File(p.Cfg.ArenaGatePath); err != nil {
			fail("arena-gate: %v", err)
		}
		if o.ArenaCtlSHA256, _, err = sha256File(p.Cfg.ArenaCtlPath); err != nil {
			fail("arena-ctl: %v", err)
		}
		if id, err := liveworld.RuntimeImageID(readCtx, p.Cfg.RuntimeImageRef); err != nil {
			fail("runtime image: %v", err)
		} else {
			o.RuntimeImageID = id
		}
		o.FrozenDatasets = map[string]map[string]string{}
		for name, dir := range p.Cfg.FrozenDatasetDirs {
			files := map[string]string{}
			err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
				if err != nil || d.IsDir() {
					return err
				}
				rel, _ := filepath.Rel(dir, path)
				sum, _, err := sha256File(path)
				files[rel] = sum

				return err
			})
			if err != nil {
				fail("frozen dataset %s: %v", name, err)
			}
			o.FrozenDatasets[name] = files
		}
		if _, err := os.Stat(p.Cfg.OldCampaignPausedMarker); err == nil {
			o.OldCampaignPaused = true
		}
	}
	obs := Observation{}
	o.OldSupervisorRunning, o.OtherArenaGateRunning, obs.OtherControllers = p.scanProcesses()
	obs.Canary = o
	if floors != "" {
		h := p.host(readCtx)
		obs.Host = &h
	}
	if withRoots {
		obs.ProtectedRoots = map[string]string{}
		for _, r := range p.Cfg.ProtectedRoots {
			d, err := treeDigest(r)
			if err != nil {
				d = "UNREADABLE:" + err.Error()
			}
			obs.ProtectedRoots[r] = d
		}
	}

	return obs
}

func (p *HostProbe) verifySource() string {
	f, err := os.Open(p.Cfg.SourceManifestPath)
	if err != nil {
		return "unreadable manifest"
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		fields := strings.SplitN(sc.Text(), "  ", 2)
		if len(fields) != 2 {
			return "malformed manifest line"
		}
		got, _, err := sha256File(filepath.Join(p.Cfg.SourceRoot, fields[1]))
		if err != nil || got != fields[0] {
			return fields[1]
		}
	}

	return ""
}

// scanProcesses identifies processes by argv[0] basename and argv[1], so a
// log follower of an "arena-gate-run.log" is never mistaken for a gate.
func (p *HostProbe) scanProcesses() (oldSupervisor, gate bool, others []string) {
	entries, _ := os.ReadDir("/proc")
	self := os.Getpid()
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == self {
			continue
		}
		raw, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		if err != nil || len(raw) == 0 {
			continue
		}
		argv := strings.Split(strings.TrimRight(string(raw), "\x00"), "\x00")
		cmd := strings.Join(argv, " ")
		base, sub := filepath.Base(argv[0]), ""
		if len(argv) > 1 {
			sub = argv[1]
		}
		if p.Cfg.OldCampaignDir != "" && strings.Contains(cmd, p.Cfg.OldCampaignDir) &&
			(strings.Contains(cmd, "supervisor") || strings.Contains(cmd, "watchdog")) {
			oldSupervisor = true
		}
		switch {
		case base == "arena-gate" && sub == "run":
			gate = true
		case base == "arena-factory-campaign-run" && (sub == "run" || sub == "resume"),
			base == "arena-factory-canary" && sub == "run",
			base == "arena-factory-production" && ProductionControllerSubcommand(sub):
			others = append(others, fmt.Sprintf("pid %d %s %s", pid, base, sub))
		}
	}
	sort.Strings(others)

	return oldSupervisor, gate, others
}

// ProductionControllerSubcommand reports whether an arena-factory-production
// subcommand runs the production controller: the D7 run/resume and the Day 9
// (LW-1) d9-run, d9-gatea and d9-resume. Every process scan that bounds the
// controller count uses it, so a D9 controller is never invisible to H07.
func ProductionControllerSubcommand(sub string) bool {
	switch sub {
	case "run", "resume", "d9-run", "d9-gatea", "d9-resume":
		return true
	}

	return false
}

func readInt(path string) (int, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}

	return strconv.Atoi(strings.TrimSpace(string(raw)))
}

func meminfo() (total, avail float64, err error) {
	raw, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, 0, err
	}
	for _, line := range strings.Split(string(raw), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		kb, _ := strconv.ParseFloat(f[1], 64)
		switch f[0] {
		case "MemTotal:":
			total = kb / (1 << 20)
		case "MemAvailable:":
			avail = kb / (1 << 20)
		}
	}

	return total, avail, nil
}

// host is the read-only host and cluster report.
func (p *HostProbe) host(ctx context.Context) HostReport {
	r := HostReport{CPUs: runtime.NumCPU(), DiskPath: p.Cfg.DiskPath, NodeInotify: map[string]int{}, ImageOnNodes: map[string]string{}, Nodes: []NodeStatus{}}
	fail := func(format string, args ...any) { r.Errors = append(r.Errors, fmt.Sprintf(format, args...)) }
	var err error
	if r.MemTotalGiB, r.MemAvailableGiB, err = meminfo(); err != nil {
		fail("meminfo: %v", err)
	}
	var fsst syscall.Statfs_t
	if err := syscall.Statfs(p.Cfg.DiskPath, &fsst); err != nil {
		fail("statfs %s: %v", p.Cfg.DiskPath, err)
	} else {
		bs := float64(fsst.Bsize)
		r.DiskFreeGiB = float64(fsst.Bavail) * bs / (1 << 30)
		if fsst.Blocks > 0 {
			r.DiskUsedPct = 100 * float64(fsst.Blocks-fsst.Bfree) / float64(fsst.Blocks)
		}
	}
	if r.InotifyInstances, err = readInt("/proc/sys/fs/inotify/max_user_instances"); err != nil {
		fail("inotify instances: %v", err)
	}
	if r.InotifyWatches, err = readInt("/proc/sys/fs/inotify/max_user_watches"); err != nil {
		fail("inotify watches: %v", err)
	}
	for _, n := range p.Cfg.Nodes {
		if v, err := liveworld.KindNodeInotifyInstances(ctx, n); err != nil {
			fail("node %s inotify: %v", n, err)
		} else {
			r.NodeInotify[n] = v
		}
		// The authority's runtime image ID is the docker image ID; a kind
		// node's containerd lists it as the image digest (the identity the
		// deploy path's kindRuntimeImagePreparer verifies).
		r.ImageOnNodes[n] = ""
		if d, err := liveworld.KindNodeImageDigest(ctx, n, p.Cfg.RuntimeImageRef); err == nil {
			r.ImageOnNodes[n] = d
		}
	}
	kc := kubectl.ExecRunner{ContextName: p.Cfg.KubeContext, RequireExplicitContext: true}
	if res, err := kc.Run(ctx, "get", "nodes", "-o", "json"); err != nil {
		fail("kubectl get nodes: %v", err)
	} else {
		var list struct {
			Items []struct {
				Metadata struct {
					Name string `json:"name"`
				} `json:"metadata"`
				Status struct {
					Conditions []struct {
						Type   string `json:"type"`
						Status string `json:"status"`
					} `json:"conditions"`
				} `json:"status"`
			} `json:"items"`
		}
		if err := json.Unmarshal(res.Stdout, &list); err != nil {
			fail("decode nodes: %v", err)
		}
		for _, it := range list.Items {
			ns := NodeStatus{Name: it.Metadata.Name, Pressure: []string{}}
			for _, c := range it.Status.Conditions {
				switch {
				case c.Type == "Ready":
					ns.Ready = c.Status == "True"
				case strings.HasSuffix(c.Type, "Pressure") && c.Status == "True":
					ns.Pressure = append(ns.Pressure, c.Type)
				}
			}
			r.Nodes = append(r.Nodes, ns)
		}
	}
	if res, err := kc.Run(ctx, "get", "namespace", "kube-system", "-o", "jsonpath={.metadata.uid}"); err != nil {
		fail("kube-system uid: %v", err)
	} else {
		r.KubeSystemUID = strings.TrimSpace(string(res.Stdout))
	}
	if p.Cfg.PrometheusURL != "" {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(p.Cfg.PrometheusURL, "/")+"/-/ready", nil)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			r.PrometheusReady = resp.StatusCode == http.StatusOK
			resp.Body.Close()
		}
	}

	return r
}

// treeDigest is a metadata digest of a protected root: every entry's
// relative path, type, size, mode and modification time. Any write, create,
// delete, rename or chmod changes it. It reads metadata only.
func treeDigest(root string) (string, error) {
	h := sha256.New()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		fmt.Fprintf(h, "%s\x00%s\x00%d\x00%o\x00%d\n", rel, info.Mode().Type(), info.Size(), info.Mode().Perm(), info.ModTime().UnixNano())

		return nil
	})

	return hex.EncodeToString(h.Sum(nil)), err
}

var _ Observer = (*HostProbe)(nil)
