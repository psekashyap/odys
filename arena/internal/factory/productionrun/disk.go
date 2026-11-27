package productionrun

import (
	"fmt"
	"syscall"

	"github.com/psekashyap/odys/arena/internal/factory/production"
)

// Disk verdicts. The disk observer only reads statfs: it never deletes,
// prunes, compacts or mutates evidence, and it never touches Docker.
const (
	DiskOK       = "OK"
	DiskWarning  = "WARNING"
	DiskPause    = "PAUSE_AT_BOUNDARY"
	DiskHardStop = "HARD_STOP"
)

// DiskVerdict classifies free space against the sealed floors:
//
//	free < hard_stop_free_gib (12)          HARD_STOP (even mid-episode)
//	free < pause_at_boundary_free_gib (25)  PAUSE_AT_BOUNDARY (before the next slot)
//	free < warning_free_gib (40)            WARNING (recorded, continue)
func DiskVerdict(f production.DiskFloors, freeGiB float64) string {
	switch {
	case freeGiB < f.HardStopFreeGiB:
		return DiskHardStop
	case freeGiB < f.PauseAtBoundaryFreeGiB:
		return DiskPause
	case freeGiB < f.WarningFreeGiB:
		return DiskWarning
	}

	return DiskOK
}

// StatfsFreeGiB is free space (available to unprivileged users) of path.
func StatfsFreeGiB(path string) (float64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, fmt.Errorf("statfs %s: %w", path, err)
	}

	return float64(st.Bavail) * float64(st.Bsize) / (1 << 30), nil
}
