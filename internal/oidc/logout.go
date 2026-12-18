package oidc

import (
	"net/http"

	"github.com/lucasfth/company-brain/internal/store"
)

// Logout deletes the web session, clears the cookie and audits the event.
// It is a POST so a stray GET (link prefetch, image proxy) cannot log out.
func (m *Manager) Logout(w http.ResponseWriter, r *http.Request) {
	c, err := r.Cookie(store.CookieName)
	if err == nil && c.Value != "" {
		if ws, err := m.St.WebSession(r.Context(), c.Value); err == nil && ws != nil {
			m.St.Audit(r.Context(), &store.Identity{TenantID: ws.TenantID, PrincipalID: ws.PrincipalID},
				"oidc.logout", r.URL.Path, map[string]any{"method": "oidc"})
		}
		if err := m.St.DeleteWebSession(r.Context(), c.Value); err != nil {
			m.log().Error("oidc logout: delete session", "err", err)
		}
	}
	clearSessionCookie(w)
	http.Redirect(w, r, "/", http.StatusFound)
}
