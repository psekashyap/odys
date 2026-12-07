package main

// INTERFACES section 4: the ODYS executor's intervention audit, read (never
// written) by the harness. The sealed experiment env names it
// (ODYS_INTERVENTION_AUDIT_DIR, absolute); unset, empty or not absolute, the
// run is exactly the run without it (a replaced fault target is then
// TARGET_REPLACED, as before). An unreadable directory attributes nothing:
// remediationaudit reads it only when a target change needs attributing.

import (
	"fmt"
	"io"
	"path/filepath"

	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/remediationaudit"
)

const EnvInterventionAuditDir = "ODYS_INTERVENTION_AUDIT_DIR"

// interventionAudit is the run's Runner.Remediations, or nil.
func interventionAudit(getenv func(string) string, stdout io.Writer) episodeharness.RemediationAudit {
	dir := getenv(EnvInterventionAuditDir)
	if dir == "" {
		return nil
	}
	if !filepath.IsAbs(dir) {
		fmt.Fprintf(stdout, "remediation_audit\tIGNORED\t%s is not an absolute path\n", EnvInterventionAuditDir)

		return nil
	}
	fmt.Fprintf(stdout, "remediation_audit\tENABLED\t%s\n", EnvInterventionAuditDir)

	return remediationaudit.Audit{Dir: filepath.Clean(dir)}
}
