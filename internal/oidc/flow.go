// Package oidc implements the authorization-code flow (PKCE, state, nonce)
// against an external identity provider and turns a verified login into an
// internal web session.
package oidc

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"sync"

	goidc "github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/lucasfth/company-brain/internal/store"
)

// Manager runs the OIDC login flow for one process.
//
// Multi-replica caveat: flow state lives in a signed cookie, not server
// memory, so any replica sharing the client secret can continue a flow.
// There is no shared cache and no affinity requirement.
type Manager struct {
	Cfg Config
	St  *store.Store
	Log *slog.Logger

	mu       sync.Mutex
	provider *goidc.Provider // cached discovery result
}

// provider returns the cached discovery provider for the configured issuer.
func (m *Manager) oidcProvider() (*goidc.Provider, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.provider == nil {
		p, err := goidc.NewProvider(context.Background(), m.Cfg.Issuer)
		if err != nil {
			return nil, err
		}
		m.provider = p
	}
	return m.provider, nil
}

// oauth2Config returns the x/oauth2 config for the discovery endpoints.
func (m *Manager) oauth2Config(p *goidc.Provider) *oauth2.Config {
	return &oauth2.Config{
		ClientID:     m.Cfg.ClientID,
		ClientSecret: m.Cfg.ClientSecret,
		RedirectURL:  m.Cfg.RedirectURL,
		Endpoint:     p.Endpoint(),
		Scopes:       []string{goidc.ScopeOpenID, "email", "profile"},
	}
}

// Login redirects the browser to the IdP's authorize endpoint, carrying the
// PKCE challenge, the CSRF state and the nonce in a signed flow cookie.
func (m *Manager) Login(w http.ResponseWriter, r *http.Request) {
	if m.Cfg.Issuer == "" {
		http.Error(w, "OIDC login is disabled", http.StatusServiceUnavailable)
		return
	}
	p, err := m.oidcProvider()
	if err != nil {
		m.serverError(w, "discovery failed")
		return
	}
	returnTo := safeReturn(r.URL.Query().Get("return"))
	// An already signed-in visitor never needs the IdP round trip: send them
	// straight to the intended page with their session intact.
	if c, err := r.Cookie(store.CookieName); err == nil && c.Value != "" {
		if ws, err := m.St.WebSession(r.Context(), c.Value); err == nil && ws != nil {
			http.Redirect(w, r, returnTo, http.StatusFound)
			return
		}
	}
	fs, err := newFlowState(returnTo)
	if err != nil {
		m.serverError(w, "state generation failed")
		return
	}
	och := m.oauth2Config(p)
	authURL := och.AuthCodeURL(fs.State,
		oauth2.SetAuthURLParam("nonce", fs.Nonce),
		oauth2.SetAuthURLParam("code_challenge", s256Challenge(fs.Verifier)),
		oauth2.SetAuthURLParam("code_challenge_method", "S256"),
	)
	setFlowCookie(w, r, m.Cfg.ClientSecret, fs)
	http.Redirect(w, r, authURL, http.StatusFound)
}

// defaultReturn is where a successful login lands without an explicit
// return parameter: the SPA, which serves its own login redirect loop
// through /auth/login?return=... when the session is gone.
const defaultReturn = "/app/"

// Callback handles the IdP redirect: verifies state, exchanges the code,
// verifies the ID token, links or creates the principal, and issues the
// web session cookie. On failure it redirects with a fixed error code and
// audits the attempt.
func (m *Manager) Callback(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("error") != "" {
		m.auditLogin(r, "oidc.login_failed", "provider returned an error")
		http.Redirect(w, r, "/?oidc_error=login_failed", http.StatusFound)
		return
	}
	if err := m.complete(w, r, q.Get("state"), q.Get("code")); err != nil {
		m.auditLogin(r, "oidc.login_failed", "callback failed")
		http.Redirect(w, r, "/?oidc_error=login_failed", http.StatusFound)
		return
	}
	http.Redirect(w, r, m.returnURL(r), http.StatusFound)
}

// returnURL is where the browser lands after a successful login. The flow
// cookie carries the intended destination; when the login started at the
// site root (no return parameter) it falls back to the SPA.
func (m *Manager) returnURL(r *http.Request) string {
	// The flow cookie carries the intended destination.
	c, err := r.Cookie(FlowCookieName)
	if err != nil {
		return defaultReturn
	}
	fs, err := decodeFlowState(m.Cfg.ClientSecret, c.Value)
	if err != nil {
		return defaultReturn
	}
	return safeReturn(fs.ReturnTo)
}

// safeReturn keeps a return location to a same-origin relative path. An
// empty value falls back to the SPA.
func safeReturn(returnTo string) string {
	if returnTo == "" {
		return defaultReturn
	}
	if !strings.HasPrefix(returnTo, "/") || strings.HasPrefix(returnTo, "//") ||
		strings.HasPrefix(returnTo, `/\`) {
		return defaultReturn
	}
	return returnTo
}

// serverError reports a fixed internal message; the real error goes to logs.
func (m *Manager) serverError(w http.ResponseWriter, msg string) {
	m.log().Error("oidc: "+msg, "err", msg)
	http.Error(w, "internal error", http.StatusInternalServerError)
}

func (m *Manager) log() *slog.Logger {
	if m.Log == nil {
		return slog.Default()
	}
	return m.Log
}

// auditLogin records a login attempt. detail must never contain the error
// text from the IdP, which may echo user data back.
func (m *Manager) auditLogin(r *http.Request, action, detail string) {
	var id *store.Identity
	if tid, err := m.St.TenantID(r.Context(), m.Cfg.Tenant); err == nil {
		id = &store.Identity{TenantID: tid}
	}
	if id == nil {
		// Tenant unresolved: log instead of writing a bogus audit row.
		m.log().Warn("oidc: unresolved tenant, skipping audit", "action", action)
		return
	}
	m.St.Audit(r.Context(), id, action, r.URL.Path, map[string]any{"reason": detail})
}
