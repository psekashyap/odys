package evalserve

import (
	"encoding/json"
	"log"
	"net/http"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/authz"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/envelope"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/evalplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/httpx"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/server"
)

// Handler builds the evaluator server's routes. The cookie mode (Secure,
// __Host- prefix) is keys.Secure. Requests whose Host is not in hosts are
// refused before anything else; in release mode Prepared.Handler puts the
// release gate outside even that.
func Handler(brain *brainplane.Store, eval *evalplane.Store, keys *authz.Keyring, web http.Handler, lim httpx.Limits, origin httpx.OriginPolicy,
	hosts httpx.HostPolicy, now func() time.Time) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/meta", func(w http.ResponseWriter, r *http.Request) {
		// Before sign-in the evaluator server says only what it is and
		// whether its data is labelled synthetic; the bundle identity and
		// kind are evaluator metadata.
		synthetic := eval.Synthetic
		m := server.Meta{ServerKind: server.KindEvaluator, Synthetic: &synthetic}
		if p, err := keys.FromRequest(r, now()); err == nil {
			m.BundleID, m.BundleKind = eval.BundleID, eval.Descriptor.BundleKind
			m.Authenticated, m.Role, m.SessionExpires = true, p.Role, p.Expires.UTC().Format(time.RFC3339)
		}
		server.WriteMeta(w, m)
	})
	// Failed sign-ins share one bucket: an exhausted bucket refuses every
	// attempt (429) before any token is examined.
	failures := httpx.NewLimiter(0.2, 10)
	mux.HandleFunc("POST /api/v1/auth/session", func(w http.ResponseWriter, r *http.Request) {
		switch {
		case !origin.Allows(r):
			envelope.WriteError(w, http.StatusForbidden, "forbidden_origin")
			return
		case !httpx.JSONBody(r):
			envelope.WriteError(w, http.StatusUnsupportedMediaType, "unsupported_media_type")
			return
		case failures.Exhausted("signin"):
			w.Header().Set("Retry-After", "5")
			envelope.WriteError(w, http.StatusTooManyRequests, "rate_limited")
			return
		}
		var body struct {
			Token string `json:"token"`
		}
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&body); err != nil {
			envelope.WriteError(w, http.StatusBadRequest, "bad_request")
			return
		}
		p, err := keys.Verify(body.Token, now())
		if err != nil || p.Role != authz.RoleEvaluator {
			failures.Allow("signin")
			envelope.WriteError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		keys.SetCookie(w, body.Token, p)
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /api/v1/auth/logout", func(w http.ResponseWriter, r *http.Request) {
		if !origin.Allows(r) {
			envelope.WriteError(w, http.StatusForbidden, "forbidden_origin")
			return
		}
		// revoke server-side, not just in this browser: a copied cookie
		// stops working too
		keys.ClearCookie(w)
		if p, err := keys.FromRequest(r, now()); err == nil {
			if err := keys.Revoke(p, now()); err != nil {
				// never report a sign-out that is not durable; the keyring
				// has already revoked every earlier session (fail closed)
				log.Printf("evalserve: %v", err)
				envelope.WriteError(w, http.StatusServiceUnavailable, "revocation_not_persisted")
				return
			}
		}
		w.WriteHeader(http.StatusNoContent)
	})

	// The Brain plane on this server is gated like every evaluator route.
	brainMux := http.NewServeMux()
	brain.Register(brainMux)
	mux.Handle("/api/v1/brain/", eval.Authorize(func(w http.ResponseWriter, r *http.Request, _ authz.Principal) {
		brainMux.ServeHTTP(w, r)
	}))
	eval.Register(mux)
	server.RegisterOperator(mux)
	mux.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) {
		envelope.WriteError(w, http.StatusNotFound, "not_found")
	})
	if web != nil {
		mux.Handle("/", web)
	}
	allowPost := func(p string) bool {
		return p == "/api/v1/auth/session" || p == "/api/v1/auth/logout" || server.IsOperatorPath(p)
	}

	return httpx.HostGuard(httpx.Harden(httpx.Bound(mux, lim), allowPost), hosts)
}
