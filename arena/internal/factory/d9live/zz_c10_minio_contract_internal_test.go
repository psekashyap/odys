package d9live

import (
	"testing"

	"github.com/psekashyap/odys/arena/internal/liveworld"
)

// Every stage's environment carries the MinIO image contract: the selected
// one, or empty (clearing an inherited value) when none is selected.
func TestC10StageEnvCarriesTheMinIOImageContract(t *testing.T) {
	ambient := map[string]string{liveworld.EnvMinIOImageContract: liveworld.MinIOImageContractV2, "KEEP": "x"}
	for _, c := range []string{"", liveworld.MinIOImageContractV1, liveworld.MinIOImageContractV2} {
		l := &Launcher{Cfg: RunConfig{MinIOImageContract: c}}
		env := l.runnerConfig(stageSpec{ExperimentEnv: ambient}, 60, "/go")["experiment_env"].(map[string]string)
		if v, ok := env[liveworld.EnvMinIOImageContract]; !ok || v != c || env["KEEP"] != "x" {
			t.Fatalf("contract %q: stage env %v", c, env)
		}
	}
}
