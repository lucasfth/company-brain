package oidc

import (
	"crypto/subtle"
	"net/http"
	"strings"

	goidc "github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/lucasfth/company-brain/internal/store"
)

// flowError marks a failure that is the user's fault or a policy violation,
// distinct from an internal server error.
type flowError struct {
	code int
	msg  string
}

func (e *flowError) Error() string { return e.msg }

// complete finishes the callback: verify state, exchange the code, verify
// the ID token, enforce the domain policy, link the principal and issue
// the web session cookie.
func (m *Manager) complete(w http.ResponseWriter, r *http.Request, state, code string) error {
	if state == "" || code == "" {
		return &flowError{http.StatusBadRequest, "missing state or code"}
	}
	fs, err := decodeFlowState(m.Cfg.ClientSecret, flowCookieValue(r))
	if err != nil {
		clearFlowCookie(w, r)
		return &flowError{http.StatusForbidden, "bad flow state"}
	}
	if subtle.ConstantTimeCompare([]byte(fs.State), []byte(state)) != 1 {
		clearFlowCookie(w, r)
		return &flowError{http.StatusForbidden, "bad flow state"}
	}
	clearFlowCookie(w, r)

	p, err := m.oidcProvider()
	if err != nil {
		return &flowError{http.StatusBadGateway, "discovery failed"}
	}
	// The verifier must be sent on the token exchange; providers enforcing
	// PKCE reject the callback otherwise.
	tok, err := m.oauth2Config(p).Exchange(r.Context(), code,
		oauth2.SetAuthURLParam("code_verifier", fs.Verifier))
	if err != nil {
		return &flowError{http.StatusBadGateway, "token exchange failed"}
	}
	rawID, ok := tok.Extra("id_token").(string)
	if !ok {
		return &flowError{http.StatusBadGateway, "missing id_token"}
	}
	idToken, err := p.Verifier(&goidc.Config{ClientID: m.Cfg.ClientID}).Verify(r.Context(), rawID)
	if err != nil {
		return &flowError{http.StatusUnauthorized, "id_token verification failed"}
	}

	var raw map[string]any
	if err := idToken.Claims(&raw); err != nil {
		return &flowError{http.StatusBadGateway, "id_token claims unreadable"}
	}
	// The nonce binds the ID token to this flow; the IdP echoed it back.
	nonce, _ := raw["nonce"].(string)
	if subtle.ConstantTimeCompare([]byte(nonce), []byte(fs.Nonce)) != 1 {
		return &flowError{http.StatusUnauthorized, "nonce mismatch"}
	}
	email, _ := raw["email"].(string)
	name, _ := raw["name"].(string)
	groups := claimStrings(raw, m.Cfg.GroupClaim())
	if len(groups) == 0 {
		// Runtime fallback: some IdPs namespace custom claims.
		groups = claimStrings(raw, "custom:groups")
	}

	// Domain policy: with AllowedDomains set, the email must be present and
	// verified, and its domain must match. An unverified or missing email is
	// treated as absent: rejected unless OIDC_NO_EMAIL=allow (subject-only link).
	if len(m.Cfg.AllowedDomains) > 0 {
		verified, _ := raw["email_verified"].(bool)
		if email == "" || !verified {
			if m.Cfg.NoEmail == "reject" {
				return &flowError{http.StatusForbidden, "no verified email in token; domain is restricted"}
			}
			// allow: link by subject only
		} else if !domainAllowed(email, m.Cfg.AllowedDomains) {
			return &flowError{http.StatusForbidden, "email domain not allowed"}
		}
	}

	tid, err := m.St.TenantID(r.Context(), m.Cfg.Tenant)
	if err != nil {
		return &flowError{http.StatusForbidden, "unknown tenant"}
	}
	id, err := m.St.EnsureOIDCIdentity(r.Context(), tid, store.ExternalIdentity{
		Issuer:  m.Cfg.Issuer,
		Subject: idToken.Subject,
		Email:   email,
		Name:    name,
		Groups:  groups,
	}, m.Cfg.AdminGroup)
	if err != nil {
		return &flowError{http.StatusInternalServerError, "identity linking failed"}
	}
	ttl := m.St.SessionTTL(r.Context(), tid)
	cookie, _, err := m.St.CreateWebSession(r.Context(), tid, id.PrincipalID, "oidc", ttl)
	if err != nil {
		return &flowError{http.StatusInternalServerError, "session creation failed"}
	}
	setSessionCookie(w, cookie, ttl, secureFromRequest(r))
	m.St.Audit(r.Context(), &store.Identity{TenantID: tid, PrincipalID: id.PrincipalID},
		"oidc.login", r.URL.Path, map[string]any{"method": "oidc"})
	return nil
}

// claimStrings reads a list-of-strings claim from raw ID token claims.
func claimStrings(raw map[string]any, name string) []string {
	v, _ := raw[name].([]any)
	out := make([]string, 0, len(v))
	for _, s := range v {
		if str, ok := s.(string); ok {
			out = append(out, str)
		}
	}
	return out
}

// domainAllowed reports whether the email's domain is in the allow list.
func domainAllowed(email string, domains []string) bool {
	at := strings.IndexByte(email, '@')
	if at <= 0 {
		return false
	}
	domain := strings.ToLower(email[at+1:])
	for _, allowed := range domains {
		if strings.EqualFold(strings.TrimSpace(allowed), domain) {
			return true
		}
	}
	return false
}
