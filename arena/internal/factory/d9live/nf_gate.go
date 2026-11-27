package d9live

import (
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/production/pilotgate"
)

// NF-GATE (Track B): what a d9-run episode stage hands arena-gate beyond
// the Day 8 gateRunner environment. Every value comes from the sealed run
// configuration the controller was built from (the same file d9-gatea ran
// under); nothing is read from the ambient environment, and each pair is
// always set (empty when unused) so an inherited value never reaches the
// stage.

// providerKinds are the IMPLEMENTED_UNVERIFIED provider target kinds (the
// StageQualifier's provider opt-in rule).
var providerKinds = map[string]bool{"kafka": true, "rabbitmq": true, "minio": true}

// pilotAuthorityEnv is the EnvPilotAuthority / EnvPilotAuthoritySHA256 pair
// of an episode stage: empty when the run configuration's pilot authority
// is byte-identical to the embedded revision-2 anchor (arena-gate loads the
// embedded one), else the pinned path and sha256, re-verified now and
// required to be the plan context's campaign authority.
func (r *StageRunner) pilotAuthorityEnv(p production.SlotPlan) (path, sum string, err error) {
	ref := r.L.Cfg.PilotAuthority
	embedded, err := production.LoadPilot()
	if err != nil {
		return "", "", err
	}
	if ref.SHA256 == embedded.SHA256 {
		return "", "", nil
	}
	if err := ref.Verify(); err != nil {
		return "", "", err
	}
	if ref.SHA256 != p.Context.CampaignAuthoritySHA256 {
		return "", "", fmt.Errorf("pilot authority %s is not the plan context's campaign authority %s", ref.SHA256, p.Context.CampaignAuthoritySHA256)
	}

	return ref.Path, ref.SHA256, nil
}

// episodeOptIns are the episode stage's provider opt-in and PostgreSQL
// route for a fault slot whose (only) target kind is kind.
type episodeOptIns struct {
	// Provider is the provider actuator when the human provider opt-in
	// applies (recorded in the stage GO), else "".
	Provider, Operator string
	PGRoute            string
}

func (r *StageRunner) optIns(p production.SlotPlan, kind string) episodeOptIns {
	cfg := r.L.Cfg
	var o episodeOptIns
	if len(p.FaultIDs) != 1 {
		return o
	}
	if providerKinds[kind] && cfg.GateAPolicy.AllowProviderUnverified && strings.TrimSpace(cfg.Stage.ProviderQualifyOperator) != "" {
		o.Provider, o.Operator = p.FaultIDs[0], cfg.Stage.ProviderQualifyOperator
	}
	if kind == "postgresql" && cfg.EpisodePGRoute == EpisodePGRoutePortForward {
		o.PGRoute = EpisodePGRoutePortForward
	}

	return o
}

// checkEpisodePGRoute refuses an episode stage with a PostgreSQL target
// that would not run over the approved loopback route (F04-ROUTE-1, C10):
// without ARENA_EPISODE_PG_ROUTE arena-gate dials the datastore's ClusterIP,
// which works only through the forbidden host route. The route is set only
// for a single-fault, single-root PostgreSQL slot under the sealed
// episode_pg_route, so any other PostgreSQL episode is refused before its
// run directory exists, never left to fail (or silently succeed) later.
func checkEpisodePGRoute(lc launchConfig, opt episodeOptIns) error {
	for _, root := range lc.Roots {
		if root.Kind != "postgresql" {
			continue
		}
		if len(lc.Roots) != 1 || opt.PGRoute != EpisodePGRoutePortForward {
			return fmt.Errorf("the PostgreSQL episode target %s/%s needs the approved episode_pg_route %q in a single-fault slot (got route %q, %d roots): the ClusterIP path needs the forbidden host route",
				root.Actuator, root.Service, EpisodePGRoutePortForward, opt.PGRoute, len(lc.Roots))
		}
	}

	return nil
}

// checkPilotPGRoute refuses a pilot scope whose authority admits the
// PostgreSQL family while the run configuration approves no episode route
// (F04-ROUTE-1, C10 review MINOR-1): the slot would be refused only after
// its Gate-A had consumed it.
func checkPilotPGRoute(scope Scope, cfg RunConfig, a production.PilotAuthority) error {
	if scope != ScopePilot || cfg.EpisodePGRoute != "" {
		return nil
	}
	for _, x := range a.Actuators {
		if x.PilotAdmitted && x.ActuatorID == "F-PG-LOCK-CONTENTION" {
			return fmt.Errorf("the authority admits F-PG-LOCK-CONTENTION but the run configuration approves no episode_pg_route: its episodes would be refused after their Gate-A")
		}
	}

	return nil
}

// nfGateEnv sets the NF-GATE keys of an episode stage environment (always
// all four; empty when unused).
func (o episodeOptIns) nfGateEnv(env map[string]string, authPath, authSHA string) {
	env[pilotgate.EnvPilotAuthority], env[pilotgate.EnvPilotAuthoritySHA256] = authPath, authSHA
	env[pilotgate.EnvAllowProviderUnverified], env[pilotgate.EnvProviderQualifyOperator] = "", ""
	if o.Provider != "" {
		env[pilotgate.EnvAllowProviderUnverified], env[pilotgate.EnvProviderQualifyOperator] = "true", o.Operator
	}
}

// badDeployAllowKeys are guard v4's bad_deploy_allow keys.
var badDeployAllowKeys = []string{"container", "deployment", "image_digest", "image_reference"}

// EpisodeBadDeploy derives the F-BAD-DEPLOY episode binding from the run
// configuration: the bad image is the human-approved guard allowance
// stage.families["F-BAD-DEPLOY"].bad_deploy_allow.image_reference, its
// variant number, deploy variant, recipe and minimum replicas are the
// family's qual_extra.bad_deploy (the record the Gate-A driver admits), and
// the good image is the pinned runtime image. No allowance: nil (every
// F-BAD-DEPLOY episode is then refused before its Gate-A). An allowance that
// does not yield a valid binding is refused.
func EpisodeBadDeploy(cfg RunConfig) (*production.EpisodeBadDeploy, error) {
	prof, ok := cfg.Stage.Families["F-BAD-DEPLOY"]
	if !ok || prof.BadDeployAllow == nil {
		return nil, nil
	}
	bad := func(format string, args ...any) (*production.EpisodeBadDeploy, error) {
		return nil, fmt.Errorf("stage.families.F-BAD-DEPLOY: %s", fmt.Sprintf(format, args...))
	}
	allow := prof.BadDeployAllow
	keys := make([]string, 0, len(allow))
	for k := range allow {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if strings.Join(keys, ",") != strings.Join(badDeployAllowKeys, ",") {
		return bad("bad_deploy_allow keys %v, want exactly %v", keys, badDeployAllowKeys)
	}
	rt := cfg.Runtime
	if allow["container"] != "arena-node" || allow["image_reference"] != rt.ArenaImageRepository+"@"+allow["image_digest"] || allow["image_digest"] == rt.ArenaImageDigest {
		return bad("bad_deploy_allow %v is not an arena-node image of the runtime repository at another digest", allow)
	}
	qe, ok := prof.QualExtra["bad_deploy"].(map[string]any)
	if !ok {
		return bad("qual_extra.bad_deploy (the approved bad build record) is missing")
	}
	images, ok1 := qe["bad_images"].(map[string]any)
	variants, ok2 := qe["variants"].(map[string]any)
	if !ok1 || !ok2 || len(images) != 1 || len(variants) != 1 {
		return bad("qual_extra.bad_deploy must register exactly one bad image and one variant")
	}
	var n string
	for k := range images {
		n = k
	}
	if images[n] != allow["image_reference"] {
		return bad("qual_extra.bad_deploy.bad_images[%s] %v is not the guard allowance image %s", n, images[n], allow["image_reference"])
	}
	v, ok := variants[n].(map[string]any)
	if !ok {
		return bad("qual_extra.bad_deploy.variants does not register bad_variant %s", n)
	}
	str := func(k string) string { s, _ := v[k].(string); return s }
	mr, ok := intOf(qe["min_replicas"])
	if !ok {
		return bad("qual_extra.bad_deploy.min_replicas is not an integer")
	}
	b := &production.EpisodeBadDeploy{Number: n, GoodImage: rt.ArenaImageRepository + "@" + rt.ArenaImageDigest, BadImage: allow["image_reference"],
		Variant: str("variant"), RecipeSHA256: str("recipe_sha256"), SourceRevision: str("source_revision"), MinReplicas: mr,
		AllowDeployment: allow["deployment"]}
	if err := checkBadDeployAllowPolicy(prof); err != nil {
		return bad("%v", err)
	}
	if err := b.Validate(); err != nil {
		return bad("%v", err)
	}
	if b.SourceRevision != rt.GeneratorSHA {
		return bad("bad build source revision %s is not the candidate revision %s", b.SourceRevision, rt.GeneratorSHA)
	}

	return b, nil
}

func intOf(x any) (int, bool) {
	switch v := x.(type) {
	case int:
		return v, true
	case float64:
		if v == math.Trunc(v) && v >= math.MinInt32 && v <= math.MaxInt32 {
			return int(v), true
		}
	}

	return 0, false
}
