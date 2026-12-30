package oidc

// Integration tests against the fake IdP: full code flow, domain and
// no-email policies, group-based admin promotion, JWT handling on /mcp,
// session expiry pruning and logout. They need CB_TEST_DATABASE_URL and a
// running PostgreSQL; unit tests must pass without it.

import (
	"context"
	goidc "github.com/coreos/go-oidc/v3/oidc"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/lucasfth/company-brain/internal/store"
)

const testClientID = "test-client"
const testClientSecret = "***"

// testDatabaseURL returns the integration database URL, skipping when unset.
func testDatabaseURL(t *testing.T) string {
	t.Helper()
	u := os.Getenv("CB_TEST_DATABASE_URL")
	if u == "" {
		t.Skip("CB_TEST_DATABASE_URL not set")
	}
	return u
}

// setupFlowStore opens the integration store, recreates the schema and
// bootstraps the default tenant, returning the admin token.
func setupFlowStore(t *testing.T) (*store.Store, string) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, testDatabaseURL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if _, err := st.DB.Exec(ctx, `DROP SCHEMA public CASCADE; CREATE SCHEMA public`); err != nil {
		t.Fatal(err)
	}
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	adminTok, err := st.Bootstrap(ctx, "acme", "Acme", "root", 3600*1e9)
	if err != nil {
		t.Fatal(err)
	}
	return st, adminTok
}

// flowMux wires the manager onto the same routes main.go serves.
func flowMux(st *store.Store, cfg Config) http.Handler {
	m := &Manager{Cfg: cfg, St: st}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /auth/login", m.Login)
	mux.HandleFunc("GET /auth/callback", m.Callback)
	mux.HandleFunc("POST /auth/logout", m.Logout)
	return mux
}

func flowConfig(issuer string) Config {
	return Config{
		Issuer:       issuer,
		ClientID:     testClientID,
		ClientSecret: testClientSecret,
		RedirectURL:  "http://localhost:9999/auth/callback",
		NoEmail:      EmailReject,
	}
}

// clientNoRedirect is an http.Client that does not follow redirects.
func clientNoRedirect() *http.Client {
	return &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
}

// driveLogin runs the whole flow without a browser:
//  1. GET /auth/login  -> 302 to the IdP authorize endpoint (flow cookie set)
//  2. GET that endpoint -> the fake IdP redirects to the redirect_uri with
//     code and the echoed state
//  3. GET /auth/callback with the flow cookie -> 302 to the return URL
//     (session cookie set)
//
// It returns the callback response.
func driveLogin(t *testing.T, h http.Handler, srvURL string, returnTo string) *http.Response {
	t.Helper()
	c := clientNoRedirect()

	target := srvURL + "/auth/login"
	if returnTo != "" {
		target += "?return=" + url.QueryEscape(returnTo)
	}
	req, _ := http.NewRequest("GET", target, nil)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("login status = %d, want 302", resp.StatusCode)
	}
	loc := resp.Header.Get("Location")
	if !strings.HasPrefix(loc, srvURL+"/authorize") {
		t.Fatalf("login redirect = %q, want the IdP authorize endpoint", loc)
	}
	flow := resp.Cookies()

	// Hop 2: the fake IdP's authorize endpoint echoes state and a fixed code.
	req, _ = http.NewRequest("GET", loc, nil)
	resp, err = c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("authorize status = %d, want 302", resp.StatusCode)
	}
	cbLoc := resp.Header.Get("Location")

	// Hop 3: deliver the IdP's redirect to /auth/callback with the flow cookie.
	req, _ = http.NewRequest("GET", cbLoc, nil)
	for _, ck := range flow {
		req.AddCookie(ck)
	}
	resp, err = c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp
}

// sessionCookie returns the cb_session cookie from a response, or nil.
func sessionCookie(resp *http.Response) *http.Cookie {
	for _, c := range resp.Cookies() {
		if c.Name == store.CookieName {
			return c
		}
	}
	return nil
}

// oidcError returns the oidc_error query parameter of a callback redirect.
func oidcError(resp *http.Response) string {
	u, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		return ""
	}
	return u.Query().Get("oidc_error")
}

func TestFullCodeFlow(t *testing.T) {
	st, _ := setupFlowStore(t)
	idp := newFakeIdP(t)
	idp.claimsFor(map[string]any{
		"email": "alice@example.com", "email_verified": true, "name": "Alice",
		"nonce": "", // replaced per flow below
	})
	cfg := flowConfig(idp.issuer)
	h := flowMux(st, cfg)
	ts := httptest.NewServer(h)
	defer ts.Close()
	// The redirect URL must match where the callback actually arrives.
	cfg.RedirectURL = ts.URL + "/auth/callback"
	h = flowMux(st, cfg)
	ts.Config.Handler = h

	// The nonce check binds the ID token to the flow cookie; the fake IdP
	// cannot know it, so drive the flow manually and mint the token after
	// reading the nonce out of the authorize request is overkill instead:
	// claimsFor sets a nonce the test extracts from the login redirect.
	resp := driveLoginWithNonce(t, idp, ts.URL, "/private/notes")
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("callback status = %d, want 302", resp.StatusCode)
	}
	if e := oidcError(resp); e != "" {
		t.Fatalf("callback error: %s", e)
	}
	if loc, _ := url.Parse(resp.Header.Get("Location")); loc.Path != "/private/notes" {
		t.Fatalf("return location = %q, want /private/notes", resp.Header.Get("Location"))
	}
	ck := sessionCookie(resp)
	if ck == nil || ck.Value == "" {
		t.Fatal("no session cookie after login")
	}
	// The session must resolve to a linked principal with the email name.
	ws, err := st.WebSession(context.Background(), ck.Value)
	if err != nil {
		t.Fatal(err)
	}
	if ws.Source != "oidc" || ws.Name != "alice" || ws.Admin {
		t.Fatalf("session = %+v", ws)
	}
	// The token exchange must have carried the PKCE verifier.
	if idp.lastFormValue("code_verifier") == "" {
		t.Fatal("token request missing code_verifier")
	}
	if idp.lastFormValue("grant_type") != "authorization_code" {
		t.Fatalf("grant_type = %q", idp.lastFormValue("grant_type"))
	}
}

// driveLoginWithNonce performs the flow while teaching the fake IdP the
// nonce of this flow: the login redirect carries nonce=..., the fake reads
// it from the authorize query and stamps it into the ID token.
func driveLoginWithNonce(t *testing.T, idp *fakeIdP, appURL, returnTo string) *http.Response {
	t.Helper()
	c := clientNoRedirect()
	target := appURL + "/auth/login"
	if returnTo != "" {
		target += "?return=" + url.QueryEscape(returnTo)
	}
	req, _ := http.NewRequest("GET", target, nil)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("login status = %d, want 302", resp.StatusCode)
	}
	loc := resp.Header.Get("Location")
	q, _ := url.Parse(loc)
	idp.setNonce(q.Query().Get("nonce"))
	flow := resp.Cookies()

	req, _ = http.NewRequest("GET", loc, nil)
	resp, err = c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("authorize status = %d, want 302", resp.StatusCode)
	}
	cbLoc := resp.Header.Get("Location")

	req, _ = http.NewRequest("GET", cbLoc, nil)
	for _, ck := range flow {
		req.AddCookie(ck)
	}
	resp, err = c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp
}

func TestDomainRejection(t *testing.T) {
	st, _ := setupFlowStore(t)
	idp := newFakeIdP(t)
	cfg := flowConfig(idp.issuer)
	cfg.AllowedDomains = []string{"example.com"}
	ts := httptest.NewServer(flowMux(st, cfg))
	defer ts.Close()
	cfg.RedirectURL = ts.URL + "/auth/callback"
	ts.Config.Handler = flowMux(st, cfg)

	// Wrong domain: rejected.
	idp.claimsFor(map[string]any{"email": "mallory@evil.org", "email_verified": true})
	resp := driveLoginWithNonce(t, idp, ts.URL, "")
	if resp.StatusCode != http.StatusFound || oidcError(resp) != "login_failed" {
		t.Fatalf("wrong domain: status=%d err=%q", resp.StatusCode, oidcError(resp))
	}
	// Right domain: accepted.
	idp.claimsFor(map[string]any{"email": "alice@example.com", "email_verified": true, "name": "Alice"})
	resp = driveLoginWithNonce(t, idp, ts.URL, "")
	if resp.StatusCode != http.StatusFound || oidcError(resp) != "" {
		t.Fatalf("right domain: status=%d err=%q", resp.StatusCode, oidcError(resp))
	}
	if sessionCookie(resp) == nil {
		t.Fatal("no session cookie for allowed domain")
	}
}

func TestNoEmailPolicy(t *testing.T) {
	// OIDC_NO_EMAIL only bites when the domain policy is active: with
	// AllowedDomains set, a token without a verified email is rejected
	// unless the policy is "allow" (subject-only link).
	for _, tc := range []struct {
		policy EmailPolicy
		domain bool
		wantOK bool
	}{
		{EmailReject, true, false},
		{EmailAllow, true, true},
		{EmailReject, false, true}, // no domain policy: subject-only link works
	} {
		st, _ := setupFlowStore(t)
		idp := newFakeIdP(t)
		cfg := flowConfig(idp.issuer)
		cfg.NoEmail = tc.policy
		if tc.domain {
			cfg.AllowedDomains = []string{"example.com"}
		}
		// Pocket-ID-shaped token: no email claim, a groups claim instead.
		idp.claimsFor(map[string]any{"sub": "pocket-user", "groups": []any{"users"}})
		ts := httptest.NewServer(flowMux(st, cfg))
		defer ts.Close()
		cfg.RedirectURL = ts.URL + "/auth/callback"
		ts.Config.Handler = flowMux(st, cfg)

		resp := driveLoginWithNonce(t, idp, ts.URL, "")
		if tc.wantOK {
			if resp.StatusCode != http.StatusFound || oidcError(resp) != "" || sessionCookie(resp) == nil {
				t.Fatalf("%s domain=%v: expected success, status=%d err=%q", tc.policy, tc.domain, resp.StatusCode, oidcError(resp))
			}
		} else {
			if oidcError(resp) != "login_failed" {
				t.Fatalf("%s domain=%v: expected rejection, err=%q", tc.policy, tc.domain, oidcError(resp))
			}
		}
	}
}

func TestAdminGroupPromotion(t *testing.T) {
	st, _ := setupFlowStore(t)
	idp := newFakeIdP(t)
	cfg := flowConfig(idp.issuer)
	cfg.AdminGroup = "brain-admins"
	cfg.GroupsClaim = "custom:groups" // Pocket-ID-style namespaced claim
	idp.claimsFor(map[string]any{
		"sub": "root-1", "email": "root@example.com", "email_verified": true,
		"custom:groups": []any{"users", "brain-admins"},
	})
	ts := httptest.NewServer(flowMux(st, cfg))
	defer ts.Close()
	cfg.RedirectURL = ts.URL + "/auth/callback"
	ts.Config.Handler = flowMux(st, cfg)

	resp := driveLoginWithNonce(t, idp, ts.URL, "")
	if oidcError(resp) != "" || sessionCookie(resp) == nil {
		t.Fatalf("login failed: err=%q", oidcError(resp))
	}
	ws, err := st.WebSession(context.Background(), sessionCookie(resp).Value)
	if err != nil {
		t.Fatal(err)
	}
	if !ws.Admin {
		t.Fatal("admin group did not promote the principal")
	}
	// A non-member must not be promoted.
	idp.claimsFor(map[string]any{
		"sub": "eve-1", "email": "eve@example.com", "email_verified": true,
		"custom:groups": []any{"users"},
	})
	resp = driveLoginWithNonce(t, idp, ts.URL, "")
	ws, err = st.WebSession(context.Background(), sessionCookie(resp).Value)
	if err != nil {
		t.Fatal(err)
	}
	if ws.Admin {
		t.Fatal("non-member was promoted")
	}
}

func TestSessionExpiryPruningAndLogout(t *testing.T) {
	st, _ := setupFlowStore(t)
	idp := newFakeIdP(t)
	cfg := flowConfig(idp.issuer)
	ts := httptest.NewServer(flowMux(st, cfg))
	defer ts.Close()
	cfg.RedirectURL = ts.URL + "/auth/callback"
	ts.Config.Handler = flowMux(st, cfg)

	idp.claimsFor(map[string]any{"sub": "logout-user", "email": "bob@example.com", "email_verified": true, "name": "Bob"})
	resp := driveLoginWithNonce(t, idp, ts.URL, "")
	ck := sessionCookie(resp)
	if ck == nil {
		t.Fatal("no session cookie")
	}
	ctx := context.Background()

	// Backdate the session so it is expired but still present.
	if _, err := st.DB.Exec(ctx, `UPDATE web_sessions SET expires_at = now() - interval '1 hour' WHERE principal_id = (SELECT id FROM principals WHERE name='bob')`); err != nil {
		t.Fatal(err)
	}
	// An expired session no longer resolves.
	if _, err := st.WebSession(ctx, ck.Value); err == nil {
		t.Fatal("expired session still resolved")
	}
	// The maintenance prune removes it.
	n, err := st.PruneExpiredSessions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n < 1 {
		t.Fatalf("pruned %d sessions, want >=1", n)
	}

	// Logout with a live session: mint a fresh one first.
	idp.claimsFor(map[string]any{"sub": "logout-user2", "email": "carol@example.com", "email_verified": true, "name": "Carol"})
	resp = driveLoginWithNonce(t, idp, ts.URL, "")
	ck = sessionCookie(resp)
	req, _ := http.NewRequest("POST", ts.URL+"/auth/logout", nil)
	req.AddCookie(ck)
	lresp, err := clientNoRedirect().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	lresp.Body.Close()
	if lresp.StatusCode != http.StatusFound {
		t.Fatalf("logout status = %d, want 302", lresp.StatusCode)
	}
	// The cookie is cleared and the session is gone from the database.
	var cleared *http.Cookie
	for _, c := range lresp.Cookies() {
		if c.Name == store.CookieName {
			cleared = c
		}
	}
	if cleared == nil || cleared.MaxAge >= 0 {
		t.Fatalf("logout did not clear the session cookie: %+v", cleared)
	}
	if _, err := st.WebSession(ctx, ck.Value); err == nil {
		t.Fatal("session survived logout")
	}
}

func TestDiscoveryWithBaseIssuerURL(t *testing.T) {
	// The README tells operators to set OIDC_ISSUER to the base URL and let
	// go-oidc append /.well-known/openid-configuration. Prove discovery
	// succeeds with exactly that shape.
	idp := newFakeIdP(t) // issuer = <srv>, discovery at <srv>/.well-known/openid-configuration
	p, err := goidc.NewProvider(context.Background(), idp.issuer)
	if err != nil {
		t.Fatalf("discovery with base issuer URL: %v", err)
	}
	if p.Endpoint().AuthURL != idp.issuer+"/authorize" {
		t.Fatalf("auth endpoint = %q, want %q", p.Endpoint().AuthURL, idp.issuer+"/authorize")
	}
}

func TestDefaultRedirectToApp(t *testing.T) {
	// A login without a return parameter must land on the SPA, not the site
	// root: the site root is not served by this process.
	st, _ := setupFlowStore(t)
	idp := newFakeIdP(t)
	cfg := flowConfig(idp.issuer)
	ts := httptest.NewServer(flowMux(st, cfg))
	defer ts.Close()
	cfg.RedirectURL = ts.URL + "/auth/callback"
	ts.Config.Handler = flowMux(st, cfg)

	idp.claimsFor(map[string]any{"sub": "default-1", "email": "dave@example.com", "email_verified": true, "name": "Dave"})
	resp := driveLoginWithNonce(t, idp, ts.URL, "")
	if resp.StatusCode != http.StatusFound || oidcError(resp) != "" {
		t.Fatalf("login: status=%d err=%q", resp.StatusCode, oidcError(resp))
	}
	if loc, _ := url.Parse(resp.Header.Get("Location")); loc.Path != "/app/" {
		t.Fatalf("default redirect = %q, want /app/", resp.Header.Get("Location"))
	}
}

func TestReturnURLSurvivesIdPRedirect(t *testing.T) {
	// The session cookie must survive the redirect back from the IdP: the
	// callback response carries it, and it resolves to the logged-in user.
	st, _ := setupFlowStore(t)
	idp := newFakeIdP(t)
	cfg := flowConfig(idp.issuer)
	ts := httptest.NewServer(flowMux(st, cfg))
	defer ts.Close()
	cfg.RedirectURL = ts.URL + "/auth/callback"
	ts.Config.Handler = flowMux(st, cfg)

	idp.claimsFor(map[string]any{"sub": "survive-1", "email": "erin@example.com", "email_verified": true, "name": "Erin"})
	resp := driveLoginWithNonce(t, idp, ts.URL, "/app/graph")
	if resp.StatusCode != http.StatusFound || oidcError(resp) != "" {
		t.Fatalf("login: status=%d err=%q", resp.StatusCode, oidcError(resp))
	}
	if loc, _ := url.Parse(resp.Header.Get("Location")); loc.Path != "/app/graph" {
		t.Fatalf("redirect = %q, want /app/graph", resp.Header.Get("Location"))
	}
	ck := sessionCookie(resp)
	if ck == nil {
		t.Fatal("no session cookie on the callback response")
	}
	// Cookie flags that let the browser carry it across the redirect.
	if ck.SameSite != http.SameSiteLaxMode {
		t.Fatalf("session cookie SameSite = %v, want Lax", ck.SameSite)
	}
	if !ck.HttpOnly {
		t.Fatal("session cookie must be HttpOnly")
	}
	// And it resolves to the linked principal.
	ws, err := st.WebSession(context.Background(), ck.Value)
	if err != nil {
		t.Fatal(err)
	}
	if ws.Source != "oidc" || ws.Name != "erin" {
		t.Fatalf("session = %+v", ws)
	}
}

func TestLoginWithLiveSessionSkipsIdP(t *testing.T) {
	// A signed-in visitor hitting /auth/login goes straight to the intended
	// page with the existing session cookie intact: the IdP round trip is
	// skipped, so the session provably survives.
	st, _ := setupFlowStore(t)
	idp := newFakeIdP(t)
	cfg := flowConfig(idp.issuer)
	ts := httptest.NewServer(flowMux(st, cfg))
	defer ts.Close()
	cfg.RedirectURL = ts.URL + "/auth/callback"
	ts.Config.Handler = flowMux(st, cfg)

	idp.claimsFor(map[string]any{"sub": "live-1", "email": "fred@example.com", "email_verified": true, "name": "Fred"})
	resp := driveLoginWithNonce(t, idp, ts.URL, "/app/")
	ck := sessionCookie(resp)
	if ck == nil {
		t.Fatal("no session cookie")
	}

	c := clientNoRedirect()
	req, _ := http.NewRequest("GET", ts.URL+"/auth/login?return="+url.QueryEscape("/app/proposals"), nil)
	req.AddCookie(ck)
	resp2, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusFound {
		t.Fatalf("status = %d, want 302", resp2.StatusCode)
	}
	if loc := resp2.Header.Get("Location"); loc != "/app/proposals" {
		t.Fatalf("location = %q, want /app/proposals", loc)
	}
	// The original cookie was sent back unchanged: still live.
	if _, err := st.WebSession(context.Background(), ck.Value); err != nil {
		t.Fatalf("session died: %v", err)
	}
}
