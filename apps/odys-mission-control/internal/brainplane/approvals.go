package brainplane

// The live remediation state of this host, the only LIVE answers of this
// server (envelope.Live):
//
//   - the approvals of HIGH remediation actions: the write-once records
//     ops/factory/v2/connector/approvals.py keeps per decision hash
//     (<root>/<hash>/REQUEST-NNNN.json, odys.remediation-approval-request.v1,
//     and DECISION-NNNN.json, odys.remediation-approval.v1). A decision made
//     here is the same record, with approver_kind mission_control_session and
//     the approver this server runs as; it is bound to the request it answers
//     (request_sha256) and expires at the action's TTL. The connector checks
//     it like any other approval and uses it for one execution at most;
//   - the connector Engine's hash-chained journal (<state>/AUDIT.jsonl): each
//     entry's sha256 and its link to the previous one are recomputed here, as
//     the Engine computes them, before anything is served.
//
// Both are read when the request arrives. Nothing here executes an action.

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/envelope"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/httpx"
)

// Schemas of the live remediation state.
const (
	ApprovalRequestSchema = "odys.remediation-approval-request.v1"
	ApprovalSchema        = "odys.remediation-approval.v1"
	// ApprovalSetSchema is this server's projection of the approvals root.
	ApprovalSetSchema = "odys.remediation-approvals.v1"
	// LiveRemediationSchema is this server's projection of the journal.
	LiveRemediationSchema = "odys.remediation-live.v1"
	// ApproverKindSession is the approver kind of a decision made here.
	ApproverKindSession = "mission_control_session"
)

const (
	approvalReasonMax  = 500
	approvalRecordMax  = 64 << 10
	journalMaxBytes    = 64 << 20
	journalMaxEntries  = 200000
	liveDecisionsLimit = 100
	approvalsDecided   = 50
	journalGenesis     = "0000000000000000000000000000000000000000000000000000000000000000"
	isoSecond          = "2006-01-02T15:04:05Z"
)

var (
	decisionHashPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
	approvalFilePattern = regexp.MustCompile(`^(REQUEST|DECISION)-([0-9]{4})\.json$`)
	episodeFilter       = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
	approvalPathPattern = regexp.MustCompile(`^/api/v1/brain/odys/approvals/[0-9a-f]{64}/(approve|deny)$`)
)

// ErrApproval refusals (each maps to one HTTP status and error code).
var (
	ErrApprovalNotPending = errors.New("nothing is pending for this decision hash")
	ErrApprovalDecided    = errors.New("this decision hash was already decided")
	ErrApprovalExpired    = errors.New("the approval request expired")
	ErrApprovalInvalid    = errors.New("invalid approval")
	// ErrApprovalsUnreadable: the approvals root cannot be listed; nothing is
	// served as LIVE then (an empty list would claim nothing is pending).
	ErrApprovalsUnreadable = errors.New("the approvals directory cannot be read")
)

// LiveRemediation reads (and, when writable, answers) the live remediation
// state of this host.
type LiveRemediation struct {
	approvals string // the approvals root ("" when not configured)
	journal   string // the connector state directory ("" when not configured)
	writable  bool   // approvals may be decided here
	approver  string // the OS account this server runs as
	now       func() time.Time
	mu        sync.Mutex
}

// LiveRemediationConfig configures NewLiveRemediation.
type LiveRemediationConfig struct {
	ApprovalsDir   string // absolute; "" leaves the approval routes UNAVAILABLE
	ConnectorState string // absolute; "" leaves the live view without a journal
	Writable       bool   // allow Mission Control to approve or deny
	Now            func() time.Time
}

// NewLiveRemediation checks the configured directories (absolute, existing
// directories) and names the approver: the OS account running this server.
func NewLiveRemediation(c LiveRemediationConfig) (*LiveRemediation, error) {
	for _, d := range []string{c.ApprovalsDir, c.ConnectorState} {
		if d == "" {
			continue
		}
		if !filepath.IsAbs(d) {
			return nil, fmt.Errorf("brainplane: %q is not an absolute path", d)
		}
		if st, err := os.Stat(d); err != nil || !st.IsDir() {
			return nil, fmt.Errorf("brainplane: %q is not a directory", d)
		}
	}
	if c.ApprovalsDir == "" && c.ConnectorState == "" {
		return nil, errors.New("brainplane: the live remediation state needs an approvals directory or a connector state directory")
	}
	now := c.Now
	if now == nil {
		now = time.Now
	}

	return &LiveRemediation{approvals: c.ApprovalsDir, journal: c.ConnectorState, writable: c.Writable && c.ApprovalsDir != "",
		approver: osApprover(), now: now}, nil
}

func osApprover() string {
	uid := os.Getuid()
	if u, err := user.LookupId(strconv.Itoa(uid)); err == nil && printable(u.Username, 128) {
		return u.Username
	}

	return "uid-" + strconv.Itoa(uid)
}

func printable(s string, max int) bool {
	if s == "" || len(s) > max {
		return false
	}
	for _, r := range s {
		if r < 32 || r > 126 {
			return false
		}
	}

	return true
}

// ApprovalAction is the proposed action of a request.
type ApprovalAction struct {
	Type string `json:"type"`
	// Params is the action's params as canonical JSON text ("{}" for none).
	Params string `json:"params"`
}

// ApprovalRequest is one open approval request.
type ApprovalRequest struct {
	DecisionHash  string         `json:"decision_hash"`
	Round         int            `json:"round"`
	RequestedAt   string         `json:"requested_at"`
	ExpiresAt     string         `json:"expires_at"`
	TTLS          int64          `json:"ttl_s"`
	DecisionID    string         `json:"decision_id"`
	Episode       string         `json:"episode"`
	Incident      string         `json:"incident"`
	Action        ApprovalAction `json:"action"`
	Target        string         `json:"target"`
	Tier          string         `json:"tier"`
	Summary       string         `json:"summary"`
	RequestSHA256 string         `json:"request_sha256"`
}

// ApprovalDecision is one decided approval (APPROVED or DENIED).
type ApprovalDecision struct {
	DecisionHash  string `json:"decision_hash"`
	Round         int    `json:"round"`
	Verdict       string `json:"verdict"`
	Approver      string `json:"approver"`
	ApproverKind  string `json:"approver_kind"`
	DecidedAt     string `json:"decided_at"`
	ExpiresAt     string `json:"expires_at"`
	RequestSHA256 string `json:"request_sha256"`
	Reason        string `json:"reason"`
	SHA256        string `json:"sha256"`
	Summary       string `json:"summary"`
}

// ApprovalSet is the projection served on /api/v1/brain/odys/approvals.
type ApprovalSet struct {
	Pending []ApprovalRequest  `json:"pending"`
	Decided []ApprovalDecision `json:"decided"`
	// Approver is who a decision made here is recorded as (approver_kind
	// mission_control_session); Writable says whether this server may
	// record one.
	Approver string `json:"approver"`
	Writable bool   `json:"writable"`
}

type approvalRound struct {
	request, decision       map[string]any
	requestSHA, decisionSHA string
}

func readRecord(p string) (map[string]any, string, bool) {
	st, err := os.Lstat(p)
	if err != nil || !st.Mode().IsRegular() || st.Size() > approvalRecordMax {
		return nil, "", false
	}
	b, err := os.ReadFile(p)
	if err != nil || len(b) > approvalRecordMax {
		return nil, "", false
	}
	var m map[string]any
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if dec.Decode(&m) != nil || m == nil {
		return nil, "", false
	}
	sum := sha256.Sum256(b)

	return m, hex.EncodeToString(sum[:]), true
}

func (l *LiveRemediation) rounds(h string) map[int]*approvalRound {
	out := map[int]*approvalRound{}
	ents, err := os.ReadDir(filepath.Join(l.approvals, h))
	if err != nil {
		return out
	}
	for _, e := range ents {
		m := approvalFilePattern.FindStringSubmatch(e.Name())
		if m == nil {
			continue
		}
		n, _ := strconv.Atoi(m[2])
		rec, sha, ok := readRecord(filepath.Join(l.approvals, h, e.Name()))
		if !ok {
			continue
		}
		r := out[n]
		if r == nil {
			r = &approvalRound{}
			out[n] = r
		}
		if m[1] == "REQUEST" {
			r.request, r.requestSHA = rec, sha
		} else {
			r.decision, r.decisionSHA = rec, sha
		}
	}
	for n, r := range out {
		if r.request == nil || str(r.request, "schema") != ApprovalRequestSchema || str(r.request, "decision_hash") != h || num(r.request, "round") != int64(n) {
			delete(out, n)
		}
	}

	return out
}

func current(rs map[int]*approvalRound) (int, *approvalRound) {
	best := 0
	for n := range rs {
		if n > best {
			best = n
		}
	}

	return best, rs[best]
}

// bound reports whether a round's decision answers that round's request
// (the connector's own binding check, approvals.py check()).
// bound: the decision answers this round's request (approvals.py check):
// decided inside the request window [requested_at, expires_at), not after
// now, and expiring no later than min(decided_at + ttl_s, the request's
// expires_at).
func bound(h string, n int, r *approvalRound, now time.Time) bool {
	d := r.decision
	if d == nil || str(d, "schema") != ApprovalSchema || str(d, "decision_hash") != h || num(d, "round") != int64(n) ||
		str(d, "request_sha256") != r.requestSHA || (str(d, "verdict") != "APPROVED" && str(d, "verdict") != "DENIED") {
		return false
	}
	decided, ok1 := parseISO(str(d, "decided_at"))
	exp, ok2 := parseISO(str(d, "expires_at"))
	opened, ok3 := parseISO(str(r.request, "requested_at"))
	closes, ok4 := parseISO(str(r.request, "expires_at"))
	ttl := num(r.request, "ttl_s")
	if !(ok1 && ok2 && ok3 && ok4) || ttl <= 0 || decided.After(now) || decided.Before(opened) || !decided.Before(closes) {
		return false
	}

	return !exp.After(approvalCap(decided, ttl, closes))
}

// approvalCap is when an approval decided at `decided` expires at the latest:
// decided + ttl_s, never after the request it answers expires.
func approvalCap(decided time.Time, ttl int64, closes time.Time) time.Time {
	if c := decided.Add(time.Duration(ttl) * time.Second); c.Before(closes) {
		return c
	}

	return closes
}

func str(m map[string]any, k string) string {
	s, _ := m[k].(string)

	return s
}

func num(m map[string]any, k string) int64 {
	n, ok := m[k].(json.Number)
	if !ok {
		return -1
	}
	v, err := n.Int64()
	if err != nil {
		return -1
	}

	return v
}

func parseISO(s string) (time.Time, bool) {
	t, err := time.Parse(isoSecond, s)

	return t, err == nil
}

func iso(t time.Time) string { return t.UTC().Truncate(time.Second).Format(isoSecond) }

func targetKey(t any) string {
	m, ok := t.(map[string]any)
	if !ok {
		return ""
	}
	ns := str(m, "namespace")
	if w, ok := m["workload"].(map[string]any); ok {
		return ns + "/" + str(w, "kind") + "/" + str(w, "name")
	}
	if d := str(m, "dependency"); d != "" {
		return ns + "/dependency/" + d
	}

	return ns
}

func actionOf(a any) ApprovalAction {
	m, ok := a.(map[string]any)
	if !ok {
		return ApprovalAction{Params: "{}"}
	}
	params := "{}"
	if p, ok := m["params"].(map[string]any); ok {
		var b bytes.Buffer
		if pyCanonical(&b, p) == nil {
			params = b.String()
		}
	}

	return ApprovalAction{Type: str(m, "type"), Params: params}
}

func requestOf(h string, r *approvalRound) ApprovalRequest {
	q := r.request

	return ApprovalRequest{DecisionHash: h, Round: int(num(q, "round")), RequestedAt: str(q, "requested_at"), ExpiresAt: str(q, "expires_at"),
		TTLS: num(q, "ttl_s"), DecisionID: str(q, "decision_id"), Episode: str(q, "episode"), Incident: str(q, "incident"),
		Action: actionOf(q["action"]), Target: targetKey(q["target"]), Tier: str(q, "tier"), Summary: str(q, "summary"), RequestSHA256: r.requestSHA}
}

// Approvals lists the open requests (unexpired, undecided; oldest first)
// and the latest decided rounds (newest first). The listing digest is the
// sha256 over every record read, by name and content hash.
// ErrApprovalsUnreadable when the approvals root cannot be listed.
func (l *LiveRemediation) Approvals() (ApprovalSet, string, error) {
	out := ApprovalSet{Pending: []ApprovalRequest{}, Decided: []ApprovalDecision{}, Approver: l.approver, Writable: l.writable}
	digest := sha256.New()
	ents, err := os.ReadDir(l.approvals)
	if err != nil {
		return ApprovalSet{}, "", ErrApprovalsUnreadable
	}
	now := l.now()
	for _, e := range ents {
		h := e.Name()
		if !decisionHashPattern.MatchString(h) || !e.IsDir() {
			continue
		}
		n, r := current(l.rounds(h))
		if r == nil {
			continue
		}
		fmt.Fprintf(digest, "%s/%d %s %s\n", h, n, r.requestSHA, r.decisionSHA)
		switch {
		case r.decision == nil:
			if exp, ok := parseISO(str(r.request, "expires_at")); ok && now.Before(exp) {
				out.Pending = append(out.Pending, requestOf(h, r))
			}
		case bound(h, n, r, now):
			d := r.decision
			out.Decided = append(out.Decided, ApprovalDecision{DecisionHash: h, Round: n, Verdict: str(d, "verdict"), Approver: str(d, "approver"),
				ApproverKind: str(d, "approver_kind"), DecidedAt: str(d, "decided_at"), ExpiresAt: str(d, "expires_at"),
				RequestSHA256: r.requestSHA, Reason: str(d, "reason"), SHA256: r.decisionSHA, Summary: str(r.request, "summary")})
		}
	}
	sort.Slice(out.Pending, func(i, j int) bool {
		a, b := out.Pending[i], out.Pending[j]
		return a.RequestedAt < b.RequestedAt || a.RequestedAt == b.RequestedAt && a.DecisionHash < b.DecisionHash
	})
	sort.Slice(out.Decided, func(i, j int) bool {
		a, b := out.Decided[i], out.Decided[j]
		return a.DecidedAt > b.DecidedAt || a.DecidedAt == b.DecidedAt && a.DecisionHash < b.DecisionHash
	})
	if len(out.Decided) > approvalsDecided {
		out.Decided = out.Decided[:approvalsDecided]
	}

	return out, hex.EncodeToString(digest.Sum(nil)), nil
}

// Decide answers the open request of decision hash h: verdict APPROVED or
// DENIED, recorded as approver_kind mission_control_session by the OS
// account this server runs as. The record is the connector's own
// (approvals.py decide): bound to the request it answers, decided inside its
// window [requested_at, expires_at), expiring at min(decided_at + the
// action's ttl_s, the request's expires_at), written once.
func (l *LiveRemediation) Decide(h, verdict, reason string) (ApprovalDecision, error) {
	if !l.writable {
		return ApprovalDecision{}, ErrApprovalInvalid
	}
	if !decisionHashPattern.MatchString(h) || (verdict != "APPROVED" && verdict != "DENIED") {
		return ApprovalDecision{}, ErrApprovalInvalid
	}
	if reason != "" && (len(reason) > approvalReasonMax || !printableText(reason)) {
		return ApprovalDecision{}, ErrApprovalInvalid
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	n, r := current(l.rounds(h))
	if r == nil {
		return ApprovalDecision{}, ErrApprovalNotPending
	}
	if r.decision != nil {
		return ApprovalDecision{}, ErrApprovalDecided
	}
	now := l.now().UTC().Truncate(time.Second)
	exp, ok := parseISO(str(r.request, "expires_at"))
	opened, ok2 := parseISO(str(r.request, "requested_at"))
	ttl := num(r.request, "ttl_s")
	if !ok || !ok2 || ttl <= 0 {
		return ApprovalDecision{}, ErrApprovalInvalid
	}
	if !now.Before(exp) {
		return ApprovalDecision{}, ErrApprovalExpired
	}
	if now.Before(opened) { // never decided before the request it answers
		return ApprovalDecision{}, ErrApprovalInvalid
	}
	rec := map[string]any{"schema": ApprovalSchema, "decision_hash": h, "round": n, "verdict": verdict, "approver": l.approver,
		"approver_kind": ApproverKindSession, "decided_at": iso(now), "expires_at": iso(approvalCap(now, ttl, exp)),
		"request_sha256": r.requestSHA, "reason": nil}
	if reason != "" {
		rec["reason"] = reason
	}
	b, err := json.MarshalIndent(rec, "", " ")
	if err != nil {
		return ApprovalDecision{}, err
	}
	b = append(b, '\n')
	if err := writeOnce(filepath.Join(l.approvals, h, fmt.Sprintf("DECISION-%04d.json", n)), b); err != nil {
		if errors.Is(err, os.ErrExist) {
			return ApprovalDecision{}, ErrApprovalDecided
		}
		return ApprovalDecision{}, err
	}
	sum := sha256.Sum256(b)

	return ApprovalDecision{DecisionHash: h, Round: n, Verdict: verdict, Approver: l.approver, ApproverKind: ApproverKindSession,
		DecidedAt: rec["decided_at"].(string), ExpiresAt: rec["expires_at"].(string), RequestSHA256: r.requestSHA, Reason: reason,
		SHA256: hex.EncodeToString(sum[:]), Summary: str(r.request, "summary")}, nil
}

func printableText(s string) bool {
	for _, r := range s {
		if r < 32 || r == 127 {
			return false
		}
	}

	return true
}

// writeOnce publishes b at path exactly once, as the connector's
// write_bytes_once does: a complete hidden temporary file beside it
// (exclusive, fsynced, 0444), then an atomic, exclusive hard link to the
// final name; an existing record is never replaced (os.ErrExist).
func writeOnce(path string, b []byte) error {
	dir, name := filepath.Dir(path), filepath.Base(path)
	var rnd [8]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return err
	}
	tmp := filepath.Join(dir, fmt.Sprintf(".%s.%d.%s.tmp", name, os.Getpid(), hex.EncodeToString(rnd[:])))
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp) }()
	_, werr := f.Write(b)
	if werr == nil {
		werr = f.Sync()
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		return werr
	}
	if err := os.Chmod(tmp, 0o444); err != nil {
		return err
	}
	if err := syncDir(dir); err != nil {
		return err
	}
	if err := os.Link(tmp, path); err != nil {
		return err
	}

	return syncDir(dir)
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()

	return d.Sync()
}

// LiveDecision is one answered request of the connector journal.
type LiveDecision struct {
	DecisionID    string   `json:"decision_id"`
	Episode       string   `json:"episode"`
	Incident      string   `json:"incident"`
	Action        string   `json:"action"`
	Target        string   `json:"target"`
	RequestedMode string   `json:"requested_mode"`
	EffectiveMode string   `json:"effective_mode"`
	Status        string   `json:"status"`
	FinalOutcome  string   `json:"final_outcome"`
	Tier          string   `json:"tier"`
	DecisionHash  string   `json:"decision_hash"`
	Executed      bool     `json:"executed"`
	ExecutionOK   bool     `json:"execution_ok"`
	Reasons       []string `json:"reasons"`
	ReceivedAt    string   `json:"received_at"`
	AnsweredAt    string   `json:"answered_at"`
	AuditSeq      int64    `json:"audit_seq"`
}

// LiveJournal is the verified head of the connector journal.
type LiveJournal struct {
	Configured bool   `json:"configured"`
	Entries    int    `json:"entries"`
	Head       string `json:"head"`
}

// LiveRemediationSet is the projection served on
// /api/v1/brain/odys/live-episode.
type LiveRemediationSet struct {
	Journal LiveJournal `json:"journal"`
	// Mode is the configured mode of the latest answer (AUTO_RECOVER or
	// OBSERVE, from the remediation policy); "" before the first one.
	Mode             string         `json:"mode"`
	Episode          string         `json:"episode"`
	Decisions        []LiveDecision `json:"decisions"`
	PendingApprovals int            `json:"pending_approvals"`
}

// ErrJournal is a journal that does not verify (or cannot be read).
var ErrJournal = errors.New("the connector journal does not verify")

// Live reads and verifies the connector journal and projects its answered
// requests (newest first; at most 100), optionally of one episode.
func (l *LiveRemediation) Live(episode string) (LiveRemediationSet, error) {
	out := LiveRemediationSet{Decisions: []LiveDecision{}, Episode: episode}
	if l.approvals != "" {
		set, _, err := l.Approvals()
		if err != nil {
			return out, err
		}
		for _, p := range set.Pending {
			if episode == "" || p.Episode == episode {
				out.PendingApprovals++
			}
		}
	}
	if l.journal == "" {
		out.Journal.Head = journalGenesis
		return out, nil
	}
	entries, head, err := readJournal(filepath.Join(l.journal, "AUDIT.jsonl"))
	if err != nil {
		return out, err
	}
	out.Journal = LiveJournal{Configured: true, Entries: len(entries), Head: head}
	requests := map[string]map[string]any{}
	for _, e := range entries {
		kind, did := str(e, "kind"), str(e, "decision_id")
		switch kind {
		case "REQUEST":
			if q, ok := e["request"].(map[string]any); ok && did != "" {
				requests[did] = q
			}
		case "RESPONSE":
			r, ok := e["response"].(map[string]any)
			if !ok || did == "" {
				continue
			}
			d := liveDecision(did, requests[did], r, e)
			if episode != "" && d.Episode != episode {
				continue
			}
			if m, ok := r["mode"].(map[string]any); ok && str(m, "configured") != "" {
				out.Mode = str(m, "configured")
			}
			out.Decisions = append(out.Decisions, d)
		}
	}
	for i, j := 0, len(out.Decisions)-1; i < j; i, j = i+1, j-1 {
		out.Decisions[i], out.Decisions[j] = out.Decisions[j], out.Decisions[i]
	}
	if len(out.Decisions) > liveDecisionsLimit {
		out.Decisions = out.Decisions[:liveDecisionsLimit]
	}

	return out, nil
}

func liveDecision(did string, q, r, e map[string]any) LiveDecision {
	d := LiveDecision{DecisionID: did, Status: str(r, "status"), FinalOutcome: str(r, "final_outcome"), DecisionHash: str(r, "decision_hash"),
		ReceivedAt: str(r, "received_at"), AnsweredAt: str(e, "at"), AuditSeq: num(e, "seq"), Reasons: []string{}}
	if q != nil {
		if c, ok := q["correlation"].(map[string]any); ok {
			d.Episode, d.Incident = str(c, "experiment_id"), str(c, "incident_id")
		}
		d.Action, d.Target, d.RequestedMode = actionOf(q["action"]).Type, targetKey(q["target"]), str(q, "requested_mode")
	}
	if m, ok := r["mode"].(map[string]any); ok {
		d.EffectiveMode = str(m, "effective")
	}
	if p, ok := r["policy"].(map[string]any); ok {
		d.Tier = str(p, "tier")
	}
	if x, ok := r["execution_record"].(map[string]any); ok {
		d.Executed = true
		d.ExecutionOK, _ = x["ok"].(bool)
	}
	if rs, ok := r["reasons"].([]any); ok {
		for _, x := range rs {
			if m, ok := x.(map[string]any); ok && str(m, "code") != "" {
				d.Reasons = append(d.Reasons, str(m, "code"))
			}
		}
	}

	return d
}

// readJournal reads AUDIT.jsonl and verifies it as the Engine does
// (engine.verify_audit): seq counts from 1, prev links each entry to the
// one before (genesis: 64 zeros), and sha256 is the sha256 of the entry
// without it in the connector's canonical JSON (common.canonical).
func readJournal(path string) ([]map[string]any, string, error) {
	st, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, journalGenesis, nil
	}
	if err != nil || !st.Mode().IsRegular() || st.Size() > journalMaxBytes {
		return nil, "", ErrJournal
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, "", ErrJournal
	}
	defer f.Close()
	br := bufio.NewReaderSize(io.LimitReader(f, journalMaxBytes+1), 1<<16)
	prev, out := journalGenesis, []map[string]any{}
	for {
		line, err := br.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			e, ok := verifyEntry(line, prev, len(out)+1)
			if !ok || len(out) >= journalMaxEntries {
				return nil, "", ErrJournal
			}
			prev = str(e, "sha256")
			out = append(out, e)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, "", ErrJournal
		}
	}

	return out, prev, nil
}

func verifyEntry(line []byte, prev string, seq int) (map[string]any, bool) {
	var e map[string]any
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.UseNumber()
	if dec.Decode(&e) != nil || e == nil {
		return nil, false
	}
	if str(e, "prev") != prev || num(e, "seq") != int64(seq) {
		return nil, false
	}
	want := str(e, "sha256")
	rest := make(map[string]any, len(e))
	for k, v := range e {
		if k != "sha256" {
			rest[k] = v
		}
	}
	var b bytes.Buffer
	if pyCanonical(&b, rest) != nil {
		return nil, false
	}
	sum := sha256.Sum256(b.Bytes())

	return e, hex.EncodeToString(sum[:]) == want
}

// pyCanonical writes v as the connector's canonical JSON:
// json.dumps(obj, sort_keys=True, separators=(',', ':'), ensure_ascii=True).
// Numbers are written as they were read (json.Number), which is how the
// journal wrote them.
func pyCanonical(b *bytes.Buffer, v any) error {
	switch x := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		if x {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case json.Number:
		b.WriteString(string(x))
	case string:
		pyString(b, x)
	case []any:
		b.WriteByte('[')
		for i, y := range x {
			if i > 0 {
				b.WriteByte(',')
			}
			if err := pyCanonical(b, y); err != nil {
				return err
			}
		}
		b.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		b.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				b.WriteByte(',')
			}
			pyString(b, k)
			b.WriteByte(':')
			if err := pyCanonical(b, x[k]); err != nil {
				return err
			}
		}
		b.WriteByte('}')
	default:
		return fmt.Errorf("brainplane: %T is not JSON", v)
	}

	return nil
}

// pyString is Python's ensure_ascii string encoding: printable ASCII as
// is, the short escapes, everything else \uXXXX (UTF-16, lowercase hex).
func pyString(b *bytes.Buffer, s string) {
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"':
			b.WriteString(`\"`)
		case r == '\\':
			b.WriteString(`\\`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r == '\b':
			b.WriteString(`\b`)
		case r == '\f':
			b.WriteString(`\f`)
		case r >= 0x20 && r <= 0x7e:
			b.WriteRune(r)
		case r > 0xffff:
			r1, r2 := utf16.EncodeRune(r)
			fmt.Fprintf(b, `\u%04x\u%04x`, r1, r2)
		default:
			fmt.Fprintf(b, `\u%04x`, r)
		}
	}
	b.WriteByte('"')
}

// IsApprovalPath accepts the POST routes of the approval decisions.
func IsApprovalPath(p string) bool { return approvalPathPattern.MatchString(p) }

// SetLiveRemediation attaches the live remediation state (nil: the routes
// answer UNAVAILABLE NOT_CONFIGURED).
func (s *Store) SetLiveRemediation(l *LiveRemediation) { s.liveRem = l }

func (s *Store) serveApprovals(w http.ResponseWriter, _ *http.Request) {
	if s.liveRem == nil || s.liveRem.approvals == "" {
		envelope.Write(w, http.StatusOK, envelope.Unavailable("NOT_CONFIGURED"))
		return
	}
	set, digest, err := s.liveRem.Approvals()
	if err != nil {
		envelope.Write(w, http.StatusOK, envelope.Unavailable("APPROVALS_UNREADABLE"))
		return
	}
	envelope.Write(w, http.StatusOK, envelope.Live(envelope.Source{Kind: envelope.SourceLiveJournal, Schema: ApprovalSetSchema, SHA256: digest}, set))
}

func (s *Store) decideApproval(w http.ResponseWriter, r *http.Request) {
	l := s.liveRem
	switch {
	case l == nil || l.approvals == "":
		envelope.WriteError(w, http.StatusNotFound, "not_configured")
		return
	case !l.writable:
		envelope.WriteError(w, http.StatusForbidden, "approvals_read_only")
		return
	case !httpx.SameOrigin(r):
		envelope.WriteError(w, http.StatusForbidden, "forbidden_origin")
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
	verdict := map[string]string{"approve": "APPROVED", "deny": "DENIED"}[r.PathValue("verdict")]
	d, err := l.Decide(r.PathValue("hash"), verdict, strings.TrimSpace(body.Reason))
	switch {
	case errors.Is(err, ErrApprovalNotPending):
		envelope.WriteError(w, http.StatusNotFound, "not_pending")
	case errors.Is(err, ErrApprovalDecided):
		envelope.WriteError(w, http.StatusConflict, "already_decided")
	case errors.Is(err, ErrApprovalExpired):
		envelope.WriteError(w, http.StatusConflict, "request_expired")
	case errors.Is(err, ErrApprovalInvalid):
		envelope.WriteError(w, http.StatusBadRequest, "bad_request")
	case err != nil:
		envelope.WriteError(w, http.StatusInternalServerError, "not_recorded")
	default:
		envelope.Write(w, http.StatusOK, envelope.Live(envelope.Source{Kind: envelope.SourceLiveJournal, Schema: ApprovalSchema, SHA256: d.SHA256}, d))
	}
}

func (s *Store) serveLiveRemediation(w http.ResponseWriter, r *http.Request) {
	if s.liveRem == nil {
		envelope.Write(w, http.StatusOK, envelope.Unavailable("NOT_CONFIGURED"))
		return
	}
	ep := r.URL.Query().Get("episode")
	if ep != "" && !episodeFilter.MatchString(ep) {
		badParam(w)
		return
	}
	set, err := s.liveRem.Live(ep)
	if errors.Is(err, ErrApprovalsUnreadable) {
		envelope.Write(w, http.StatusOK, envelope.Unavailable("APPROVALS_UNREADABLE"))
		return
	}
	if err != nil {
		envelope.Write(w, http.StatusOK, envelope.Unavailable("LIVE_JOURNAL_DOES_NOT_VERIFY"))
		return
	}
	envelope.Write(w, http.StatusOK, envelope.Live(envelope.Source{Kind: envelope.SourceLiveJournal, Schema: LiveRemediationSchema, SHA256: set.Journal.Head}, set))
}
