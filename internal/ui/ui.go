// Package ui serves the admin web UI: a cb_ token pasted once on /admin/login
// is exchanged for a server-side session; every later page is plain HTML forms.
package ui

import (
	"crypto/subtle"
	"embed"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"github.com/lucasfth/company-brain/internal/store"
)

//go:embed templates/*.html static/*.css
var assets embed.FS

// UI is the admin web UI, mounted under /admin by the server.
type UI struct {
	st   *store.Store
	log  *slog.Logger
	tmpl *template.Template
}

// New parses the embedded templates once and returns a UI.
func New(st *store.Store, log *slog.Logger) (*UI, error) {
	t, err := template.New("").Funcs(template.FuncMap{"join": strings.Join, "sub": func(a, b int) int { return a - b }, "add": func(a, b int) int { return a + b }, "urlquery": url.QueryEscape}).ParseFS(assets, "templates/*.html")
	if err != nil {
		return nil, err
	}
	return &UI{st: st, log: log, tmpl: t}, nil
}

// pageData is the data every template sees.
type pageData struct {
	ID       *store.Identity
	CSRF     string
	Title    string
	Err      string
	Overview store.OverviewData
	Users    []store.User
	Groups   []store.Group
	Folders  []store.Folder
	Grants   []store.GrantRow

	// Phase 3 pages: tokens, proposals, settings, audit.
	Tokens      []store.TokenRow
	UserNames   []string
	NewToken    string
	NewTokenExp string
	Proposals   []store.Proposal
	View        *store.ProposalView
	DiffRows    []diffRow
	Settings    []store.SettingRow
	Audit       store.AuditPage
	AuditWho    string
	AuditAction string
}

// sessionPrincipal is the ONE place the UI resolves a request to a principal;
// the oidc lane will swap this single function out later.
func (u *UI) sessionPrincipal(r *http.Request) (*store.Identity, string, error) {
	c, err := r.Cookie(store.SessionCookie)
	if err != nil {
		return nil, "", err
	}
	id, csrf, err := u.st.WebSessionIdentity(r.Context(), c.Value)
	if err != nil {
		return nil, "", err
	}
	return id, csrf, nil
}

// tokensEqual compares two tokens in constant time.
func tokensEqual(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// csrfOK verifies a posted form token against the session's, constant-time.
func (u *UI) csrfOK(r *http.Request, csrf string) bool {
	return tokensEqual(r.FormValue("csrf"), csrf)
}

// Handler returns the UI handler; paths are relative to /admin.
func (u *UI) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", u.overview)
	mux.HandleFunc("GET /users", u.usersGET)
	mux.HandleFunc("POST /users", u.userForm)
	mux.HandleFunc("GET /folders", u.foldersPage)
	mux.HandleFunc("POST /folders", u.folderForm)
	mux.HandleFunc("GET /tokens", u.tokensPage)
	mux.HandleFunc("POST /tokens", u.tokenForm)
	mux.HandleFunc("GET /proposals", u.proposalsPage)
	mux.HandleFunc("POST /proposals", u.proposalForm)
	mux.HandleFunc("GET /settings", u.settingsPage)
	mux.HandleFunc("POST /settings", u.settingForm)
	mux.HandleFunc("GET /audit", u.auditPage)
	mux.HandleFunc("POST /audit", u.auditPage)
	mux.HandleFunc("GET /login", u.loginForm)
	mux.HandleFunc("POST /login", u.login)
	mux.HandleFunc("POST /logout", u.logout)
	mux.HandleFunc("GET /static/", u.static)
	return mux
}

func (u *UI) render(w http.ResponseWriter, status int, name string, data pageData) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := u.tmpl.ExecuteTemplate(w, name, data); err != nil {
		u.log.Error("ui: template failed", "template", name, "err", err)
	}
}

// static serves the embedded stylesheet.
func (u *UI) static(w http.ResponseWriter, r *http.Request) {
	name := "static/" + strings.TrimPrefix(r.URL.Path, "/static/")
	http.ServeFileFS(w, r, assets, name)
}

// sessionCookie builds the cb_session cookie for a value; maxAge < 0 clears it.
// SameSite=Lax like the OIDC session cookie: Strict would drop the cookie on
// the top-level navigation back from the identity provider, so the browser
// session would not survive the redirect into the app.
func sessionCookie(value string, maxAge int, secure bool) *http.Cookie {
	return &http.Cookie{
		Name:     store.SessionCookie,
		Value:    value,
		Path:     "/",
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   maxAge,
	}
}
