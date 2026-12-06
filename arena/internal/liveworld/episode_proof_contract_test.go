package liveworld

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func d4Found021Identity() episodeTelemetryIdentity {
	return episodeTelemetryIdentity{
		EpisodeID: "episode-proof-001",

		WorldBundleSHA256: "1111111111111111111111111111111111111111111111111111111111111111",

		MaterializedBundleSHA256: "2222222222222222222222222222222222222222222222222222222222222222",

		ExecutionBundleSHA256: "3333333333333333333333333333333333333333333333333333333333333333",

		Namespace: "arena-proof-001",

		KubectlContext: "kind-arena-proof",

		KubernetesCluster: "arena-proof",

		KubeSystemUID: "11111111-2222-3333-4444-555555555555",
	}
}

func d4Found021Window() (
	time.Time,
	time.Time,
) {
	start :=
		time.Date(
			2026,
			time.September,
			17,
			18,
			0,
			0,
			0,
			time.UTC,
		)

	return start,
		start.Add(
			5 * time.Minute,
		)
}

func TestD4Found021EpisodeProofAcceptsOnlyConsistentCompleteTerminalState(
	t *testing.T,
) {
	start, end :=
		d4Found021Window()

	valid :=
		episodeProofArtifact{
			SchemaVersion: episodeProofSchemaVersion,

			CapturePhase: EpisodeCaptureFinal,

			Identity: d4Found021Identity(),

			WindowStart: start,

			WindowEnd: end,

			TelemetryStatus: "telemetry_complete",

			LogsStatus: "logs_complete",

			TerminalStatus: "episode_complete",
		}

	if err :=
		validateEpisodeProofArtifact(
			valid,
		); err != nil {

		t.Fatalf(
			"valid complete proof rejected: %v",
			err,
		)
	}

	invalid :=
		valid

	invalid.TelemetryStatus =
		"telemetry_incomplete"

	if err :=
		validateEpisodeProofArtifact(
			invalid,
		); err == nil {

		t.Fatal(
			"episode_complete accepted with incomplete telemetry",
		)
	}

	invalid =
		valid

	invalid.LogsStatus =
		"logs_incomplete"

	if err :=
		validateEpisodeProofArtifact(
			invalid,
		); err == nil {

		t.Fatal(
			"episode_complete accepted with incomplete logs",
		)
	}
}

func TestD4Found021EpisodeProofRequiresIncompleteTerminalWhenEitherLaneIncomplete(
	t *testing.T,
) {
	start, end :=
		d4Found021Window()

	cases :=
		[]struct {
			name      string
			telemetry string
			logs      string
		}{
			{
				name: "telemetry_incomplete",

				telemetry: "telemetry_incomplete",

				logs: "logs_complete",
			},
			{
				name: "logs_incomplete",

				telemetry: "telemetry_complete",

				logs: "logs_incomplete",
			},
			{
				name: "both_incomplete",

				telemetry: "telemetry_incomplete",

				logs: "logs_incomplete",
			},
		}

	for _, testCase := range cases {

		t.Run(
			testCase.name,
			func(t *testing.T) {
				artifact :=
					episodeProofArtifact{
						SchemaVersion: episodeProofSchemaVersion,

						CapturePhase: EpisodeCaptureFinal,

						Identity: d4Found021Identity(),

						WindowStart: start,

						WindowEnd: end,

						TelemetryStatus: testCase.telemetry,

						LogsStatus: testCase.logs,

						TerminalStatus: "episode_incomplete",
					}

				if err :=
					validateEpisodeProofArtifact(
						artifact,
					); err != nil {

					t.Fatalf(
						"valid incomplete proof rejected: %v",
						err,
					)
				}

				artifact.TerminalStatus =
					"episode_complete"

				if err :=
					validateEpisodeProofArtifact(
						artifact,
					); err == nil {

					t.Fatal(
						"incomplete evidence accepted as episode_complete",
					)
				}
			},
		)
	}

	allComplete :=
		episodeProofArtifact{
			SchemaVersion: episodeProofSchemaVersion,

			CapturePhase: EpisodeCaptureFinal,

			Identity: d4Found021Identity(),

			WindowStart: start,

			WindowEnd: end,

			TelemetryStatus: "telemetry_complete",

			LogsStatus: "logs_complete",

			TerminalStatus: "episode_incomplete",
		}

	if err :=
		validateEpisodeProofArtifact(
			allComplete,
		); err == nil {

		t.Fatal(
			"both complete lanes accepted as episode_incomplete",
		)
	}
}

func d4Found021Proof(
	telemetryStatus string,
	logsStatus string,
	terminalStatus string,
) episodeProofArtifact {
	start, end :=
		d4Found021Window()

	return episodeProofArtifact{
		SchemaVersion: episodeProofSchemaVersion,

		CapturePhase: EpisodeCaptureFinal,

		Identity: d4Found021Identity(),

		WindowStart: start,

		WindowEnd: end,

		TelemetryStatus: telemetryStatus,

		LogsStatus: logsStatus,

		TerminalStatus: terminalStatus,
	}
}

func d4Found021ProofRoot(
	t *testing.T,
) string {
	t.Helper()

	root :=
		t.TempDir()

	episodes :=
		filepath.Join(
			root,
			"episodes",
		)

	if err :=
		os.Mkdir(
			episodes,
			0o700,
		); err != nil {

		t.Fatalf(
			"create episodes directory: %v",
			err,
		)
	}

	return root
}

func TestD4Found021EpisodeProofRecorderAcceptsExactReplay(
	t *testing.T,
) {
	root :=
		d4Found021ProofRoot(
			t,
		)

	recorder :=
		fileEpisodeProofRecorder{
			root: root,
		}

	artifact :=
		d4Found021Proof(
			"telemetry_complete",
			"logs_complete",
			"episode_complete",
		)

	if err :=
		recorder.Record(
			context.Background(),
			artifact,
		); err != nil {

		t.Fatalf(
			"first Record: %v",
			err,
		)
	}

	if err :=
		recorder.Record(
			context.Background(),
			artifact,
		); err != nil {

		t.Fatalf(
			"exact replay rejected: %v",
			err,
		)
	}

	path :=
		filepath.Join(
			root,
			"episodes",
			v7ArtifactName(t, artifact.Identity.EpisodeID, artifact.CapturePhase, "proof"),
		)

	info, err :=
		os.Stat(
			path,
		)
	if err != nil {
		t.Fatalf(
			"stat proof: %v",
			err,
		)
	}

	if info.Mode().Perm() !=
		0o600 {

		t.Fatalf(
			"proof mode=%#o want 0600",
			info.Mode().Perm(),
		)
	}
}

func TestD4Found021EpisodeProofRecorderRejectsIdentityCollisionWithoutOverwrite(
	t *testing.T,
) {
	root :=
		d4Found021ProofRoot(
			t,
		)

	recorder :=
		fileEpisodeProofRecorder{
			root: root,
		}

	artifact :=
		d4Found021Proof(
			"telemetry_complete",
			"logs_complete",
			"episode_complete",
		)

	if err :=
		recorder.Record(
			context.Background(),
			artifact,
		); err != nil {

		t.Fatalf(
			"first Record: %v",
			err,
		)
	}

	path :=
		filepath.Join(
			root,
			"episodes",
			v7ArtifactName(t, artifact.Identity.EpisodeID, artifact.CapturePhase, "proof"),
		)

	before, err :=
		os.ReadFile(
			path,
		)
	if err != nil {
		t.Fatalf(
			"read proof before collision: %v",
			err,
		)
	}

	conflict :=
		artifact

	conflict.WindowEnd =
		conflict.WindowEnd.Add(
			time.Second,
		)

	if err :=
		recorder.Record(
			context.Background(),
			conflict,
		); err == nil {

		t.Fatal(
			"same episode identity with different proof bytes was accepted",
		)
	}

	after, err :=
		os.ReadFile(
			path,
		)
	if err != nil {
		t.Fatalf(
			"read proof after collision: %v",
			err,
		)
	}

	if string(after) !=
		string(before) {

		t.Fatal(
			"identity collision overwrote existing proof",
		)
	}
}

func TestD4Found021EpisodeProofRecorderRejectsSymlinkRedirect(
	t *testing.T,
) {
	root :=
		d4Found021ProofRoot(
			t,
		)

	artifact :=
		d4Found021Proof(
			"telemetry_complete",
			"logs_complete",
			"episode_complete",
		)

	outside :=
		filepath.Join(
			t.TempDir(),
			"outside.json",
		)

	const sentinel = "outside-must-remain-unchanged"

	if err :=
		os.WriteFile(
			outside,
			[]byte(sentinel),
			0o600,
		); err != nil {

		t.Fatalf(
			"write outside target: %v",
			err,
		)
	}

	proofPath :=
		filepath.Join(
			root,
			"episodes",
			v7ArtifactName(t, artifact.Identity.EpisodeID, artifact.CapturePhase, "proof"),
		)

	if err :=
		os.Symlink(
			outside,
			proofPath,
		); err != nil {

		t.Fatalf(
			"create proof symlink: %v",
			err,
		)
	}

	recorder :=
		fileEpisodeProofRecorder{
			root: root,
		}

	if err :=
		recorder.Record(
			context.Background(),
			artifact,
		); err == nil {

		t.Fatal(
			"proof recorder followed or accepted symlink redirect",
		)
	}

	got, err :=
		os.ReadFile(
			outside,
		)
	if err != nil {
		t.Fatalf(
			"read outside target: %v",
			err,
		)
	}

	if string(got) !=
		sentinel {

		t.Fatalf(
			"outside target mutated: %q",
			string(got),
		)
	}
}
