package brainplane

// Approve and deny in Mission Control, protected like a Jupyter server: the
// brain server mints a random token when it starts (`./odys ui` prints the
// URL that carries it), and every POST must carry that token, come from the
// server's own origin and arrive on a loopback connection. A decision is
// written by the one approvals writer, ops/factory/v2/connector/approvals.py,
// through the same CLI a person runs (`./odys approve|deny <decision_hash>`),
// as the OS user this server runs as; this package never writes a record.
// The connector Engine still re-checks the approval before it executes and
// records its single use.

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/envelope"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/httpx"
)

// ApprovalTokenHeader carries the per-session token on a decision POST.
const ApprovalTokenHeader = "X-ODYS-Approval-Token"

// approvalReasonMax is approvals.py REASON_MAX.
const approvalReasonMax = 500

var (
	approvalDecisionPath = regexp.MustCompile(`^/api/v1/brain/odys/approvals/[0-9a-f]{64}/(approve|deny)$`)
	approvalTokenPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// ErrApprovalRefused: the approvals writer ran and refused the decision
// (nothing pending, already decided, expired, a bad reason).
var ErrApprovalRefused = errors.New("the approvals writer refused the decision")

// ApprovalWriter records one decision ("approve" or "deny") for one decision
// hash through the one approvals writer. It returns an error wrapping
// ErrApprovalRefused when the writer refused it.
type ApprovalWriter interface {
	Write(ctx context.Context, verdict, hash, reason string) error
}

type approvalDecisions struct {
	token  []byte
	origin []byte
	writer ApprovalWriter
	mu     sync.Mutex // one decision at a time
}

// NewApprovalToken returns a fresh per-session token: 256 random bits as
// lowercase hex.
func NewApprovalToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}

	return hex.EncodeToString(b), nil
}

// IsApprovalDecisionPath accepts the POST routes of the approval decisions.
func IsApprovalDecisionPath(p string) bool { return approvalDecisionPath.MatchString(p) }

// ValidApprovalReason: what approvals.py accepts as a reason (at most 500
// characters, no control characters), and not starting with '-', which the
// CLI would read as an option.
func ValidApprovalReason(s string) bool {
	if !utf8.ValidString(s) || utf8.RuneCountInString(s) > approvalReasonMax || strings.HasPrefix(s, "-") {
		return false
	}
	for _, r := range s {
		if r < 32 {
			return false
		}
	}

	return true
}

// ApprovalsRoot is the configured approvals root ("" when none).
func (l *LiveRemediation) ApprovalsRoot() string { return l.approvals }

// EnableDecisions lets this server record approve/deny through w for
// requests that carry token, come from origin (this server's own,
// http://<loopback address>:<port>) and arrive on a loopback connection.
func (l *LiveRemediation) EnableDecisions(token, origin string, w ApprovalWriter) error {
	if l.approvals == "" {
		return errors.New("brainplane: approve/deny needs an approvals root")
	}
	if !approvalTokenPattern.MatchString(token) {
		return errors.New("brainplane: the approval token must be 256 random bits as hex")
	}
	host, ok := strings.CutPrefix(origin, "http://")
	h, _, err := net.SplitHostPort(host)
	if ip := net.ParseIP(h); !ok || err != nil || ip == nil || !ip.IsLoopback() {
		return errors.New("brainplane: approve/deny is served on a loopback origin only")
	}
	if w == nil {
		return errors.New("brainplane: approve/deny needs the approvals writer")
	}
	l.decisions = &approvalDecisions{token: []byte(token), origin: []byte(origin), writer: w}

	return nil
}

// loopbackConnection: the connection was accepted on a loopback listener
// from a loopback peer.
func loopbackConnection(r *http.Request) bool {
	local, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	if !ok {
		return false
	}
	for _, a := range []string{local.String(), r.RemoteAddr} {
		h, _, err := net.SplitHostPort(a)
		if ip := net.ParseIP(h); err != nil || ip == nil || !ip.IsLoopback() {
			return false
		}
	}

	return true
}

// equal compares in constant time (the lengths are not secret).
func equal(got string, want []byte) bool { return subtle.ConstantTimeCompare([]byte(got), want) == 1 }

func (s *Store) decideApproval(w http.ResponseWriter, r *http.Request) {
	l := s.liveRem
	var d *approvalDecisions
	if l != nil {
		d = l.decisions
	}
	switch {
	case d == nil:
		envelope.WriteError(w, http.StatusForbidden, "approvals_read_only")
		return
	case !loopbackConnection(r):
		envelope.WriteError(w, http.StatusForbidden, "forbidden_listener")
		return
	case !equal(r.Header.Get("Origin"), d.origin):
		envelope.WriteError(w, http.StatusForbidden, "forbidden_origin")
		return
	case !equal(r.Header.Get(ApprovalTokenHeader), d.token):
		envelope.WriteError(w, http.StatusForbidden, "forbidden_token")
		return
	case !httpx.JSONBody(r):
		envelope.WriteError(w, http.StatusUnsupportedMediaType, "unsupported_media_type")
		return
	}
	var body struct {
		Reason string `json:"reason"`
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		envelope.WriteError(w, http.StatusBadRequest, "bad_request")
		return
	}
	reason := strings.TrimSpace(body.Reason)
	hash, verdict := r.PathValue("hash"), r.PathValue("verdict")
	if !decisionHashPattern.MatchString(hash) || (verdict != "approve" && verdict != "deny") || !ValidApprovalReason(reason) {
		envelope.WriteError(w, http.StatusBadRequest, "bad_request")
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	set, _, err := l.Approvals()
	if err != nil {
		envelope.Write(w, http.StatusOK, envelope.Unavailable("APPROVALS_UNREADABLE"))
		return
	}
	if !pendingIn(set, hash) {
		envelope.WriteError(w, http.StatusNotFound, "not_pending")
		return
	}
	if err := d.writer.Write(r.Context(), verdict, hash, reason); err != nil {
		if errors.Is(err, ErrApprovalRefused) {
			envelope.WriteError(w, http.StatusConflict, "refused")
		} else {
			envelope.WriteError(w, http.StatusInternalServerError, "not_recorded")
		}
		return
	}
	// what was written is served only as this server reads and verifies it
	want := map[string]string{"approve": "APPROVED", "deny": "DENIED"}[verdict]
	if set, _, err = l.Approvals(); err == nil {
		for _, x := range set.Decided {
			if x.DecisionHash == hash && x.Verdict == want && x.ApproverKind == ApproverKindLocalUser {
				envelope.Write(w, http.StatusOK, envelope.Live(envelope.Source{Kind: envelope.SourceLiveJournal, Schema: ApprovalSchema, SHA256: x.SHA256}, x))
				return
			}
		}
	}
	envelope.WriteError(w, http.StatusInternalServerError, "not_recorded")
}

func pendingIn(set ApprovalSet, hash string) bool {
	for _, p := range set.Pending {
		if p.DecisionHash == hash {
			return true
		}
	}

	return false
}
