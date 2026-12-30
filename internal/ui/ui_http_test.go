package ui

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/lucasfth/company-brain/internal/acl"
	"github.com/lucasfth/company-brain/internal/store"
)

// TestUIHTTP exercises every admin UI flow over httptest: login (good, bad,
// non-admin), CSRF rejection, create user, grant folder, create and revoke a
// token, accept a proposal, and a settings update. Each flow must land an
// audit row.
func TestUIHTTP(t *testing.T) {
	dbURL := os.Getenv("CB_TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("CB_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	st, err := store.Open(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.DB.Exec(ctx, `DROP SCHEMA public CASCADE; CREATE SCHEMA public`); err != nil {
		t.Fatal(err)
	}
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	adminTok, err := st.Bootstrap(ctx, "acme", "Acme", "root", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := st.Authenticate(ctx, adminTok)
	if err != nil {
		t.Fatal(err)
	}
	u, err := New(st, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	// The UI handler serves relative paths; main mounts it under /admin.
	mux := http.NewServeMux()
	mux.Handle("/admin/", http.StripPrefix("/admin", u.Handler()))
	ts := httptest.NewServer(mux)
	defer ts.Close()
	tsURL := ts.URL

	// post issues a form POST carrying the jar's cookies and returns the body.
	post := func(jar *cookieJarHolder, path string, form url.Values) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, tsURL+path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		resp, err := jar.client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		code := resp.StatusCode
		body := readBody(resp)
		return code, body
	}
	get := func(jar *cookieJarHolder, path string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, tsURL+path, nil)
		resp, err := jar.client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		code := resp.StatusCode
		body := readBody(resp)
		return code, body
	}

	// --- login: bad token ---
	jar := newJar(t)
	if code, body := get(jar, "/admin/login"); code != http.StatusOK || !strings.Contains(body, `name="token"`) {
		t.Fatalf("login page: %d", code)
	}
	loginCSRF := cookieValue(t, jar.Jar, tsURL, csrfCookie)
	if loginCSRF == "" {
		t.Fatal("no csrf cookie from login page")
	}
	if code, _ := post(jar, "/admin/login", url.Values{"csrf": {loginCSRF}, "token": {"cb_nope"}}); code != http.StatusForbidden {
		t.Fatalf("bad token: %d", code)
	}
	if cookieValue(t, jar.Jar, tsURL, store.SessionCookie) != "" {
		t.Fatal("session cookie after bad token")
	}

	// --- login: read-capped token is refused before any session row ---
	if err := st.CreatePrincipal(ctx, admin, "user", "reader", false); err != nil {
		t.Fatal(err)
	}
	readerTok, _, err := st.CreateToken(ctx, admin, "reader", "reader-tok", acl.Read, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	jarR := newJar(t)
	get(jarR, "/admin/login")
	if code, _ := post(jarR, "/admin/login", url.Values{"csrf": {cookieValue(t, jarR.Jar, tsURL, csrfCookie)}, "token": {readerTok}}); code != http.StatusForbidden {
		t.Fatalf("read-capped login: %d", code)
	}
	if cookieValue(t, jarR.Jar, tsURL, store.SessionCookie) != "" {
		t.Fatal("session cookie for read-capped token")
	}
	// The read-capped principal cannot open admin pages either (no session).
	if code, _ := get(jarR, "/admin/users"); code != http.StatusSeeOther {
		t.Fatalf("read-capped page: %d", code)
	}
	tokBefore := countAudit(t, st, ctx, "admin_create_token")

	// --- login: good admin token ---
	if code, _ := post(jar, "/admin/login", url.Values{"csrf": {loginCSRF}, "token": {adminTok}}); code != http.StatusSeeOther {
		t.Fatalf("good token: %d", code)
	}
	sess := cookieValue(t, jar.Jar, tsURL, store.SessionCookie)
	if sess == "" {
		t.Fatal("no session cookie after login")
	}
	if n := countAudit(t, st, ctx, "ui.login"); n != 1 {
		t.Fatalf("audit ui.login: %d", n)
	}
	csrf := sessionCSRF(t, st, ctx, sess)

	// The reader user already landed one admin_create_principal row, so this
	// counts deltas rather than absolutes. Capture the baseline BEFORE the
	// rejected POST so a row written by that request would be detected.
	before := countAudit(t, st, ctx, "admin_create_principal")
	if code, _ := post(jar, "/admin/users", url.Values{"csrf": {"wrong"}, "action": {"create"}, "kind": {"user"}, "name": {"zoe"}}); code != http.StatusForbidden {
		t.Fatalf("csrf reject: %d", code)
	}
	if n := countAudit(t, st, ctx, "admin_create_principal"); n != before {
		t.Fatalf("audit after csrf reject: %d", n)
	}

	// --- create user ---
	if code, body := post(jar, "/admin/users", url.Values{"csrf": {csrf}, "action": {"create"}, "kind": {"user"}, "name": {"bob"}}); code != http.StatusOK || !strings.Contains(body, ">bob<") {
		t.Fatalf("create user: %d", code)
	}
	if n := countAudit(t, st, ctx, "admin_create_principal"); n != before+1 {
		t.Fatalf("audit create user: %d", n)
	}

	// --- grant folder: bob may propose on company/docs/ ---
	if code, _ := post(jar, "/admin/folders", url.Values{"csrf": {csrf}, "action": {"grant"}, "subject": {"bob"}, "new_folder": {"company/docs/"}, "level": {"propose"}}); code != http.StatusOK {
		t.Fatalf("grant: %d", code)
	}
	if n := countAudit(t, st, ctx, "admin_grant"); n != 1 {
		t.Fatalf("audit grant: %d", n)
	}

	// --- create token for bob (propose cap) ---
	code, body := post(jar, "/admin/tokens", url.Values{"csrf": {csrf}, "action": {"create"}, "user": {"bob"}, "label": {"bob-tok"}, "level": {"propose"}})
	if code != http.StatusOK || !strings.Contains(body, "cb_") {
		t.Fatalf("create token: %d", code)
	}
	// reader-tok already landed one admin_create_token row: count the delta.
	if n := countAudit(t, st, ctx, "admin_create_token"); n != tokBefore+1 {
		t.Fatalf("audit create token: %d", n)
	}

	// --- revoke that token ---
	tid := tokenIDFor(t, st, ctx, "bob-tok")
	if code, _ := post(jar, "/admin/tokens", url.Values{"csrf": {csrf}, "action": {"revoke"}, "token_id": {itoa(tid)}}); code != http.StatusOK {
		t.Fatalf("revoke: %d", code)
	}
	if n := countAudit(t, st, ctx, "admin_revoke_token"); n != 1 {
		t.Fatalf("audit revoke token: %d", n)
	}

	// --- accept a proposal: bob files one at propose level, admin accepts ---
	bobPropTok, _, err := st.CreateToken(ctx, admin, "bob", "bob-propose", acl.Propose, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	bob, err := st.Authenticate(ctx, bobPropTok)
	if err != nil {
		t.Fatal(err)
	}
	rev := 0
	res, err := st.Write(ctx, bob, store.WriteInput{Path: "company/docs/plan.md", Content: "# Plan\nShip it.", ExpectedRev: &rev, Reason: "kickoff"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "proposed" {
		t.Fatalf("write status: %s", res.Status)
	}
	if code, _ := post(jar, "/admin/proposals", url.Values{"csrf": {csrf}, "action": {"accept"}, "proposal_id": {itoa(res.ProposalID)}}); code != http.StatusOK {
		t.Fatalf("accept proposal: %d", code)
	}
	if n := countAudit(t, st, ctx, "proposal_accepted"); n != 1 {
		t.Fatalf("audit accept: %d", n)
	}

	// --- settings update ---
	if code, _ := post(jar, "/admin/settings", url.Values{"csrf": {csrf}, "action": {"setting"}, "key": {"dream_hour"}, "value": {"3"}}); code != http.StatusOK {
		t.Fatalf("settings: %d", code)
	}
	if n := countAudit(t, st, ctx, "admin_setting"); n != 1 {
		t.Fatalf("audit setting: %d", n)
	}
}

// TestUILinkIdentity drives the admin link/unlink flow over the users page:
// link an identity to an existing user, see it listed, unlink it, and check
// the audit rows. The store-level behaviour (a linked login resolves to the
// existing user on the next OIDC login) is covered in internal/store.
func TestUILinkIdentity(t *testing.T) {
	dbURL := os.Getenv("CB_TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("CB_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	st, err := store.Open(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.DB.Exec(ctx, `DROP SCHEMA public CASCADE; CREATE SCHEMA public`); err != nil {
		t.Fatal(err)
	}
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	adminTok, err := st.Bootstrap(ctx, "acme", "Acme", "root", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := st.Authenticate(ctx, adminTok)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreatePrincipal(ctx, admin, "user", "alice", false); err != nil {
		t.Fatal(err)
	}
	u, err := New(st, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("/admin/", http.StripPrefix("/admin", u.Handler()))
	ts := httptest.NewServer(mux)
	defer ts.Close()
	tsURL := ts.URL

	// Log in as the admin.
	jar := newJar(t)
	get := func(path string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, tsURL+path, nil)
		resp, err := jar.client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, readBody(resp)
	}
	post := func(path string, form url.Values) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, tsURL+path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		resp, err := jar.client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, readBody(resp)
	}
	get("/admin/login")
	loginCSRF := cookieValue(t, jar.Jar, tsURL, csrfCookie)
	if code, _ := post("/admin/login", url.Values{"csrf": {loginCSRF}, "token": {adminTok}}); code != http.StatusSeeOther {
		t.Fatalf("login: %d", code)
	}
	csrf := sessionCSRF(t, st, ctx, cookieValue(t, jar.Jar, tsURL, store.SessionCookie))

	// --- link alice to an external identity ---
	form := url.Values{"csrf": {csrf}, "action": {"link"}, "user": {"alice"},
		"issuer": {"https://idp.example"}, "subject": {"alice-1"}, "email": {"alice@example.com"}}
	code, body := post("/admin/users", form)
	if code != http.StatusOK {
		t.Fatalf("link: %d", code)
	}
	if !strings.Contains(body, "idp.example") || !strings.Contains(body, "alice-1") {
		t.Fatal("linked identity not shown on the users page")
	}
	if n := countAudit(t, st, ctx, "admin_link_identity"); n != 1 {
		t.Fatalf("audit link: %d", n)
	}

	// The row's unlink form names that user, not the signed-in admin.
	if !strings.Contains(body, `name="principal" value="alice"`) {
		t.Fatal("unlink form does not name the linked user")
	}

	// --- linking the same pair again is a conflict, shown as an error ---
	code, body = post("/admin/users", form)
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "already linked") {
		t.Fatalf("duplicate link: %d %s", code, body)
	}

	// --- unlink removes it ---
	form = url.Values{"csrf": {csrf}, "action": {"unlink"}, "principal": {"alice"},
		"issuer": {"https://idp.example"}, "subject": {"alice-1"}}
	code, body = post("/admin/users", form)
	if code != http.StatusOK || strings.Contains(body, "alice-1") {
		t.Fatalf("unlink: %d", code)
	}
	if n := countAudit(t, st, ctx, "admin_unlink_identity"); n != 1 {
		t.Fatalf("audit unlink: %d", n)
	}

	// --- a non-admin session cannot reach the action: reader has no session ---
	if err := st.CreatePrincipal(ctx, admin, "user", "carol", false); err != nil {
		t.Fatal(err)
	}
	carolTok, _, err := st.CreateToken(ctx, admin, "carol", "carol-tok", acl.Read, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	jarC := newJar(t)
	req, _ := http.NewRequest(http.MethodGet, tsURL+"/admin/login", nil)
	resp, err := jarC.client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	carolCSRF := cookieValue(t, jarC.Jar, tsURL, csrfCookie)
	req, _ = http.NewRequest(http.MethodPost, tsURL+"/admin/login", strings.NewReader(url.Values{"csrf": {carolCSRF}, "token": {carolTok}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err = jarC.client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	// A read-capped token is refused at login, so carol has no session and
	// the users page sends her to the login form.
	req, _ = http.NewRequest(http.MethodGet, tsURL+"/admin/users", nil)
	resp, err = jarC.client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("read-only user on users page: %d", resp.StatusCode)
	}
}
