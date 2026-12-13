// Package authz is the server-side authorization of the evaluator service
// (odys.authz.v1). A session is an HMAC-SHA256-signed, short-lived token
// minted offline by the operator; the browser only ever holds it in an
// HttpOnly, SameSite=Strict cookie. There is no role escalation path: the
// operator role is defined but grants no action in v1.
//
// Lifecycle: every token names the key that signed it (kid). Rotation keeps
// the previous key verify-only for at most MaxTTL after the rotation, for
// tokens issued before it; signing out revokes the token server-side until
// it expires; --sessions-not-before revokes every session issued earlier.
// Every start revokes every session issued before it (the restart cutoff);
// with a revocation file (revstore.go) revocations and cutoffs are durable
// within a run, and sessions survive a clean restart only under a
// root-owned witness. A signed-out token can never regain validity.
package authz

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

// Schema identifies the session claims.
const Schema = "odys.authz.v1"

// Roles.
const (
	RoleBrainViewer = "brain_viewer"
	RoleEvaluator   = "evaluator"
	RoleOperator    = "operator"
)

// CookieName is the session cookie on a loopback (plain HTTP) deployment.
// SecureCookieName is used behind TLS: the __Host- prefix makes browsers
// refuse it without Secure, with a Domain, or with a Path other than /.
const (
	CookieName       = "odys_session"
	SecureCookieName = "__Host-odys_session"
)

// MaxTTL bounds any session lifetime.
const MaxTTL = 8 * time.Hour

// maxRevoked bounds the revocation set; when it is full every session
// issued so far is revoked instead (fail closed).
const maxRevoked = 4096

var (
	ErrNoSession = errors.New("no_session")
	ErrBadToken  = errors.New("bad_token")
	ErrExpired   = errors.New("expired")
	ErrRevoked   = errors.New("revoked")
	ErrRole      = errors.New("forbidden_role")
)

// Claims are the signed session contents.
type Claims struct {
	Schema   string `json:"schema"`
	KeyID    string `json:"kid"`
	Role     string `json:"role"`
	Subject  string `json:"sub"`
	IssuedAt int64  `json:"iat"`
	// IssuedAtMs is the issue instant in milliseconds; session cutoffs
	// (restart, not-before) compare at this precision.
	IssuedAtMs int64  `json:"iat_ms"`
	Expires    int64  `json:"exp"`
	Nonce      string `json:"nonce"`
}

// Principal is the authenticated caller of a request.
type Principal struct {
	Role    string
	Subject string
	Expires time.Time
	nonce   string
	exp     int64
}

type key struct {
	id  string
	key []byte
}

// Keyring holds the signing key, verify-only previous keys and the
// revocation state of one server process.
type Keyring struct {
	current key
	verify  []key
	// Secure selects the __Host- cookie (TLS deployments).
	Secure bool

	mu        sync.Mutex
	revoked   map[string]int64 // nonce -> exp
	notBefore int64
	// rotations records, per retired (verify-only) key id, the instant it
	// was retired: its tokens are accepted only if issued before that and
	// only until MaxTTL after it.
	rotations map[string]int64
	store     *os.File // revocation file (revstore.go), or nil
	storePath string
	storeID   string   // the store's genesis id (revstore.go)
	chain     string   // the mac of the last record written (revstore.go)
	startMs   int64    // this run's start, as recorded in the store
	storeLock *os.File // exclusive owner lock on <store>.lock
	dirty     bool     // a revocation failed to persist during this run
	closed    bool     // Close ran: nothing more can be persisted
	// cutoffReason says why this start revoked earlier sessions.
	cutoffReason string
	// started is the wall time this keyring was loaded and startedMono the
	// same instant on the monotonic clock: together a floor for pruning
	// revocations that a forward clock step cannot raise.
	started, startedMono time.Time
}

func keyIDOf(k []byte) string {
	s := sha256.Sum256(append([]byte(Schema+".kid\x00"), k...))

	return hex.EncodeToString(s[:8])
}

func readKey(path string) ([]byte, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() || fi.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("authz: key file %s must be a regular file readable by its owner only", path)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	b = bytes.TrimSpace(b)
	if dec, err := hex.DecodeString(string(b)); err == nil {
		b = dec
	}
	if len(b) < 32 {
		return nil, errors.New("authz: key must be at least 32 bytes")
	}

	return b, nil
}

// LoadKey reads the signing key file, which must be a regular file of mode
// 0400/0600 holding at least 32 bytes (hex or raw).
func LoadKey(path string) (*Keyring, error) {
	b, err := readKey(path)
	if err != nil {
		return nil, err
	}
	k := key{id: keyIDOf(b), key: b}

	now := time.Now()

	return &Keyring{current: k, verify: []key{k}, revoked: map[string]int64{}, rotations: map[string]int64{}, started: now, startedMono: now}, nil
}

// AddVerifyOnly accepts sessions signed by the key at path (the previous
// key during a rotation) without ever signing with it, for tokens issued
// before the rotation and for at most MaxTTL after it. The rotation
// instant is this process's start (recorded durably by OpenStore, or kept
// in memory without a store: see RetireAt).
func (k *Keyring) AddVerifyOnly(path string) error {
	b, err := readKey(path)
	if err != nil {
		return err
	}
	id := keyIDOf(b)
	for _, v := range k.verify {
		if v.id == id {
			return errors.New("authz: the previous key equals a key already loaded")
		}
	}
	k.verify = append(k.verify, key{id: id, key: b})

	return nil
}

// RetireAt records now as the rotation instant of every verify-only key
// that has none yet (a process without a revocation store; with one,
// OpenStore records it durably).
func (k *Keyring) RetireAt(now time.Time) {
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, v := range k.verify {
		if v.id != k.current.id {
			if _, ok := k.rotations[v.id]; !ok {
				k.rotations[v.id] = now.UnixMilli()
			}
		}
	}
}

// KeyID is the id of the signing key.
func (k *Keyring) KeyID() string { return k.current.id }

// SetNotBefore revokes every session issued at or before t (millisecond
// precision). With a revocation store the cutoff is persisted before it is
// relied on; a persistence failure is returned, and the caller must not
// serve.
func (k *Keyring) SetNotBefore(t time.Time) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if t.UnixMilli() <= k.notBefore {
		return nil
	}
	k.notBefore = t.UnixMilli()
	if k.store == nil {
		return nil
	}
	if err := k.appendLocked(revRecord{NotBeforeMs: k.notBefore}); err != nil {
		k.dirty = true

		return fmt.Errorf("%w: cannot persist the cutoff: %v", ErrRevocationStore, err)
	}

	return nil
}

// NewKeyFile writes a fresh random 32-byte hex key with mode 0600.
func NewKeyFile(path string) error {
	k := make([]byte, 32)
	if _, err := rand.Read(k); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write([]byte(hex.EncodeToString(k) + "\n")); err != nil {
		f.Close()
		return err
	}

	return f.Close()
}

// Mint signs a session for role valid for ttl (bounded by MaxTTL).
func (k *Keyring) Mint(role, subject string, ttl time.Duration, now time.Time) (string, error) {
	if role != RoleEvaluator && role != RoleBrainViewer {
		return "", ErrRole
	}
	if ttl <= 0 || ttl > MaxTTL {
		ttl = MaxTTL
	}
	n := make([]byte, 12)
	if _, err := rand.Read(n); err != nil {
		return "", err
	}
	c := Claims{Schema: Schema, KeyID: k.current.id, Role: role, Subject: subject, IssuedAt: now.Unix(), IssuedAtMs: now.UnixMilli(),
		Expires: now.Add(ttl).Unix(), Nonce: hex.EncodeToString(n)}
	payload, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	p := base64.RawURLEncoding.EncodeToString(payload)

	return p + "." + base64.RawURLEncoding.EncodeToString(sign(k.current.key, p)), nil
}

func sign(key []byte, p string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(Schema + "\x00" + p))

	return m.Sum(nil)
}

// Verify checks signature, schema, role, lifetime and revocation of token.
func (k *Keyring) Verify(token string, now time.Time) (Principal, error) {
	if len(token) > 1024 {
		return Principal{}, ErrBadToken
	}
	p, s, ok := strings.Cut(token, ".")
	if !ok {
		return Principal{}, ErrBadToken
	}
	sig, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return Principal{}, ErrBadToken
	}
	payload, err := base64.RawURLEncoding.DecodeString(p)
	if err != nil {
		return Principal{}, ErrBadToken
	}
	var c Claims
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil || c.Schema != Schema {
		return Principal{}, ErrBadToken
	}
	var signer []byte
	for _, v := range k.verify {
		if v.id == c.KeyID {
			signer = v.key
		}
	}
	if signer == nil || !hmac.Equal(sig, sign(signer, p)) {
		return Principal{}, ErrBadToken
	}
	if c.KeyID != k.current.id {
		// a retired key: only tokens issued before the rotation, and only
		// within one session lifetime of it
		k.mu.Lock()
		rot, ok := k.rotations[c.KeyID]
		k.mu.Unlock()
		if !ok || c.IssuedAtMs >= rot || now.UnixMilli() >= rot+MaxTTL.Milliseconds() {
			return Principal{}, ErrRevoked
		}
	}
	if c.Role != RoleEvaluator && c.Role != RoleBrainViewer {
		return Principal{}, ErrRole
	}
	if c.Expires-c.IssuedAt > int64(MaxTTL/time.Second) || c.IssuedAt > now.Unix()+60 || len(c.Nonce) != 24 ||
		c.IssuedAtMs <= 0 || floorDiv(c.IssuedAtMs, 1000) != c.IssuedAt {
		return Principal{}, ErrBadToken
	}
	if now.Unix() >= c.Expires {
		return Principal{}, ErrExpired
	}
	k.mu.Lock()
	_, revoked := k.revoked[c.Nonce]
	early := c.IssuedAtMs <= k.notBefore
	k.mu.Unlock()
	if revoked || early {
		return Principal{}, ErrRevoked
	}

	return Principal{Role: c.Role, Subject: c.Subject, Expires: time.Unix(c.Expires, 0), nonce: c.Nonce, exp: c.Expires}, nil
}

// Revoke makes p's session invalid until it expires, in memory and, with a
// revocation file, durably before it returns. If the revocation set is
// full, or the record cannot be persisted, every session issued up to now
// is revoked instead (fail closed); a persistence error is returned after
// that fallback has been applied in memory.
func (k *Keyring) Revoke(p Principal, now time.Time) error {
	if p.nonce == "" {
		return nil
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.closed && k.storePath != "" {
		// a request still running after the store closed (a timed-out
		// shutdown): the revocation cannot be made durable, so it is never
		// reported as such
		k.notBefore = max(k.notBefore, now.UnixMilli())
		k.dirty = true

		return fmt.Errorf("authz: revocation not persisted, every earlier session revoked instead: %w", errStoreUnavailable)
	}
	// expired revocations are pruned by the earlier of the wall clock and
	// the process's own elapsed time, so a wall clock stepped forward (then
	// corrected) cannot drop a revocation before the token really expires
	floor := k.started.Add(time.Since(k.startedMono))
	if floor.After(now) {
		floor = now
	}
	for n, exp := range k.revoked {
		if exp <= floor.Unix() {
			delete(k.revoked, n)
		}
	}
	if len(k.revoked) >= maxRevoked {
		k.notBefore = max(k.notBefore, now.UnixMilli())
		clear(k.revoked)
		if err := k.compactLocked(); err != nil {
			k.dirty = true

			return fmt.Errorf("authz: revocation not persisted, every earlier session revoked instead: %w", err)
		}

		return nil
	}
	k.revoked[p.nonce] = p.exp
	if err := k.appendLocked(revRecord{Nonce: p.nonce, Exp: p.exp}); err != nil {
		// Fail closed now, and on the next start: a dirty run never writes
		// its clean-shutdown record, so the next process revokes every
		// session issued before it (revstore.go).
		k.notBefore = max(k.notBefore, now.UnixMilli())
		k.dirty = true

		return fmt.Errorf("authz: revocation not persisted, every earlier session revoked instead: %w", err)
	}

	return nil
}

func floorDiv(a, b int64) int64 {
	q := a / b
	if (a%b != 0) && ((a < 0) != (b < 0)) {
		q--
	}

	return q
}

// CookieName returns the session cookie name for this deployment.
func (k *Keyring) CookieName() string {
	if k.Secure {
		return SecureCookieName
	}

	return CookieName
}

// FromRequest authenticates the session cookie of r.
func (k *Keyring) FromRequest(r *http.Request, now time.Time) (Principal, error) {
	c, err := r.Cookie(k.CookieName())
	if err != nil {
		return Principal{}, ErrNoSession
	}

	return k.Verify(c.Value, now)
}

// SetCookie stores a verified token on w: HttpOnly, SameSite=Strict,
// Path=/, no Domain, and Secure with the __Host- prefix behind TLS.
func (k *Keyring) SetCookie(w http.ResponseWriter, token string, p Principal) {
	http.SetCookie(w, &http.Cookie{Name: k.CookieName(), Value: token, Path: "/", HttpOnly: true, Secure: k.Secure,
		SameSite: http.SameSiteStrictMode, Expires: p.Expires})
}

// ClearCookie removes the session cookie.
func (k *Keyring) ClearCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{Name: k.CookieName(), Value: "", Path: "/", HttpOnly: true, Secure: k.Secure,
		SameSite: http.SameSiteStrictMode, MaxAge: -1})
}
