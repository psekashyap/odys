package liveworld

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
)

type EpisodeFinalizeBackend interface {
	Finalize(
		ctx context.Context,
		args []string,
	) (episodeTelemetryArtifact, error)
}

type productionEpisodeFinalizeBackend struct {
	finalizer episodeFinalizer

	logFinalizer episodeLogFinalizer

	proofRecorder episodeProofRecorder
}

// Finalize is the arena-ctl entry point. It is FinalizeEpisode with the log
// artifact dropped; there is one implementation of the sequence.
func (b productionEpisodeFinalizeBackend) Finalize(
	ctx context.Context,
	args []string,
) (episodeTelemetryArtifact, error) {
	telemetry, _, err := b.FinalizeEpisode(ctx, args)

	return telemetry, err
}

// FinalizeEpisode runs the unchanged DAY4_FINAL finalization: the Prometheus
// range collection (D4-FOUND-019), the kubectl runtime log collection
// (D4-FOUND-020) and the terminal proof (D4-FOUND-021), each recorded
// durably, and returns both artifacts.
//
// The Gate-B live Environment collects its metric and log planes through
// exactly this call, so an episode's telemetry and logs are collected,
// bounded, validated and recorded the same way arena-ctl does it, with the
// same incompleteness semantics.
func (b productionEpisodeFinalizeBackend) FinalizeEpisode(
	ctx context.Context,
	args []string,
) (episodeTelemetryArtifact, episodeLogArtifact, error) {
	var emptyLogs episodeLogArtifact

	request, err :=
		parseEpisodeFinalizeRequest(
			args,
		)
	if err != nil {
		return episodeTelemetryArtifact{},
			emptyLogs,
			fmt.Errorf(
				"parse episode finalization request",
			)
	}

	telemetryArtifact, telemetryErr :=
		b.finalizer.Finalize(
			ctx,
			request,
		)

	logArtifact, logErr :=
		b.logFinalizer.Finalize(
			ctx,
			episodeLogFinalizeRequest{
				Identity: request.Identity,

				CapturePhase: request.CapturePhase,

				Start: request.Start,

				End: request.End,
			},
		)

	var proofErr error

	if b.proofRecorder != nil {
		telemetryStatus :=
			"telemetry_complete"

		if telemetryErr != nil {
			telemetryStatus =
				"telemetry_incomplete"
		}

		logsStatus :=
			"logs_complete"

		if logErr != nil {
			logsStatus =
				"logs_incomplete"
		}

		terminalStatus :=
			"episode_complete"

		if telemetryErr != nil ||
			logErr != nil {
			terminalStatus =
				"episode_incomplete"
		}

		proof :=
			episodeProofArtifact{
				SchemaVersion: episodeProofSchemaVersion,

				CapturePhase: request.CapturePhase,

				Identity: request.Identity,

				WindowStart: request.Start,

				WindowEnd: request.End,

				TelemetryStatus: telemetryStatus,

				LogsStatus: logsStatus,

				TerminalStatus: terminalStatus,
			}

		if err :=
			b.proofRecorder.Record(
				ctx,
				proof,
			); err != nil {

			proofErr =
				errors.New(
					"episode terminal proof recording failed",
				)
		}
	}

	switch {
	case telemetryErr != nil &&
		logErr != nil &&
		proofErr != nil:

		return telemetryArtifact,
			logArtifact,
			errors.Join(
				telemetryErr,
				logErr,
				proofErr,
			)

	case telemetryErr != nil &&
		logErr != nil:

		return telemetryArtifact,
			logArtifact,
			errors.Join(
				telemetryErr,
				logErr,
			)

	case telemetryErr != nil &&
		proofErr != nil:

		return telemetryArtifact,
			logArtifact,
			errors.Join(
				telemetryErr,
				proofErr,
			)

	case logErr != nil &&
		proofErr != nil:

		return telemetryArtifact,
			logArtifact,
			errors.Join(
				logErr,
				proofErr,
			)

	case telemetryErr != nil:
		return telemetryArtifact,
			logArtifact,
			telemetryErr

	case logErr != nil:
		return telemetryArtifact,
			logArtifact,
			logErr

	case proofErr != nil:
		return telemetryArtifact,
			logArtifact,
			proofErr

	default:
		return telemetryArtifact,
			logArtifact,
			nil
	}
}

func runEpisodeFinalize(
	ctx context.Context,
	args []string,
	dependencies Dependencies,
	stdout io.Writer,
	stderr io.Writer,
) int {
	if stdout == nil {
		stdout = io.Discard
	}

	if stderr == nil {
		stderr = io.Discard
	}

	if dependencies.EpisodeFinalizeBackend == nil {
		_, _ = fmt.Fprintln(
			stderr,
			"arena-ctl episode-finalize: configuration error: episode finalize backend is required",
		)

		return 2
	}

	if ctx == nil {
		_, _ = fmt.Fprintln(
			stderr,
			"arena-ctl episode-finalize: context is required",
		)

		return 2
	}

	if err := ctx.Err(); err != nil {
		_, _ = fmt.Fprintln(
			stderr,
			"arena-ctl episode-finalize: canceled before finalization",
		)

		return 1
	}

	artifact, err :=
		dependencies.
			EpisodeFinalizeBackend.
			Finalize(
				ctx,
				append(
					[]string(nil),
					args...,
				),
			)

	if err != nil {
		if errors.Is(
			err,
			ErrTelemetryIncomplete,
		) {
			_, _ = fmt.Fprintf(
				stderr,
				"arena-ctl episode-finalize: episode %s telemetry_incomplete\n",
				artifact.Identity.EpisodeID,
			)

			return 1
		}

		// Backend/parser/transport details are intentionally
		// collapsed at the CLI boundary.
		_, _ = fmt.Fprintln(
			stderr,
			"arena-ctl episode-finalize: finalization failed",
		)

		return 1
	}

	_, _ = fmt.Fprintf(
		stdout,
		"arena-ctl episode-finalize: episode %s %s\n",
		artifact.Identity.EpisodeID,
		artifact.CaptureStatus,
	)

	return 0
}

var episodeFinalizeNamespacePattern = regexp.MustCompile(
	`^arena-[a-z0-9-]+$`,
)

func parseEpisodeFinalizeRequest(
	args []string,
) (episodeFinalizeRequest, error) {
	flags := flag.NewFlagSet(
		"episode-finalize",
		flag.ContinueOnError,
	)

	flags.SetOutput(
		io.Discard,
	)

	episodeID :=
		flags.String(
			"episode-id",
			"",
			"",
		)

	worldBundleSHA :=
		flags.String(
			"world-bundle-sha256",
			"",
			"",
		)

	materializedBundleSHA :=
		flags.String(
			"materialized-bundle-sha256",
			"",
			"",
		)

	executionBundleSHA :=
		flags.String(
			"execution-bundle-sha256",
			"",
			"",
		)

	namespace :=
		flags.String(
			"namespace",
			"",
			"",
		)

	kubectlContext :=
		flags.String(
			"kubectl-context",
			"",
			"",
		)

	kubernetesCluster :=
		flags.String(
			"kubernetes-cluster",
			"",
			"",
		)

	kubeSystemUID :=
		flags.String(
			"kube-system-uid",
			"",
			"",
		)

	startRaw :=
		flags.String(
			"start",
			"",
			"",
		)

	endRaw :=
		flags.String(
			"end",
			"",
			"",
		)

	stepRaw :=
		flags.String(
			"step",
			"",
			"",
		)

	// --capture-phase names which capture of the episode is being
	// finalized. It defaults to the observation-window capture, which is
	// the only one arena-ctl records, so the CLI contract is unchanged;
	// the Gate-B environment finalizes its baseline readback under the
	// baseline phase so the two captures are distinct artifacts (DB5-002).
	capturePhase :=
		flags.String(
			"capture-phase",
			string(EpisodeCaptureFinal),
			"",
		)

	// DUAL-CADENCE CANDIDATE: optional; absent, the request is the
	// 72427b7 one exactly.
	brainStepRaw := flags.String("brain-step", "", "")
	brainPrerollRaw := flags.String("brain-preroll", "", "")

	if err := flags.Parse(
		args,
	); err != nil {
		return episodeFinalizeRequest{},
			fmt.Errorf(
				"parse episode-finalize arguments",
			)
	}

	if flags.NArg() != 0 {
		return episodeFinalizeRequest{},
			fmt.Errorf(
				"episode-finalize does not accept positional arguments",
			)
	}

	required := []struct {
		name  string
		value string
	}{
		{"episode-id", *episodeID},
		{"world-bundle-sha256", *worldBundleSHA},
		{"materialized-bundle-sha256", *materializedBundleSHA},
		{"execution-bundle-sha256", *executionBundleSHA},
		{"namespace", *namespace},
		{"kubectl-context", *kubectlContext},
		{"kubernetes-cluster", *kubernetesCluster},
		{"kube-system-uid", *kubeSystemUID},
		{"start", *startRaw},
		{"end", *endRaw},
		{"step", *stepRaw},
	}

	for _, field := range required {
		if field.value == "" {
			return episodeFinalizeRequest{},
				fmt.Errorf(
					"--%s is required",
					field.name,
				)
		}
	}

	if !validEpisodeCapturePhase(
		EpisodeCapturePhase(*capturePhase),
	) {
		return episodeFinalizeRequest{},
			fmt.Errorf(
				"episode capture phase is invalid",
			)
	}

	if !episodeFinalizeNamespacePattern.
		MatchString(
			*namespace,
		) {
		return episodeFinalizeRequest{},
			fmt.Errorf(
				"episode namespace is invalid",
			)
	}

	start, err :=
		time.Parse(
			time.RFC3339Nano,
			*startRaw,
		)
	if err != nil {
		return episodeFinalizeRequest{},
			fmt.Errorf(
				"episode start time is invalid",
			)
	}

	end, err :=
		time.Parse(
			time.RFC3339Nano,
			*endRaw,
		)
	if err != nil {
		return episodeFinalizeRequest{},
			fmt.Errorf(
				"episode end time is invalid",
			)
	}

	step, err :=
		time.ParseDuration(
			*stepRaw,
		)
	if err != nil ||
		step <= 0 {
		return episodeFinalizeRequest{},
			fmt.Errorf(
				"episode telemetry step is invalid",
			)
	}

	identity :=
		episodeTelemetryIdentity{
			EpisodeID: *episodeID,

			WorldBundleSHA256: *worldBundleSHA,

			MaterializedBundleSHA256: *materializedBundleSHA,

			ExecutionBundleSHA256: *executionBundleSHA,

			Namespace: *namespace,

			KubectlContext: *kubectlContext,

			KubernetesCluster: *kubernetesCluster,

			KubeSystemUID: *kubeSystemUID,
		}

	if err :=
		validateEpisodeTelemetryIdentity(
			identity,
		); err != nil {

		return episodeFinalizeRequest{},
			fmt.Errorf(
				"episode telemetry identity is invalid",
			)
	}

	query :=
		boundedEpisodeTelemetryQuery(
			*namespace,
		)

	request := episodeFinalizeRequest{
		Identity: identity,

		CapturePhase: EpisodeCapturePhase(*capturePhase),

		Query: query,

		Start: start.UTC(),

		End: end.UTC(),

		Step: step,
	}

	if *brainStepRaw != "" || *brainPrerollRaw != "" {
		brainStep, err := time.ParseDuration(*brainStepRaw)
		if err != nil || brainStep <= 0 {
			return episodeFinalizeRequest{}, fmt.Errorf("episode brain telemetry step is invalid")
		}
		preroll, err := time.ParseDuration(*brainPrerollRaw)
		if err != nil || preroll < 0 {
			return episodeFinalizeRequest{}, fmt.Errorf("episode brain telemetry pre-roll is invalid")
		}
		request.BrainStep = brainStep
		request.BrainPreroll = preroll
		request.BrainAttemptsQuery = boundedBrainAttemptsQuery(*namespace)
		request.FreshnessQuery = brainview.ScrapeTimestampQuery(*namespace)
	}

	return request, nil
}

func boundedEpisodeTelemetryQuery(
	namespace string,
) string {
	// Namespace is validated against a strict lower-case
	// Kubernetes-style arena namespace grammar before reaching here.
	//
	// Do not add episode/fault/truth identifiers as metric labels.
	//
	// The selected series are exactly the ones the BrainView metric plane
	// projects (brainview.MetricSeriesNames), plus the scrape health series
	// up. PromQL anchors a =~ match to the whole name, so a histogram
	// family must be selected by its _bucket, _count and _sum components
	// and a known-state companion (queue_depth_known) by its own name: a
	// hand-kept list here once dropped both, and every queue-backed or
	// histogram-backed required signal became unadmittable (FC-P2-01).
	names := append(brainview.MetricSeriesNames(), "up")

	return fmt.Sprintf(
		`{namespace="%s",__name__=~"%s"}`,
		namespace,
		strings.Join(
			names,
			"|",
		),
	)
}
