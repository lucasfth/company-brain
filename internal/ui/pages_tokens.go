package ui

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/lucasfth/company-brain/internal/acl"
	"github.com/lucasfth/company-brain/internal/store"
)

// tokensPage serves GET /admin/tokens.
func (u *UI) tokensPage(w http.ResponseWriter, r *http.Request) {
	id, csrf, ok := u.adminPage(w, r)
	if !ok {
		return
	}
	u.tokensRender(w, r, id, csrf, "", "", 0)
}

// tokenForm handles POST /admin/tokens: create or revoke.
func (u *UI) tokenForm(w http.ResponseWriter, r *http.Request) {
	id, csrf, ok := u.adminPage(w, r)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	if !u.csrfOK(r, csrf) {
		http.Error(w, "invalid CSRF token", http.StatusForbidden)
		return
	}
	var verr string
	var newTok, newExp string
	var status int
	switch r.FormValue("action") {
	case "create":
		level, perr := acl.ParseLevel(r.FormValue("level"))
		user, label := r.FormValue("user"), r.FormValue("label")
		var ttl time.Duration
		if days := strings.TrimSpace(r.FormValue("days")); days != "" {
			n, cerr := strconv.Atoi(days)
			if cerr != nil || n < 1 {
				verr = "days must be a positive number"
				break
			}
			ttl = time.Duration(n) * 24 * time.Hour
		}
		if verr == "" && perr != nil {
			verr = perr.Error()
		}
		if verr == "" {
			tok, exp, cerr := u.st.CreateToken(r.Context(), id, user, label, level, ttl)
			if cerr != nil {
				verr = fmt.Errorf("create token: %w", cerr).Error()
			} else {
				newTok, newExp = tok, exp.UTC().Format("2006-01-02 15:04 UTC")
			}
		}
	case "revoke":
		n, cerr := strconv.ParseInt(r.FormValue("token_id"), 10, 64)
		if cerr != nil {
			verr = "bad token id"
		} else if rerr := u.st.RevokeToken(r.Context(), id, n); rerr != nil {
			verr = fmt.Errorf("revoke token: %w", rerr).Error()
		}
	default:
		verr = fmt.Sprintf("unknown action %q", r.FormValue("action"))
	}
	if verr != "" {
		status = http.StatusUnprocessableEntity
	}
	u.tokensRender(w, r, id, csrf, verr, newTok, status)
	if newTok != "" {
		_ = newExp
	}
}

// tokensRender reloads token data and renders the page. status 0 means OK.
func (u *UI) tokensRender(w http.ResponseWriter, r *http.Request, id *store.Identity, csrf string, verr, newTok string, status int) {
	tokens, err := u.st.Tokens(r.Context(), id)
	if err != nil {
		http.Error(w, "tokens failed", http.StatusInternalServerError)
		return
	}
	users, _, uerr := u.st.UsersAndGroups(r.Context(), id)
	if uerr != nil {
		http.Error(w, "users failed", http.StatusInternalServerError)
		return
	}
	names := make([]string, 0, len(users))
	for _, usr := range users {
		names = append(names, usr.Name)
	}
	d := pageData{ID: id, CSRF: csrf, Title: "Tokens", Tokens: tokens, UserNames: names, NewToken: newTok}
	d.Err = verr
	if status == 0 {
		status = http.StatusOK
	}
	if newTok != "" {
		// The fresh token is shown once; keep it out of caches.
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Pragma", "no-cache")
	}
	u.render(w, status, "tokens", d)
}
