package oidc

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"golang.org/x/oauth2"
)

func TestFlowStateRoundTrip(t *testing.T) {
	fs, err := newFlowState("/private/notes")
	if err != nil {
		t.Fatal(err)
	}
	if fs.State == "" || fs.Nonce == "" || fs.Verifier == "" {
		t.Fatal("empty flow state fields")
	}
	enc, err := encodeFlowState("secret", fs)
	if err != nil {
		t.Fatal(err)
	}
	got, err := decodeFlowState("secret", enc)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != fs.State || got.Nonce != fs.Nonce || got.Verifier != fs.Verifier ||
		got.ReturnTo != "/private/notes" {
		t.Fatalf("round-trip mismatch: %+v", got)
	}
	// A different secret must not open the cookie.
	if _, err := decodeFlowState("other", enc); err != errFlowState {
		t.Fatal("expected tamper or key mismatch to fail")
	}
	// Tampered payload must fail.
	if _, err := decodeFlowState("secret", enc[:len(enc)/2]); err == nil {
		t.Fatal("expected truncated cookie to fail")
	}
}

func TestS256Challenge(t *testing.T) {
	// RFC 7636 Appendix B test vector.
	const verifier = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	const want = "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"
	if got := s256Challenge(verifier); got != want {
		t.Fatalf("s256Challenge = %q, want %q", got, want)
	}
}

func TestSafeReturn(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", "/app/"},
		{"/notes", "/notes"},
		{"/notes?x=1#y", "/notes?x=1#y"},
		{"//evil.example", "/app/"},
		{`/\evil.example`, "/app/"},
		{"https://evil.example", "/app/"},
		{"ftp://x", "/app/"},
	}
	for _, c := range cases {
		if got := safeReturn(c.in); got != c.want {
			t.Errorf("safeReturn(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestDomainAllowed(t *testing.T) {
	domains := []string{"example.com", "example.net"}
	cases := []struct {
		email string
		want  bool
	}{
		{"alice@example.com", true},
		{"alice@example.net", true},
		{"alice@sub.example.com", false}, // exact domain only
		{"alice@example.org", false},
		{"not-an-email", false},
		{"@example.com", false}, // empty local part
	}
	for _, c := range cases {
		if got := domainAllowed(c.email, domains); got != c.want {
			t.Errorf("domainAllowed(%q) = %v, want %v", c.email, got, c.want)
		}
	}
}

func TestClaimStrings(t *testing.T) {
	raw := map[string]any{
		"groups":    []any{"a", "b", 3},
		"empty":     []any{},
		"missing":   nil,
		"wrongType": "nope",
	}
	if g := claimStrings(raw, "groups"); len(g) != 2 || g[0] != "a" || g[1] != "b" {
		t.Fatalf("groups = %v", g)
	}
	if g := claimStrings(raw, "empty"); len(g) != 0 {
		t.Fatalf("empty = %v", g)
	}
	if g := claimStrings(raw, "missing"); g == nil {
		t.Fatal("missing claim should return an empty slice, not nil")
	}
	if g := claimStrings(raw, "wrongType"); g == nil {
		t.Fatal("wrong-typed claim should return an empty slice, not nil")
	}
}

func TestFlowTTLOpenWindow(t *testing.T) {
	// The flow cookie must expire: a stale cookie cannot resume a login.
	fs, err := newFlowState("/")
	if err != nil {
		t.Fatal(err)
	}
	fs.IssuedAt = 1 // ancient
	enc, err := encodeFlowState("s", fs)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decodeFlowState("s", enc); err != errFlowState {
		t.Fatal("expected stale flow state to fail")
	}
	// The challenge must be URL-safe base64: no '+', '/' or '=' characters.
	ch := s256Challenge("x")
	if strings.ContainsAny(ch, "+/=") {
		t.Fatalf("challenge %q is not URL-safe base64", ch)
	}
}

func TestExchangeSendsCodeVerifier(t *testing.T) {
	// The token request body must carry the PKCE verifier; an IdP enforcing
	// PKCE rejects the exchange otherwise.
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("parse form: %v", err)
		}
		got = r.FormValue("code_verifier")
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"access_token":"at","token_type":"bearer","id_token":"it"}`)
	}))
	defer srv.Close()

	conf := &oauth2.Config{
		ClientID: "client",
		Endpoint: oauth2.Endpoint{TokenURL: srv.URL + "/token"},
	}
	if _, err := conf.Exchange(context.Background(), "code",
		oauth2.SetAuthURLParam("code_verifier", "verifier-value")); err != nil {
		t.Fatal(err)
	}
	if got != "verifier-value" {
		t.Fatalf("token request code_verifier = %q, want %q", got, "verifier-value")
	}
}
