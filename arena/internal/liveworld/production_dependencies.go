package liveworld

import (
	"net/http"
	"os"
	"time"

	"github.com/psekashyap/odys/arena/internal/readiness"
)

func productionDependencies() Dependencies {
	kubeContext := os.Getenv(
		"ARENA_KUBECTL_CONTEXT",
	)

	readRunner := execKubectlRunner{
		binary:                 "kubectl",
		contextName:            kubeContext,
		requireExplicitContext: true,
	}

	applyRunner := execKubectlStdinRunner{
		binary:                 "kubectl",
		contextName:            kubeContext,
		requireExplicitContext: true,
	}

	identityObserver :=
		kubectlClusterIdentityObserver{
			runner:      readRunner,
			contextName: kubeContext,
		}

	applier := kubectlManifestApplier{
		runner: applyRunner,
	}
	trafficCleaner := kubectlManifestDeleter{
		runner: applyRunner,
	}

	credentialProvisioner :=
		kubectlMinIOCredentialProvisioner{
			reader:  readRunner,
			creator: applyRunner,
			applier: applier,
		}
	capacityVerifier := kubectlClusterCapacityVerifier{
		runner: readRunner,
	}

	destroyClient := kubectlNamespaceClient{
		runner: readRunner,
	}

	destroyBackend := newProductionDestroyBackend(
		destroyClient,
	)

	artifactRecorder := fileWorldArtifactRecorder{
		root: os.Getenv(
			"ARENA_WORLD_ARTIFACT_ROOT",
		),
	}

	backend := productionDeployBackend{
		trafficCleaner: trafficCleaner,
		executor: deployExecutor{
			runtimeImagePreparer:    kindRuntimeImagePreparer{runner: execImagePreparationRunner{}},
			applier:                 applier,
			capacityVerifier:        capacityVerifier,
			artifactRecorder:        artifactRecorder,
			credentialProvisioner:   credentialProvisioner,
			clusterIdentityObserver: identityObserver,
			requireClusterIdentity:  true,
			buildProvenanceVerifier: productionBuildProvenanceVerifier{
				buildIdentitySource: debugExecutableBuildIdentitySource{},
				imageInspector: dockerRuntimeImageInspector{
					runner: dockerCLIImageInspectRunner{},
				},
			},
			requireBuildProvenance: true,
		},
	}

	asyncVerifier := kubectlAsyncQualificationVerifier{
		runner: readRunner,
	}
	httpClient := &http.Client{}

	episodeFinalizeBackend :=
		productionEpisodeFinalizeBackend{
			finalizer: episodeFinalizer{
				querier: prometheusRangeClient{
					baseURL: os.Getenv(
						"ARENA_PROMETHEUS_URL",
					),
					client: httpClient,
				},
				recorder: fileEpisodeTelemetryRecorder{
					root: os.Getenv(
						"ARENA_EPISODE_TELEMETRY_ROOT",
					),
				},
			},

			logFinalizer: episodeLogFinalizer{
				collector: kubectlEpisodeLogCollector{
					runner: readRunner,

					contextName: kubeContext,
				},

				recorder: fileEpisodeLogRecorder{
					root: os.Getenv(
						"ARENA_EPISODE_LOG_ROOT",
					),
				},
			},

			proofRecorder: fileEpisodeProofRecorder{
				root: os.Getenv(
					"ARENA_EPISODE_PROOF_ROOT",
				),
			},
		}

	trafficVerifier := kubectlTrafficQualificationVerifier{
		runner: readRunner,
	}

	checker := kubectlWorldChecker{
		runner: readRunner,
	}

	portForward := kubectlPortForwardStarter{
		binary:         "kubectl",
		contextName:    kubeContext,
		startupTimeout: 10 * time.Second,
	}

	resolver := kubectlServiceURLResolver{
		starter: portForward,
	}

	producerStimulator := readiness.HTTPProber{
		Client:   httpClient,
		Resolver: resolver,
	}
	asyncVerifier.producerStimulator = producerStimulator
	asyncVerifier.requireProducerStimulus = true

	trafficVerifier.prober = readiness.HTTPProber{
		Client:   httpClient,
		Resolver: resolver,
	}

	return Dependencies{
		DeployBackend:          backend,
		DestroyBackend:         destroyBackend,
		EpisodeFinalizeBackend: episodeFinalizeBackend,
		AsyncVerifier:          asyncVerifier,
		TrafficVerifier:        trafficVerifier,

		KubernetesChecker: checker,

		ServiceURLResolver: resolver,

		DatastoreAddresses: kubectlDatastoreAddressResolver{
			runner: readRunner,
		},

		portForward: portForward,

		logStreamer: execKubectlStreamer{
			binary:      "kubectl",
			contextName: kubeContext,
		},

		logDiagnosticsRoot: os.Getenv("ARENA_EPISODE_LOG_ROOT"),

		resourceReader: readRunner,

		KubernetesObserver: kubectlEpisodeKubernetesObserver{
			runner:      readRunner,
			contextName: kubeContext,
		},

		HTTPClient: httpClient,

		ReadinessOptions: readiness.Options{
			Timeout:      4 * time.Minute,
			PollInterval: time.Second,
			ProbeTimeout: 15 * time.Second,
			// Every route must stay ready for 3 s (three 1 s polls)
			// before the first semantic probe: longer than the
			// service proxy's 1 s minimum sync period, small against
			// the 4-minute readiness window (D6-PCR-03).
			RouteSettle: 3 * time.Second,
		},
	}
}
