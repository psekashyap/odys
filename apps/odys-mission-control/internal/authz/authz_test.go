package authz

import (
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)

func keyring(t *testing.T) (*Keyring, string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "session.key")
	if err := NewKeyFile(p); err != nil {
		t.Fatal(err)
	}
	k, err := LoadKey(p)
	if err != nil {
		t.Fatal(err)
	}

	return k, p
}

func TestKeyFileCustody(t *testing.T) {
	_, p := keyring(t)
	if err := NewKeyFile(p); err == nil {
		t.Fatal("NewKeyFile overwrote an existing key")
	}
	if err := os.Chmod(p, 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadKey(p); err == nil {
		t.Fatal("group-readable key accepted")
	}
	link := filepath.Join(t.TempDir(), "link")
	_ = os.Chmod(p, 0o600)
	_ = os.Symlink(p, link)
	if _, err := LoadKey(link); err == nil {
		t.Fatal("symlinked key accepted")
	}
}

func TestRotation(t *testing.T) {
	old, oldPath := keyring(t)
	oldTok, _ := old.Mint(RoleEvaluator, "a", time.Hour, t0)
	cur, curPath := keyring(t)
	if _, err := cur.Verify(oldTok, t0); !errors.Is(err, ErrBadToken) {
		t.Fatalf("token of an unloaded key accepted: %v", err)
	}
	if err := cur.AddVerifyOnly(oldPath); err != nil {
		t.Fatal(err)
	}
	if err := cur.AddVerifyOnly(curPath); err == nil {
		t.Fatal("the signing key was added again as a previous key")
	}
	// a retired key vouches only once its rotation instant is known (the
	// store records it, or the process start without a store)
	if _, err := cur.Verify(oldTok, t0.Add(time.Minute)); !errors.Is(err, ErrRevoked) {
		t.Fatalf("a previous key without a rotation instant vouched: %v", err)
	}
	cur.RetireAt(t0.Add(time.Minute))
	if _, err := cur.Verify(oldTok, t0.Add(2*time.Minute)); err != nil {
		t.Fatalf("session of the previous key refused during rotation: %v", err)
	}
	newTok, _ := cur.Mint(RoleEvaluator, "a", time.Hour, t0)
	if !strings.Contains(decodeKid(t, newTok), cur.KeyID()) || cur.KeyID() == old.KeyID() {
		t.Fatal("new sessions are not signed with the current key")
	}
	if _, err := old.Verify(newTok, t0); !errors.Is(err, ErrBadToken) {
		t.Fatal("the previous key verifies sessions of the new key")
	}
}

func decodeKid(t *testing.T, tok string) string {
	t.Helper()
	p, _, _ := strings.Cut(tok, ".")
	b, err := base64.RawURLEncoding.DecodeString(p)
	if err != nil {
		t.Fatal(err)
	}

	return string(b)
}

func TestRevocation(t *testing.T) {
	k, _ := keyring(t)
	a, _ := k.Mint(RoleEvaluator, "a", time.Hour, t0)
	b, _ := k.Mint(RoleEvaluator, "b", time.Hour, t0)
	pa, err := k.Verify(a, t0)
	if err != nil {
		t.Fatal(err)
	}
	k.Revoke(pa, t0)
	if _, err := k.Verify(a, t0.Add(time.Minute)); !errors.Is(err, ErrRevoked) {
		t.Fatalf("revoked session accepted: %v", err)
	}
	if _, err := k.Verify(b, t0.Add(time.Minute)); err != nil {
		t.Fatalf("another session was revoked too: %v", err)
	}
	// not-before revokes everything issued earlier
	if err := k.SetNotBefore(t0.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := k.Verify(b, t0.Add(time.Minute)); !errors.Is(err, ErrRevoked) {
		t.Fatalf("session issued before not-before accepted: %v", err)
	}
	later, _ := k.Mint(RoleEvaluator, "c", time.Hour, t0.Add(2*time.Second))
	if _, err := k.Verify(later, t0.Add(time.Minute)); err != nil {
		t.Fatalf("session issued after not-before refused: %v", err)
	}
}

func TestRevocationSetFullFailsClosed(t *testing.T) {
	k, _ := keyring(t)
	keep, _ := k.Mint(RoleEvaluator, "keep", time.Hour, t0)
	for i := 0; i <= maxRevoked; i++ {
		tok, _ := k.Mint(RoleEvaluator, "x", time.Hour, t0)
		p, _ := k.Verify(tok, t0)
		k.Revoke(p, t0)
	}
	if _, err := k.Verify(keep, t0); !errors.Is(err, ErrRevoked) {
		t.Fatalf("a full revocation set must revoke every earlier session: %v", err)
	}
	if len(k.revoked) > maxRevoked {
		t.Fatalf("revocation set grew to %d", len(k.revoked))
	}
}

func TestTokenValidation(t *testing.T) {
	k, _ := keyring(t)
	tok, _ := k.Mint(RoleEvaluator, "a", time.Hour, t0)
	if _, err := k.Verify(tok, t0.Add(2*time.Hour)); !errors.Is(err, ErrExpired) {
		t.Errorf("expired: %v", err)
	}
	future, _ := k.Mint(RoleEvaluator, "a", time.Hour, t0.Add(10*time.Minute))
	if _, err := k.Verify(future, t0); !errors.Is(err, ErrBadToken) {
		t.Errorf("issued in the future: %v", err)
	}
	if _, err := k.Verify(strings.Repeat("a", 2000), t0); !errors.Is(err, ErrBadToken) {
		t.Errorf("oversized: %v", err)
	}
}

func TestCookieAttributes(t *testing.T) {
	k, _ := keyring(t)
	tok, _ := k.Mint(RoleEvaluator, "a", time.Hour, t0)
	p, _ := k.Verify(tok, t0)
	for _, secure := range []bool{false, true} {
		k.Secure = secure
		rec := httptest.NewRecorder()
		k.SetCookie(rec, tok, p)
		c := rec.Result().Cookies()[0]
		want := CookieName
		if secure {
			want = SecureCookieName
		}
		if c.Name != want || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Path != "/" || c.Domain != "" || c.Secure != secure {
			t.Errorf("secure=%v: cookie %+v", secure, c)
		}
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.AddCookie(&http.Cookie{Name: CookieName, Value: tok})
		if _, err := k.FromRequest(req, t0); secure && err == nil {
			t.Error("a secure deployment accepted the plain cookie name")
		}
	}
}
