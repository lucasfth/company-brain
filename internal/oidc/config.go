// Package oidc: configuration for federated login (Entra ID, Google, or any
// OIDC issuer). Bearer tokens keep working unchanged; OIDC only adds a way to
// mint web sessions. The feature is off when OIDC_ISSUER is empty.
package oidc

import (
	"errors"
	"os"
	"strings"
)

// EmailPolicy decides what happens when an IdP token carries no email claim.
type EmailPolicy string

const (
	EmailReject EmailPolicy = "reject"
	EmailAllow  EmailPolicy = "allow"
)

// Config is the resolved OIDC login configuration.
type Config struct {
	Issuer         string      // OIDC_ISSUER; empty disables the feature
	ClientID       string      // OIDC_CLIENT_ID
	ClientSecret   string      // OIDC_CLIENT_SECRET
	RedirectURL    string      // OIDC_REDIRECT_URL
	AllowedDomains []string    // OIDC_ALLOWED_DOMAINS (comma list)
	AdminGroup     string      // OIDC_ADMIN_GROUP: IdP group that grants admin on link
	GroupsClaim    string      // OIDC_GROUPS_CLAIM; empty means use the default candidates
	Tenant         string      // OIDC_TENANT: slug users land in
	Audience       string      // OIDC_AUDIENCE; defaults to the client id
	NoEmail        EmailPolicy // OIDC_NO_EMAIL; defaults to reject
	PublicURL      string      // PUBLIC_URL: public base URL for resource metadata (empty hides the route)
}

// Env vars read by Load.
const (
	envIssuer         = "OIDC_ISSUER"
	envClientID       = "OIDC_CLIENT_ID"
	envClientSecret   = "OIDC_CLIENT_SECRET"
	envRedirectURL    = "OIDC_REDIRECT_URL"
	envAllowedDomains = "OIDC_ALLOWED_DOMAINS"
	envAdminGroup     = "OIDC_ADMIN_GROUP"
	envGroupsClaim    = "OIDC_GROUPS_CLAIM"
	envTenant         = "OIDC_TENANT"
	envAudience       = "OIDC_AUDIENCE"
	envNoEmail        = "OIDC_NO_EMAIL"
	envPublicURL      = "PUBLIC_URL"
)

// DefaultGroupsCandidates is the documented default for OIDC_GROUPS_CLAIM:
// the first claim present in the ID token wins, in this order.
var DefaultGroupsCandidates = []string{"groups", "custom:groups"}

// Enabled reports whether OIDC login is configured at all.
func (c Config) Enabled() bool { return c.Issuer != "" }

// GroupClaim returns the claim name to read groups from: the explicit
// OIDC_GROUPS_CLAIM when set, otherwise the first candidate present.
func (c Config) GroupClaim() string {
	if c.GroupsClaim != "" {
		return c.GroupsClaim
	}
	return DefaultGroupsCandidates[0]
}

// Load reads the OIDC configuration from the environment. An empty
// OIDC_ISSUER yields a disabled (zero) Config, not an error. Load never
// returns the secret in a String or error message.
func Load() (Config, error) {
	c := Config{
		Issuer:       os.Getenv(envIssuer),
		ClientID:     os.Getenv(envClientID),
		ClientSecret: os.Getenv(envClientSecret),
		RedirectURL:  os.Getenv(envRedirectURL),
		AdminGroup:   os.Getenv(envAdminGroup),
		GroupsClaim:  os.Getenv(envGroupsClaim),
		Tenant:       os.Getenv(envTenant),
		Audience:     os.Getenv(envAudience),
		PublicURL:    os.Getenv(envPublicURL),
	}
	if d := os.Getenv(envAllowedDomains); d != "" {
		for _, part := range strings.Split(d, ",") {
			if p := strings.TrimSpace(part); p != "" {
				c.AllowedDomains = append(c.AllowedDomains, p)
			}
		}
	}
	switch os.Getenv(envNoEmail) {
	case "", string(EmailReject):
		c.NoEmail = EmailReject
	case string(EmailAllow):
		c.NoEmail = EmailAllow
	default:
		return Config{}, errors.New("oidc: " + envNoEmail + " must be 'reject' or 'allow'")
	}
	if !c.Enabled() {
		return c, nil // feature off: nothing else is required
	}
	if c.ClientID == "" || c.ClientSecret == "" || c.RedirectURL == "" {
		return Config{}, errors.New("oidc: " + envClientID + ", " + envClientSecret + " and " + envRedirectURL + " are required when " + envIssuer + " is set")
	}
	// "the first present" of the candidates is resolved at runtime against the
	// actual ID token; config only records the documented default list.
	if c.Audience == "" {
		c.Audience = c.ClientID
	}
	return c, nil
}
