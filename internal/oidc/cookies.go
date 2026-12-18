package oidc

// Cookie helpers for the flow state and the web session.
//
// Secure is set unless the site is served from localhost (plain HTTP dev),
// per the deployment convention: TLS is terminated upstream in production.

import (
	"net/http"
	"strings"
	"time"

	"github.com/lucasfth/company-brain/internal/store"
)

// sameSite lax protects against CSRF on state-changing GETs while allowing
// top-level navigation from the IdP back to the callback.
const sameSite = http.SameSiteLaxMode

// secureFromRequest reports whether cookies should carry the Secure flag:
// true unless the request came in on a localhost origin.
func secureFromRequest(r *http.Request) bool {
	host := r.Host
	if i := strings.LastIndexByte(host, ':'); i >= 0 {
		host = host[:i]
	}
	switch host {
	case "localhost", "127.0.0.1", "::1":
		return false
	}
	return true
}

// setFlowCookie stores the signed flow state under FlowCookieName.
func setFlowCookie(w http.ResponseWriter, r *http.Request, secret string, fs *flowState) {
	v, err := encodeFlowState(secret, fs)
	if err != nil {
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     FlowCookieName,
		Value:    v,
		Path:     "/",
		HttpOnly: true,
		SameSite: sameSite,
		Secure:   secureFromRequest(r),
		MaxAge:   int(flowTTL.Seconds()),
	})
}

// clearFlowCookie removes the flow state cookie.
func clearFlowCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     FlowCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: sameSite,
		Secure:   secureFromRequest(r),
		MaxAge:   -1,
	})
}

// flowCookieValue returns the raw flow cookie value, or "".
func flowCookieValue(r *http.Request) string {
	c, err := r.Cookie(FlowCookieName)
	if err != nil {
		return ""
	}
	return c.Value
}

// setSessionCookie stores the opaque web session token under CookieName.
func setSessionCookie(w http.ResponseWriter, value string, ttl time.Duration, secure bool) {
	http.SetCookie(w, &http.Cookie{
		Name:     store.CookieName,
		Value:    value,
		Path:     "/",
		HttpOnly: true,
		SameSite: sameSite,
		Secure:   secure,
		MaxAge:   int(ttl.Seconds()),
	})
}

// clearSessionCookie removes the web session cookie.
func clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     store.CookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: sameSite,
		MaxAge:   -1,
	})
}
