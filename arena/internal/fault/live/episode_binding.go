package live

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"regexp"
	"sort"
	"time"

	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/intervention"
	"github.com/psekashyap/odys/arena/internal/kubectl"
)

// BoundWorld is the late binding of every episode-scoped target to the one
// episode world that now exists. It is evaluator/intervention material: it
// never reaches a BrainView, a log line or the archive.
type BoundWorld struct {
	// Namespace is the episode namespace the world was materialized into.
	Namespace string
	// Calls maps each world service to its private call slot -> callee
	// service mapping (the world's slot ground truth). It is what lets the
	// in-world callers of a service be observed.
	Calls map[string]map[string]string
	// Routes maps each world service to its private routing slot -> ordered
	// target services (the world's slot ground truth: a front door's
	// round-robin routing). A routed call is observed per target index, so the
	// requests a router sends a service are in-world calls of that service too.
	Routes map[string]map[string][]string
	// Datastores maps each world service to its private datastore slot ->
	// datastore resource mapping. It is what resolves an episode datastore
	// target (service, dN) to the one datastore it names, and finds every
	// in-world user of that datastore.
	Datastores map[string]map[string]string
	// ContentionReachable is, per PostgreSQL datastore, whether the world's
	// own admitted traffic statically reaches an ordinary contention-row
	// update of it (worldgen.ContentionReachable). A PostgreSQL datastore
	// absent from it, or not reachable, has no workload path and cannot be an
	// episode target. It is eligibility only: whether the effect occurred is
	// decided solely by the episode's observed workload.
	ContentionReachable map[string]bool
	// DatastoreAddresses are the cluster IPs of the world's datastore
	// Services, read by the live-world control plane after materialization
	// (the fault kubectl adapter has no Service surface). A datastore absent
	// here cannot be reached, and a target on it fails closed.
	DatastoreAddresses map[string]string
}

var namespacePattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)

// maxRouteTargets bounds a routing slot's targets: the arena-node registry
// records route/r<N>/<i> for target indexes 0..999 only.
const maxRouteTargets = 1000

// episodeRouteSlotPattern is a world service's routing slot (r<N>).
var episodeRouteSlotPattern = regexp.MustCompile(`^r[0-9]{1,3}$`)

// ErrEpisodeBinding reports an unusable or conflicting episode binding.
var ErrEpisodeBinding = errors.New("live: episode binding")

// callerSlot is one observed workload path of one in-world service: a call
// slot whose callee is the observed service, a routing slot whose target at
// index target is the observed service, or a datastore slot whose datastore
// is the observed one.
type callerSlot struct {
	service string
	slot    string
	// target is the routing slot's target index (r<N> only; 0 otherwise).
	target int
}

// path is the registry observation path of the slot.
func (c callerSlot) path() string {
	switch c.slot[0] {
	case 'd':
		return "update/" + c.slot
	case 'r':
		return fmt.Sprintf("route/%s/%d", c.slot, c.target)
	}

	return "call/" + c.slot
}

// episodeBinding is the immutable bound form of a BoundWorld.
type episodeBinding struct {
	namespace string
	// callers maps a callee service to every (caller, slot) that calls it,
	// sorted, so observation order is deterministic.
	callers map[string][]callerSlot
	// routers maps a routed-to service to every (router, routing slot,
	// target index) that routes to it, sorted.
	routers map[string][]callerSlot
	// datastores is service -> datastore slot -> datastore resource.
	datastores map[string]map[string]string
	// users maps a datastore resource to every (service, slot) that uses it.
	users     map[string][]callerSlot
	reachable map[string]bool
	addresses map[string]string
}

func (b *episodeBinding) callersOf(service string) []callerSlot {
	return append([]callerSlot(nil), b.callers[service]...)
}

// inboundOf is every observed in-world path into a service: its callers'
// call slots, then its routers' routing slot targets. A service-scoped
// mutation (F1, F6) is felt by both: a front door routes most of the world's
// traffic to its first tier, often to a service with few or no call-slot
// callers (F01 ep-8f2a8ab6a329a4bcdfb5: the crash failed a routed front-door
// request while the one call-slot caller made no call during the outage).
func (b *episodeBinding) inboundOf(service string) []callerSlot {
	return append(b.callersOf(service), b.routers[service]...)
}

func (b *episodeBinding) usersOf(datastore string) []callerSlot {
	return append([]callerSlot(nil), b.users[datastore]...)
}

// BindEpisode binds every episode-scoped target to the materialized episode
// world. It is called once the world exists (after MATERIALIZED, before any
// fault is resolved). Binding again to the identical world is a no-op; any
// other rebinding is refused, so one resolver can never act on two worlds.
//
// Once bound, the resolver is in episode mode: no qualification probe is ever
// driven or read again, so an effect can only be evidenced by the episode's
// own workload.
func (r *Resolver) BindEpisode(w BoundWorld) error {
	if !namespacePattern.MatchString(w.Namespace) {
		return fmt.Errorf("%w: namespace is not a Kubernetes namespace name", ErrEpisodeBinding)
	}

	callers := map[string][]callerSlot{}
	for caller, calls := range w.Calls {
		if !episodeServicePattern.MatchString(caller) {
			return fmt.Errorf("%w: service %q is not a world service name", ErrEpisodeBinding, caller)
		}
		for slot, callee := range calls {
			if !episodeSlotPattern.MatchString(slot) || slot[0] != 'c' {
				return fmt.Errorf("%w: service %q has a call slot %q outside c<N>", ErrEpisodeBinding, caller, slot)
			}
			// Asynchronous publishes name a queue, not a service; they are
			// never a synchronous call path to a service.
			if !episodeServicePattern.MatchString(callee) {
				continue
			}
			callers[callee] = append(callers[callee], callerSlot{service: caller, slot: slot})
		}
	}
	routers := map[string][]callerSlot{}
	for router, routes := range w.Routes {
		if !episodeServicePattern.MatchString(router) {
			return fmt.Errorf("%w: service %q is not a world service name", ErrEpisodeBinding, router)
		}
		for slot, targets := range routes {
			if !episodeRouteSlotPattern.MatchString(slot) || len(targets) == 0 || len(targets) > maxRouteTargets {
				return fmt.Errorf("%w: service %q has a routing slot %q outside r<N> with 1..%d targets", ErrEpisodeBinding, router, slot, maxRouteTargets)
			}
			for i, target := range targets {
				if !episodeServicePattern.MatchString(target) {
					return fmt.Errorf("%w: service %q routing slot %q names %q, not a world service", ErrEpisodeBinding, router, slot, target)
				}
				routers[target] = append(routers[target], callerSlot{service: router, slot: slot, target: i})
			}
		}
	}
	datastores := map[string]map[string]string{}
	users := map[string][]callerSlot{}
	for service, slots := range w.Datastores {
		if !episodeServicePattern.MatchString(service) {
			return fmt.Errorf("%w: service %q is not a world service name", ErrEpisodeBinding, service)
		}
		datastores[service] = map[string]string{}
		for slot, ds := range slots {
			if !episodeSlotPattern.MatchString(slot) || slot[0] != 'd' || !episodeServicePattern.MatchString(ds) {
				return fmt.Errorf("%w: service %q has a datastore slot %q -> %q outside d<N> -> datastore", ErrEpisodeBinding, service, slot, ds)
			}
			datastores[service][slot] = ds
			users[ds] = append(users[ds], callerSlot{service: service, slot: slot})
		}
	}
	reachable := map[string]bool{}
	for ds, ok := range w.ContentionReachable {
		if !episodeServicePattern.MatchString(ds) {
			return fmt.Errorf("%w: invalid contention eligibility for %q", ErrEpisodeBinding, ds)
		}
		reachable[ds] = ok
	}
	for _, m := range []map[string][]callerSlot{callers, routers, users} {
		for k := range m {
			sort.Slice(m[k], func(i, j int) bool {
				a, b := m[k][i], m[k][j]
				if a.service != b.service {
					return a.service < b.service
				}
				if slotNumber(a.slot) != slotNumber(b.slot) {
					return slotNumber(a.slot) < slotNumber(b.slot)
				}

				return a.target < b.target
			})
		}
	}
	addresses := map[string]string{}
	for ds, ip := range w.DatastoreAddresses {
		parsed := net.ParseIP(ip)
		if !episodeServicePattern.MatchString(ds) || parsed == nil {
			return fmt.Errorf("%w: invalid address for datastore %q", ErrEpisodeBinding, ds)
		}
		addresses[ds] = parsed.String()
	}
	bound := &episodeBinding{namespace: w.Namespace, callers: callers, routers: routers, datastores: datastores, users: users,
		reachable: reachable, addresses: addresses}

	r.mu.Lock()
	defer r.mu.Unlock()

	if r.episode != nil {
		if r.episode.namespace == bound.namespace && sameCallers(r.episode.callers, bound.callers) &&
			sameCallers(r.episode.routers, bound.routers) &&
			sameCallers(r.episode.users, bound.users) && sameFlags(r.episode.reachable, bound.reachable) &&
			sameStrings(r.episode.addresses, bound.addresses) {
			return nil
		}

		return fmt.Errorf("%w: the resolver is already bound to another episode world", ErrEpisodeBinding)
	}
	r.episode = bound

	return nil
}

func slotNumber(slot string) int {
	n := 0
	for _, c := range slot[1:] {
		n = n*10 + int(c-'0')
	}

	return n
}

func sameCallers(a, b map[string][]callerSlot) bool {
	if len(a) != len(b) {
		return false
	}
	for k, av := range a {
		bv, ok := b[k]
		if !ok || len(av) != len(bv) {
			return false
		}
		for i := range av {
			if av[i] != bv[i] {
				return false
			}
		}
	}

	return true
}

func sameFlags(a, b map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}

	return true
}

func sameStrings(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}

	return true
}

// boundEpisode returns the episode binding, or nil in qualification mode.
func (r *Resolver) boundEpisode() *episodeBinding {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.episode
}

// Resolution is one auditable late binding of an episode-scoped target: which
// pod of which service in which namespace a mutation was pointed at, chosen
// from how many candidates. It is evaluator/intervention material and is
// never Brain-visible.
type Resolution struct {
	Ref       provider.Ref
	Key       provider.MutationKey
	Namespace string
	Service   string
	// Datastore is the resolved datastore resource of a datastore target.
	Datastore  string
	Pod        string
	PodUID     string
	Candidates int
	At         time.Time
}

func (r *Resolver) recordResolution(res Resolution) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.resolutions = append(r.resolutions, res)
}

// Resolutions returns every late binding made so far, in order.
func (r *Resolver) Resolutions() []Resolution {
	r.mu.Lock()
	defer r.mu.Unlock()

	return append([]Resolution(nil), r.resolutions...)
}

// selectPod is the deterministic late-binding rule for a pod-scoped mutation:
// among the service's Ready, non-terminating pods, the one with the lowest
// name. No Ready pod fails closed.
func selectPod(pods []kubectl.Pod) (kubectl.Pod, int, bool) {
	var ready []kubectl.Pod
	for _, p := range pods {
		if p.Ready && !p.Terminating {
			ready = append(ready, p)
		}
	}
	if len(ready) == 0 {
		return kubectl.Pod{}, 0, false
	}
	sort.Slice(ready, func(i, j int) bool { return ready[i].Name < ready[j].Name })

	return ready[0], len(ready), true
}

// execControl runs one arena-node control action inside one pod and decodes
// its typed response. An unreadable response means the pod, kubectl or the
// listener is unreachable; nothing more specific is surfaced.
func execControl(ctx context.Context, kube *kubectl.Adapter, ref provider.Ref, namespace, pod, container, action string, body any) (intervention.Response, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return intervention.Response{}, err
	}

	out, execErr := kube.ExecIn(ctx, namespace, pod, container, controlBinary, "control", action, string(raw))
	if ctx.Err() != nil {
		return intervention.Response{}, ctx.Err()
	}

	var resp intervention.Response
	if jerr := json.Unmarshal(trimJSON(out), &resp); jerr != nil {
		_ = execErr

		return intervention.Response{}, &provider.Error{Kind: provider.ErrorUnreachable, Ref: ref, Detail: "runtime control is disabled or the pod is unreachable"}
	}

	return resp, nil
}

// workloadObserver answers Sample from the episode's own workload, read
// passively from the arena-node runtime registries of the observed services:
//
//   - for a service-scoped mutation (F1, F6), every synchronous call an
//     in-world caller made to the service in the window, on a call slot or
//     routed to it by a routing slot (inboundOf), and those that failed;
//   - for a datastore-scoped mutation (F4), every contention-row update an
//     in-world user of the datastore started in the window, and those that
//     waited at least intervention.LockWaitThreshold (including updates still
//     waiting when observed).
//
// Nothing here drives traffic, issues a query or creates a contender.
type workloadObserver struct {
	ref       provider.Ref
	kube      *kubectl.Adapter
	namespace string
	container string
	callers   []callerSlot
}

func (o workloadObserver) unreachable(detail string) error {
	return &provider.Error{Kind: provider.ErrorUnreachable, Ref: o.ref, Detail: detail}
}

// sample sums the callers' counters. It fails closed: a service with no
// observable caller, a caller with no Ready pod, or any unreadable caller
// makes the whole window unverifiable, never a smaller count.
func (o workloadObserver) sample(ctx context.Context, from, to time.Time) (provider.Sample, error) {
	if !to.After(from) {
		return provider.Sample{}, fmt.Errorf("sample window must be non-empty")
	}
	if len(o.callers) == 0 {
		return provider.Sample{}, o.unreachable("the target has no in-world workload that can be observed")
	}

	var s provider.Sample
	pods := map[string][]string{}
	for _, c := range o.callers {
		names, ok := pods[c.service]
		if !ok {
			var err error
			if names, err = o.readyPods(ctx, c.service); err != nil {
				return provider.Sample{}, err
			}
			pods[c.service] = names
		}
		for _, pod := range names {
			resp, err := execControl(ctx, o.kube, o.ref, o.namespace, pod, o.container, intervention.ActionObserve,
				intervention.ObserveRequest{Path: c.path(), From: from, To: to})
			if err != nil {
				return provider.Sample{}, err
			}
			if resp.Error != nil || resp.Observation == nil {
				return provider.Sample{}, o.unreachable("a caller did not report its call counters")
			}
			s.Exercised += resp.Observation.Exercised
			s.Affected += resp.Observation.Failed
		}
	}

	return s, nil
}

// readyPods are the caller's Ready, non-terminating pods. A caller with none
// cannot report, so the window is unverifiable.
func (o workloadObserver) readyPods(ctx context.Context, service string) ([]string, error) {
	d, err := o.kube.GetDeployment(ctx, o.namespace, service)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}

		return nil, o.unreachable("kubernetes unreachable")
	}
	list, err := o.kube.ListPods(ctx, o.namespace, d.Selector)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}

		return nil, o.unreachable("kubernetes unreachable")
	}

	var names []string
	for _, p := range list {
		if p.Ready && !p.Terminating {
			names = append(names, p.Name)
		}
	}
	if len(names) == 0 {
		return nil, o.unreachable("a caller has no ready pod to report its calls")
	}

	return names, nil
}

// errNoEpisodeEvidence is returned by every Sample that, once the resolver is
// bound to an episode, would otherwise read the qualification probe ledger.
func errNoEpisodeEvidence(ref provider.Ref) error {
	return &provider.Error{Kind: provider.ErrorUnreachable, Ref: ref, Detail: "no episode workload evidence path for this target"}
}
