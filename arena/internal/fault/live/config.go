// Package live wires the real provider.Handle implementations used by the
// F1-F6 qualification harnesses: the shared kubectl adapter (F1, F6), the
// arena-node runtime control command run through kubectl exec (F2, F3, F5),
// and the narrow row-lock capability on the existing pgx backend (F4).
//
// It adds no client stack of its own. Operator configuration names targets by
// opaque Ref; every private detail (namespace, pod, datastore slot, image
// variants, the name of the environment variable holding a DSN) lives only in
// the operator's configuration file, never in a Ref, handle or journal.
package live

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

// Operator environment contract for the live (Gate A) entry points.
const (
	EnvTargets     = "ARENA_QUALIFY_TARGETS"      // path to the targets JSON file
	EnvKubeContext = "ARENA_QUALIFY_KUBE_CONTEXT" // explicit kubectl context (required)
	EnvKubectl     = "ARENA_QUALIFY_KUBECTL"      // optional kubectl binary
)

// ErrNotConfigured is returned when the operator has not supplied live
// configuration. It is the only condition on which a live entry point may
// skip.
var ErrNotConfigured = errors.New("live qualification is not configured")

// ScopeEpisode marks a target as a logical target of the episode world.
//
// A fixed target (Scope "") names literal Kubernetes objects: its Namespace,
// Deployment and, for F1, exact Pod are what Gate A qualification acts on.
// An episode target names only stable logical identity: Deployment is the
// world service (for example svc-003) and, where the actuator needs one,
// Slot is the service-local datastore slot. The namespace does not exist
// until the episode world is materialized, so it is bound late
// (Resolver.BindEpisode), and a pod is resolved inside that namespace at each
// use, after DEPLOY/READY. An episode target never carries a probe URL: its
// effect evidence comes only from the episode's own workload.
const ScopeEpisode = "episode"

// Target is one operator-declared provider target.
type Target struct {
	Kind provider.Kind `json:"kind"`
	// Scope is "" for a fixed target or ScopeEpisode.
	Scope string `json:"scope,omitempty"`

	// Kubernetes / arena-node targets.
	Namespace  string `json:"namespace,omitempty"`
	Deployment string `json:"deployment,omitempty"`
	Container  string `json:"container,omitempty"`
	// Pod is the exact intended pod: the crash target (F1) and the pod whose
	// arena-node runtime is controlled (F2, F3, F5). For runtime-control
	// targets it may be left empty when Deployment names a single-replica
	// workload: the sole Ready pod is then resolved at each use, so a rollout
	// never leaves a stale pod name behind.
	Pod string `json:"pod,omitempty"`
	// EnableRuntimeControl is the operator's explicit opt-in for the
	// qualification setup to enable ARENA_RUNTIME_CONTROL on this workload
	// (idempotently, journaling and later restoring the original setting).
	// Without it, a workload whose control listener is disabled makes F2, F3
	// and F5 fail as unreachable; it never silently succeeds.
	EnableRuntimeControl bool `json:"enable_runtime_control,omitempty"`
	// Slot is the local datastore slot (dN) targeted by F5.
	Slot string `json:"slot,omitempty"`
	// BadImages maps a bad_variant number to a registered bad image (F6).
	BadImages map[string]string `json:"bad_images,omitempty"`
	// BadDeploy is the F6 (F-BAD-DEPLOY) identity binding (baddeploy.go). With it
	// the image swap runs the strict, digest-verified path.
	BadDeploy *BadDeployBinding `json:"bad_deploy,omitempty"`

	// ProbeURL is an ordinary business endpoint the qualification drives.
	ProbeURL string `json:"probe_url,omitempty"`
	// SlowAfterMs marks a probe slower than this as degraded.
	SlowAfterMs int64 `json:"slow_after_ms,omitempty"`

	// Topic is the Kafka topic a kafka target's fetch pause applies to. It is
	// a plain topic name, never a broker address or credential.
	Topic string `json:"topic,omitempty"`

	// PostgresDSNEnv names the environment variable holding the DSN. The DSN
	// itself is never written to configuration.
	PostgresDSNEnv string `json:"postgres_dsn_env,omitempty"`

	// ReplacementTimeoutSec bounds F1 replacement verification.
	ReplacementTimeoutSec int `json:"replacement_timeout_sec,omitempty"`
}

// Config is the operator's live qualification configuration.
type Config struct {
	// QualificationAttemptID is set only by the production Gate-A wrapper.
	// It replaces the legacy ep-qualify key so restoration names the exact attempt.
	QualificationAttemptID string                  `json:"qualification_attempt_id,omitempty"`
	Targets                map[provider.Ref]Target `json:"targets"`
	// Qualify maps an exact actuator ID to the target Ref it runs against.
	Qualify map[string]provider.Ref `json:"qualify"`
	// Params overrides an actuator's default fault parameters.
	Params map[string]map[string]int64 `json:"params,omitempty"`
	// PhaseSec is how long traffic is driven per observation phase.
	PhaseSec int `json:"phase_sec,omitempty"`
	// Episode is the optional Gate-B episode section. Gate A ignores it.
	Episode *EpisodeConfig `json:"episode,omitempty"`
}

// LoadConfig strictly decodes and validates the configuration.
func LoadConfig(r io.Reader) (Config, error) {
	var c Config
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return Config{}, fmt.Errorf("decode live config: %w", err)
	}
	if dec.More() {
		return Config{}, errors.New("decode live config: trailing content")
	}

	return c, c.Validate()
}

func (c Config) Validate() error {
	if c.QualificationAttemptID != "" && (!regexp.MustCompile(`^gatea-[0-9a-f]{64}$`).MatchString(c.QualificationAttemptID) || c.Episode != nil) {
		return errors.New("qualification_attempt_id must be an exact Gate-A rung identity and never an episode override")
	}
	for ref, t := range c.Targets {
		if err := provider.ValidateRef(ref); err != nil {
			return err
		}
		if err := t.validate(); err != nil {
			return fmt.Errorf("target %q: %w", ref, err)
		}
	}
	for id, ref := range c.Qualify {
		t, ok := c.Targets[ref]
		if !ok {
			return fmt.Errorf("qualify %s: unknown target %q", id, ref)
		}
		// Gate A qualifies an exact, already existing target. A late-bound
		// episode target has no namespace or pod until an episode binds it,
		// so it can never stand in for one.
		if t.Scope == ScopeEpisode {
			return fmt.Errorf("qualify %s: target %q is episode-scoped; qualification needs a fixed target", id, ref)
		}
	}
	if err := c.validateGateABadDeploy(); err != nil {
		return err
	}
	if c.PhaseSec < 0 || c.PhaseSec > 600 {
		return errors.New("phase_sec must be in 0..600")
	}
	if err := c.Episode.validate(c.Targets); err != nil {
		return err
	}

	return nil
}

func (t Target) validate() error {
	if !t.Kind.Valid() {
		return errors.New("invalid kind")
	}
	if err := t.BadDeploy.validate(t); err != nil {
		return err
	}
	switch t.Scope {
	case "":
	case ScopeEpisode:
		return t.validateEpisode()
	default:
		return fmt.Errorf("unknown scope %q", t.Scope)
	}
	switch t.Kind {
	case provider.KindPostgreSQL:
		if t.PostgresDSNEnv == "" || strings.ContainsAny(t.PostgresDSNEnv, ":@=/ ") {
			return errors.New("postgres_dsn_env must name an environment variable, never a DSN")
		}
	case actuator.KindKafka:
		if t.Topic == "" || strings.ContainsAny(t.Topic, ":@=/? ") {
			return errors.New("kafka target needs a topic name, never an address or credential")
		}
		if t.Namespace == "" || (t.Pod == "" && t.Deployment == "") || t.Container == "" {
			return errors.New("kafka target needs namespace, container and the pod or deployment running the consumer")
		}
		if t.EnableRuntimeControl && t.Deployment == "" {
			return errors.New("enable_runtime_control needs the deployment to configure")
		}
	case provider.KindKubernetes:
		if t.Namespace == "" || t.Deployment == "" || t.Container == "" {
			return errors.New("kubernetes target needs namespace, deployment and container")
		}
	default:
		if t.Namespace == "" || (t.Pod == "" && t.Deployment == "") || t.Container == "" {
			return errors.New("runtime-control target needs namespace, container and a pod or deployment")
		}
		if t.EnableRuntimeControl && t.Deployment == "" {
			return errors.New("enable_runtime_control needs the deployment to configure")
		}
	}
	if t.Slot != "" && (len(t.Slot) < 2 || (t.Slot[0] != 'd' && t.Slot[0] != 'q')) {
		return errors.New("slot must be a local datastore slot dN or queue slot qN")
	}
	for k, img := range t.BadImages {
		if _, err := strconv.Atoi(k); err != nil || img == "" {
			return errors.New("bad_images maps a variant number to an image")
		}
	}

	return nil
}

// episodeKinds are the provider kinds whose actuators have an effect
// observation path in the episode's own workload: the arena-node runtime
// registry counts the requests (F2, F3) or the datastore operations (F5) that
// reached the targeted pod, the in-world callers of a service count the calls
// they made to it (F1, F6), and the users of a PostgreSQL datastore count the
// contention-row updates they started and how long each waited (F4).
//
// The provider actuators have the same in-process evidence path: the
// arena-node registry of the targeted pod counts the RabbitMQ deliveries its
// handler delayed and the MinIO datastore operations it delayed, and the
// Kafka fetch pause counts the consumer polls it held, all driven by the
// episode's own workload.
var episodeKinds = map[provider.Kind]bool{
	provider.KindKubernetes:      true,
	actuator.KindWorkloadControl: true,
	provider.KindRedis:           true,
	provider.KindPostgreSQL:      true,
	actuator.KindKafka:           true,
	actuator.KindRabbitMQ:        true,
	actuator.KindMinIO:           true,
}

func (t Target) validateEpisode() error {
	if !episodeKinds[t.Kind] {
		return fmt.Errorf("kind %q has no episode workload evidence path and cannot be episode-scoped", t.Kind)
	}
	if t.Namespace != "" || t.Pod != "" {
		return errors.New("an episode target names no namespace or pod: both are bound to the episode world at run time")
	}
	if !episodeServicePattern.MatchString(t.Deployment) || t.Container == "" {
		return errors.New("an episode target needs the world service as deployment, and the container")
	}
	if t.EnableRuntimeControl {
		return errors.New("an episode target never reconfigures its workload: generated worlds carry runtime control")
	}
	if t.ProbeURL != "" || t.SlowAfterMs != 0 {
		return errors.New("an episode target has no qualification probe: its evidence is the episode workload")
	}
	if t.PostgresDSNEnv != "" {
		return errors.New("an episode target carries no datastore or broker connection")
	}
	// A Kafka episode target names the world topic its consumer's fetch pause
	// applies to: a plain topic name from the generated world, never a broker
	// address or credential. No other kind carries a topic.
	if t.Kind == actuator.KindKafka {
		if t.Topic == "" || strings.ContainsAny(t.Topic, ":@=/? ") {
			return errors.New("an episode kafka target needs the world topic name, never an address or credential")
		}
	} else if t.Topic != "" {
		return errors.New("an episode target carries no datastore or broker connection")
	}
	if (t.Kind == provider.KindRedis || t.Kind == provider.KindPostgreSQL || t.Kind == actuator.KindMinIO) && (len(t.Slot) < 2 || t.Slot[0] != 'd') {
		return errors.New("an episode datastore target needs the service's local datastore slot dN")
	}
	if t.Kind == actuator.KindRabbitMQ && (len(t.Slot) < 2 || t.Slot[0] != 'q') {
		return errors.New("an episode rabbitmq target needs the consuming service's local queue slot qN")
	}
	if t.Slot != "" && !episodeSlotPattern.MatchString(t.Slot) {
		return errors.New("slot must be a local slot cN, qN or dN")
	}
	for k, img := range t.BadImages {
		if _, err := strconv.Atoi(k); err != nil || img == "" {
			return errors.New("bad_images maps a variant number to an image")
		}
	}
	if t.ReplacementTimeoutSec < 0 {
		return errors.New("replacement_timeout_sec must not be negative")
	}

	return nil
}

// LoadConfigFromEnv reads the file named by EnvTargets. It returns
// ErrNotConfigured when the operator supplied nothing.
func LoadConfigFromEnv(getenv func(string) string) (Config, error) {
	path := getenv(EnvTargets)
	if path == "" {
		return Config{}, ErrNotConfigured
	}
	if getenv(EnvKubeContext) == "" {
		return Config{}, fmt.Errorf("%w: %s is required (an explicit kubectl context)", ErrNotConfigured, EnvKubeContext)
	}

	f, err := os.Open(path)
	if err != nil {
		return Config{}, fmt.Errorf("open live config: %w", err)
	}
	defer f.Close()

	return LoadConfig(f)
}

func (c Config) phase() time.Duration {
	if c.PhaseSec <= 0 {
		return 5 * time.Second
	}

	return time.Duration(c.PhaseSec) * time.Second
}
