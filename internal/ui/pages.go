package ui

import (
	"crypto/rand"
	"encoding/base64"
	"net/http"

	"github.com/lucasfth/company-brain/internal/store"
)

const csrfCookie = "cb_csrf"

// loginForm renders the token exchange form. There is no session yet, so the
// form carries a double-submit CSRF token matched against a cookie.
func (u *UI) loginForm(w http.ResponseWriter, r *http.Request) {
	if id, _, err := u.sessionPrincipal(r); err == nil && id != nil && id.Admin {
		http.Redirect(w, r, "/admin/", http.StatusSeeOther)
		return
	}
	t, err := randToken()
	if err != nil {
		http.Error(w, "server error", http.StatusInternalServerError)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     csrfCookie,
		Value:    t,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	})
	u.render(w, http.StatusOK, "login", pageData{Title: "Sign in", CSRF: t})
}

// login exchanges a pasted cb_ token for a server-side session.
func (u *UI) login(w http.ResponseWriter, r *http.Request) {
	c, err := r.Cookie(csrfCookie)
	if err != nil || !tokensEqual(r.FormValue("csrf"), c.Value) {
		u.render(w, http.StatusForbidden, "login", pageData{Title: "Sign in", Err: "session expired, try again"})
		return
	}
	id, cookie, _, err := u.st.LoginWebSession(r.Context(), r.FormValue("token"))
	if err != nil {
		u.render(w, http.StatusForbidden, "login", pageData{Title: "Sign in", Err: "invalid token"})
		return
	}
	http.SetCookie(w, &http.Cookie{Name: csrfCookie, Value: "", Path: "/", MaxAge: -1})
	http.SetCookie(w, sessionCookie(cookie, int(store.SessionTTL.Seconds()), r.TLS != nil))
	u.st.Audit(r.Context(), id, "ui.login", "", nil)
	http.Redirect(w, r, "/admin/", http.StatusSeeOther)
}

// logout deletes the session and clears the cookie.
func (u *UI) logout(w http.ResponseWriter, r *http.Request) {
	id, csrf, err := u.sessionPrincipal(r)
	if err == nil {
		if !u.csrfOK(r, csrf) {
			http.Error(w, "invalid CSRF token", http.StatusForbidden)
			return
		}
		c, _ := r.Cookie(store.SessionCookie)
		if c != nil {
			if err := u.st.DeleteWebSession(r.Context(), c.Value); err != nil {
				u.log.Error("ui: delete session", "err", err)
			}
		}
		u.st.Audit(r.Context(), id, "ui.logout", "", nil)
	}
	http.SetCookie(w, sessionCookie("", -1, r.TLS != nil))
	http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
}

func randToken() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}
