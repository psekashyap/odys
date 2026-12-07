package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/remediationaudit"
)

func TestInterventionAuditFromTheSealedEnv(t *testing.T) {
	env := func(v string) func(string) string {
		return func(k string) string {
			if k == EnvInterventionAuditDir {
				return v
			}
			return ""
		}
	}
	var out bytes.Buffer
	if a := interventionAudit(env(""), &out); a != nil || out.Len() != 0 {
		t.Fatalf("unset: %v %q", a, out.String())
	}
	if a := interventionAudit(env("rel/audit"), &out); a != nil || !strings.Contains(out.String(), "IGNORED") {
		t.Fatalf("relative: %v %q", a, out.String())
	}
	out.Reset()
	a := interventionAudit(env("/abs/connector/interventions/"), &out)
	if got, ok := a.(remediationaudit.Audit); !ok || got.Dir != "/abs/connector/interventions" || !strings.Contains(out.String(), "ENABLED") {
		t.Fatalf("absolute: %#v %q", a, out.String())
	}
}
