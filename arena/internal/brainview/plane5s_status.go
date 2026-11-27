package brainview

// DUAL-CADENCE CANDIDATE (not activated): why an episode does or does not
// carry a BRAIN_5S view. It is Brain-plane provenance only: it is recorded
// beside brainview_5s_sha256 in the dataset record (brainview_5s_status),
// never in a Factory archive member, stage file or Factory diagnostic, and
// it is absent when the Brain plane is disabled (the 72427b7 record).

// Plane5sStatus is the outcome of one episode's Brain plane.
type Plane5sStatus string

const (
	// Plane5sArchived: the view is archived, verified and named by the
	// dataset record (brainview_5s_sha256).
	Plane5sArchived Plane5sStatus = "ARCHIVED"
	// Plane5sWithheld: the view is archived but the record does not name
	// it: it failed verification against its raw record, or it carries a
	// privileged value or forbidden key (D8).
	Plane5sWithheld Plane5sStatus = "WITHHELD"
	// Plane5sNotRead: the Brain plane is enabled but no Brain-step read was
	// made for the observation window (the session cannot take it, the
	// grid does not admit exact thinning, or it was read for another
	// window).
	Plane5sNotRead Plane5sStatus = "NOT_READ"
	// Plane5sReadFailed: a Brain-step read (the selector or the attempts
	// family) failed; the Factory plane is unaffected.
	Plane5sReadFailed Plane5sStatus = "READ_FAILED"
	// Plane5sReadTimeout (R2 M1): a Brain-step read (the selector or the
	// attempts family) was cut by its own per-read deadline or by the
	// overall Brain-plane budget; the Factory plane is unaffected. A
	// cancelled capture (STOP) is READ_FAILED, never READ_TIMEOUT.
	Plane5sReadTimeout Plane5sStatus = "READ_TIMEOUT"
	// Plane5sThinMismatch (EXACT-STAGE variant only): the Brain-step read
	// does not thin to exactly the recorded 72427b7 Factory plane.
	Plane5sThinMismatch Plane5sStatus = "THIN_MISMATCH"
	// Plane5sBuildRefused: the runner could not build, encode or verify the
	// view from its raw record.
	Plane5sBuildRefused Plane5sStatus = "BUILD_REFUSED"
	// Plane5sDroppedArchiveContract: the archive with the Brain plane would
	// exceed the archive contract (an entry, the total or the compressed
	// size), so the store archived the 72427b7 archive without it (D9).
	Plane5sDroppedArchiveContract Plane5sStatus = "DROPPED_ARCHIVE_CONTRACT"
	// Plane5sDroppedReaderRefused: the store's reader refused the archive
	// with the Brain plane, so the store archived it without the plane.
	Plane5sDroppedReaderRefused Plane5sStatus = "DROPPED_READER_REFUSED"
)

// Plane5sStatuses is every status, in a fixed order.
func Plane5sStatuses() []Plane5sStatus {
	return []Plane5sStatus{
		Plane5sArchived, Plane5sWithheld, Plane5sNotRead, Plane5sReadFailed, Plane5sThinMismatch,
		Plane5sBuildRefused, Plane5sDroppedArchiveContract, Plane5sDroppedReaderRefused,
		Plane5sReadTimeout,
	}
}
