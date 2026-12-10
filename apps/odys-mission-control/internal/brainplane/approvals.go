package brainplane

// The live remediation state of this host, the only LIVE answers of this
// server (envelope.Live):
//
//   - the approvals of HIGH remediation actions: the write-once records
//     factory/connector/approvals.py keeps per decision hash
//     (<root>/<hash>/REQUEST-NNNN.json, odys.remediation-approval-request.v1,
//     and DECISION-NNNN.json, odys.remediation-approval.v1). A decision is
//     made by `./odys approve|deny <decision_hash>` (governance.py), as the
//     OS user who runs it; the approve/deny of this server for a session
//     token runs that same command (approvaldecisions.go), and nothing in
//     this package writes a record. The root and
//     every record in it must belong to the user this server runs as and be
//     writable by nobody else (approvals.py applies the same rule), else the
//     root is UNAVAILABLE; a root that does not exist yet holds no requests;
//   - the connector Engine's hash-chained journal (<state>/AUDIT.jsonl): each
//     entry's sha256 and its link to the previous one are recomputed here, as
//     the Engine computes them, before anything is served.
//
// Both are read when the request arrives. Nothing here executes an action.

import (
	"bufio"
	"bytes"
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
	"syscall"
	"time"
	"unicode/utf16"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/envelope"
)

// Schemas of the live remediation state.
const (
	ApprovalRequestSchema = "odys.remediation-approval-request.v1"
	ApprovalSchema        = "odys.remediation-approval.v1"
	// ApprovalSetSchema is this server's projection of the approvals root.
	ApprovalSetSchema = "odys.remediation-approvals.v1"
	// LiveRemediationSchema is this server's projection of the journal.
	LiveRemediationSchema = "odys.remediation-live.v1"
	// ApproverKindLocalUser is a decision of `./odys approve|deny` by the OS
	// user who ran it; ApproverKindCampaign is approve_high auto, recorded
	// with its source (approvals.py KINDS, AUTO_SOURCES).
	ApproverKindLocalUser = "local_user"
	ApproverKindCampaign  = "campaign_configuration"
	campaignApprover      = "campaign configuration"
)

// campaignSources are where an approve_high auto may come from: only the explicit run flag
// (connector/policy.py SOURCE_FLAG, connector/approvals.py AUTO_SOURCES).
var campaignSources = map[string]bool{"--approve-high flag": true}

const (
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
)

// ErrApprovalsUnreadable: the approvals root cannot be listed, or it or a
// record in it is not this user's own (another owner, group or world
// write, not a plain directory or file); nothing is served as LIVE then (an
// empty list would claim nothing is pending).
var ErrApprovalsUnreadable = errors.New("the approvals directory cannot be read or is not private to this user")

// LiveRemediation reads the live remediation state of this host.
type LiveRemediation struct {
	approvals string // the approvals root ("" when not configured)
	journal   string // the connector state directory ("" when not configured)
	user      string // the OS user this server runs as: the only local_user approver
	now       func() time.Time
	decisions *approvalDecisions // approve/deny for this session (approvaldecisions.go); nil: read only
}

// LiveRemediationConfig configures NewLiveRemediation.
type LiveRemediationConfig struct {
	ApprovalsDir   string // absolute; "" leaves the approval routes UNAVAILABLE; may not exist yet
	ConnectorState string // absolute, an existing directory; "" leaves the live view without a journal
	Now            func() time.Time
}

// NewLiveRemediation checks the configured directories: both absolute; the
// connector state an existing directory. The approvals root may not exist
// yet (a fresh host: no requests yet).
func NewLiveRemediation(c LiveRemediationConfig) (*LiveRemediation, error) {
	for _, d := range []string{c.ApprovalsDir, c.ConnectorState} {
		if d != "" && !filepath.IsAbs(d) {
			return nil, fmt.Errorf("brainplane: %q is not an absolute path", d)
		}
	}
	if d := c.ConnectorState; d != "" {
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

	return &LiveRemediation{approvals: c.ApprovalsDir, journal: c.ConnectorState, user: osUser(), now: now}, nil
}

// osUser is the name of the OS user this process runs as (approvals.py
// local_user()).
func osUser() string {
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
	DecisionHash string `json:"decision_hash"`
	Round        int    `json:"round"`
	Verdict      string `json:"verdict"`
	Approver     string `json:"approver"`
	ApproverKind string `json:"approver_kind"`
	// Source is where an approve_high auto came from (campaign_configuration
	// only; "" for a local_user decision).
	Source string `json:"source"`
	// Channel is where a person decided: cli or mission-control ("" before the field existed).
	Channel       string `json:"channel"`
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
	// NoRequestsYet: the approvals root does not exist yet (a fresh host);
	// nothing was ever requested.
	NoRequestsYet bool `json:"no_requests_yet"`
	// DecisionsEnabled: this server records approve/deny for a request that
	// carries its per-session token (EnableDecisions); else it only shows them.
	DecisionsEnabled bool `json:"decisions_enabled"`
}

type approvalRound struct {
	request, decision       map[string]any
	requestSHA, decisionSHA string
}

// private reports whether st is this user's own and writable by nobody
// else (no group or world write): the rule for the approvals root, each
// decision-hash directory and each record (approvals.py _private).
func private(st os.FileInfo) bool {
	sys, ok := st.Sys().(*syscall.Stat_t)

	return ok && int(sys.Uid) == os.Getuid() && st.Mode().Perm()&0o022 == 0
}

// readRecord reads one record; ok false when it is not a plain JSON record,
// private false when it is not this user's own (the root is then
// UNAVAILABLE).
func readRecord(p string) (rec map[string]any, sha string, ok, priv bool) {
	st, err := os.Lstat(p)
	if err != nil {
		return nil, "", false, true
	}
	if !st.Mode().IsRegular() || !private(st) {
		return nil, "", false, false
	}
	if st.Size() > approvalRecordMax {
		return nil, "", false, true
	}
	b, err := os.ReadFile(p)
	if err != nil || len(b) > approvalRecordMax {
		return nil, "", false, true
	}
	var m map[string]any
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if dec.Decode(&m) != nil || m == nil {
		return nil, "", false, true
	}
	sum := sha256.Sum256(b)

	return m, hex.EncodeToString(sum[:]), true, true
}

// rounds reads the rounds of one decision hash; ErrApprovalsUnreadable when
// its directory or a record in it is not this user's own.
func (l *LiveRemediation) rounds(h string) (map[int]*approvalRound, error) {
	out := map[int]*approvalRound{}
	d := filepath.Join(l.approvals, h)
	if st, err := os.Lstat(d); err != nil || !st.IsDir() || !private(st) {
		return nil, ErrApprovalsUnreadable
	}
	ents, err := os.ReadDir(d)
	if err != nil {
		return nil, ErrApprovalsUnreadable
	}
	for _, e := range ents {
		m := approvalFilePattern.FindStringSubmatch(e.Name())
		if m == nil {
			continue
		}
		n, _ := strconv.Atoi(m[2])
		rec, sha, ok, priv := readRecord(filepath.Join(d, e.Name()))
		if !priv {
			return nil, ErrApprovalsUnreadable
		}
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

	return out, nil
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
func (l *LiveRemediation) bound(h string, n int, r *approvalRound, now time.Time) bool {
	d := r.decision
	if d == nil || str(d, "schema") != ApprovalSchema || str(d, "decision_hash") != h || num(d, "round") != int64(n) ||
		str(d, "request_sha256") != r.requestSHA || (str(d, "verdict") != "APPROVED" && str(d, "verdict") != "DENIED") ||
		!l.approverOK(d) {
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

// approverOK: a local_user decision by the OS user this server runs as
// (`./odys approve|deny`), without a source; or the campaign configuration
// with one of its three sources (approvals.py check()).
func (l *LiveRemediation) approverOK(d map[string]any) bool {
	src, hasSrc := d["source"].(string)
	switch str(d, "approver_kind") {
	case ApproverKindLocalUser:
		return str(d, "approver") == l.user && d["source"] == nil
	case ApproverKindCampaign:
		return str(d, "approver") == campaignApprover && hasSrc && campaignSources[src]
	}

	return false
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
// A root that does not exist yet is NoRequestsYet.
func (l *LiveRemediation) Approvals() (ApprovalSet, string, error) {
	out := ApprovalSet{Pending: []ApprovalRequest{}, Decided: []ApprovalDecision{}}
	digest := sha256.New()
	st, err := os.Lstat(l.approvals)
	if errors.Is(err, os.ErrNotExist) {
		out.NoRequestsYet = true
		return out, hex.EncodeToString(digest.Sum(nil)), nil
	}
	if err != nil || !st.IsDir() || !private(st) {
		return ApprovalSet{}, "", ErrApprovalsUnreadable
	}
	ents, err := os.ReadDir(l.approvals)
	if err != nil {
		return ApprovalSet{}, "", ErrApprovalsUnreadable
	}
	now := l.now()
	for _, e := range ents {
		h := e.Name()
		if !decisionHashPattern.MatchString(h) {
			continue
		}
		rs, err := l.rounds(h)
		if err != nil {
			return ApprovalSet{}, "", err
		}
		n, r := current(rs)
		if r == nil {
			continue
		}
		fmt.Fprintf(digest, "%s/%d %s %s\n", h, n, r.requestSHA, r.decisionSHA)
		switch {
		case r.decision == nil:
			if exp, ok := parseISO(str(r.request, "expires_at")); ok && now.Before(exp) {
				out.Pending = append(out.Pending, requestOf(h, r))
			}
		case l.bound(h, n, r, now):
			d := r.decision
			out.Decided = append(out.Decided, ApprovalDecision{DecisionHash: h, Round: n, Verdict: str(d, "verdict"), Approver: str(d, "approver"),
				ApproverKind: str(d, "approver_kind"), Source: str(d, "source"), Channel: str(d, "channel"), DecidedAt: str(d, "decided_at"), ExpiresAt: str(d, "expires_at"),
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

// JournalExecution is what the verified connector journal of this host says
// of one executed connector decision: its answer carries an execution
// record. Label is the data state the journal earns (envelope.StateLive):
// read when the request arrived, its hash chain recomputed here.
type JournalExecution struct {
	ConnectorDecisionID string
	Episode             string
	AuditSeq            int64
	Status              string
	FinalOutcome        string
	ExecutionOK         bool
	Label               string
}

// Executions reads and verifies the connector journal and returns its
// executed answers by connector decision id; (nil, nil) when no connector
// state is configured, ErrJournal when the journal does not verify.
func (l *LiveRemediation) Executions() (map[string]JournalExecution, error) {
	if l == nil || l.journal == "" {
		return nil, nil
	}
	entries, _, err := readJournal(filepath.Join(l.journal, "AUDIT.jsonl"))
	if err != nil {
		return nil, err
	}
	requests, out := map[string]map[string]any{}, map[string]JournalExecution{}
	for _, e := range entries {
		did := str(e, "decision_id")
		switch str(e, "kind") {
		case "REQUEST":
			if q, ok := e["request"].(map[string]any); ok && did != "" {
				requests[did] = q
			}
		case "RESPONSE":
			r, ok := e["response"].(map[string]any)
			if !ok || did == "" {
				continue
			}
			if d := liveDecision(did, requests[did], r, e); d.Executed {
				out[did] = JournalExecution{ConnectorDecisionID: did, Episode: d.Episode, AuditSeq: d.AuditSeq, Status: d.Status,
					FinalOutcome: d.FinalOutcome, ExecutionOK: d.ExecutionOK, Label: string(envelope.StateLive)}
			}
		}
	}

	return out, nil
}

// Journaled reports whether a connector state is configured.
func (l *LiveRemediation) Journaled() bool { return l != nil && l.journal != "" }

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
	set.DecisionsEnabled = s.liveRem.decisions != nil
	envelope.Write(w, http.StatusOK, envelope.Live(envelope.Source{Kind: envelope.SourceLiveJournal, Schema: ApprovalSetSchema, SHA256: digest}, set))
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
