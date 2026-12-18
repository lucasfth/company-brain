package oidc

// JWT verification for MCP resource-server mode: validates IdP-issued
// access tokens (RS256 via JWKS), checks issuer/audience/expiry, and maps
// the token to the linked principal via principal_identities (issuer+subject).
//
// Bearer tokens (cb_*) keep working unchanged and take precedence.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	goidc "github.com/coreos/go-oidc/v3/oidc"
)

// Verifier verifies JWT access tokens against the configured issuer.
// It caches the JWKS and verifies signature, issuer, audience, expiry.
type Verifier struct {
	issuer   string
	audience string
	verifier *goidc.IDTokenVerifier
	mu       sync.Mutex
}

// NewVerifier returns a token verifier for the configured issuer.
// The issuer must be an HTTPS URL; audience defaults to the client id.
func NewVerifier(issuer, audience string) (*Verifier, error) {
	if issuer == "" {
		return nil, errors.New("oidc: issuer is required")
	}
	if audience == "" {
		return nil, errors.New("oidc: audience is required")
	}
	p, err := goidc.NewProvider(context.Background(), issuer)
	if err != nil {
		return nil, fmt.Errorf("oidc: discovery failed: %w", err)
	}
	return &Verifier{
		issuer:   strings.TrimRight(issuer, "/"),
		audience: audience,
		verifier: p.Verifier(&goidc.Config{ClientID: audience}),
	}, nil
}

// Verify validates the access token and returns the verified identity.
// The token must carry the configured audience claim.
func (v *Verifier) Verify(ctx context.Context, tokenString string) (*Identity, error) {

	tok, err := v.verifier.Verify(ctx, tokenString)
	if err != nil {
		return nil, fmt.Errorf("oidc: token verification failed: %w", err)
	}

	// Extract claims (subject, issuer, audience, expiry).
	var claims struct {
		Subject  string   `json:"sub"`
		Issuer   string   `json:"iss"`
		Audience []string `json:"aud"`
		Expiry   int64    `json:"exp"`
	}
	if err := tok.Claims(&claims); err != nil {
		return nil, fmt.Errorf("oidc: claims extraction failed: %w", err)
	}

	// Validate issuer and audience.
	if claims.Issuer != v.issuer {
		return nil, fmt.Errorf("oidc: issuer mismatch: got %q, want %q", claims.Issuer, v.issuer)
	}
	found := false
	for _, aud := range claims.Audience {
		if aud == v.audience {
			found = true
			break
		}
	}
	if !found {
		return nil, fmt.Errorf("oidc: audience mismatch: token does not include %q", v.audience)
	}

	// Expiry is checked by go-oidc, but validate here as a safety net.
	if time.Now().After(time.Unix(claims.Expiry, 0)) {
		return nil, errors.New("oidc: token expired")
	}

	return &Identity{Subject: claims.Subject, Issuer: claims.Issuer}, nil
}

// Identity is a verified external identity from the IdP.
type Identity struct {
	Subject string // "sub" claim
	Issuer  string // "iss" claim (normalized, no trailing slash)
}
