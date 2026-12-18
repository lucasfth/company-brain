package oidc

// A fake OIDC provider for integration tests: discovery document, JWKS with a
// generated RSA key, and a token endpoint that mints signed ID tokens. The
// test configures which claims the ID token carries; the fake is the only
// credential source and never talks to a real IdP.

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeIdP struct {
	srv    *httptest.Server
	key    *rsa.PrivateKey
	kid    string
	issuer string // full discovery-style issuer, e.g. <srv>/

	mu             sync.Mutex
	claims         map[string]any // extra claims merged into the ID token (sub, iss, aud, exp added)
	failCode       string         // non-empty: token endpoint returns this OAuth error
	lastFormValues url.Values     // last token request form, for assertions
}

// newFakeIdP starts a fake issuer. call claimsFor sets the ID token claims
// used by the next token exchange; call failCode makes the token endpoint
// return an OAuth error instead.
func newFakeIdP(t *testing.T) *fakeIdP {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeIdP{key: key, kid: "test-key-1", claims: map[string]any{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                                f.issuer,
			"authorization_endpoint":                f.issuer + "/authorize",
			"token_endpoint":                        f.issuer + "/token",
			"jwks_uri":                              f.issuer + "/jwks",
			"response_types_supported":              []string{"code"},
			"subject_types_supported":               []string{"public"},
			"id_token_signing_alg_values_supported": []string{"RS256"},
			"code_challenge_methods_supported":      []string{"plain", "S256"},
		})
	})
	mux.HandleFunc("GET /jwks", func(w http.ResponseWriter, r *http.Request) {
		n := f.key.PublicKey.N
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]any{{
			"kty": "RSA", "use": "sig", "alg": "RS256", "kid": f.kid,
			"n": base64.RawURLEncoding.EncodeToString(n.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(f.key.PublicKey.E)).Bytes()),
		}}})
	})
	mux.HandleFunc("GET /authorize", func(w http.ResponseWriter, r *http.Request) {
		// The real authorize endpoint renders a login page; the test drives
		// the callback directly, so redirecting to the registered redirect_uri
		// with a fixed code and the echoed state is enough.
		q := r.URL.Query()
		ru := q.Get("redirect_uri")
		if ru == "" {
			ru = "/cb"
		}
		sep := "?"
		if strings.Contains(ru, "?") {
			sep = "&"
		}
		http.Redirect(w, r, ru+sep+"code=fake-code&state="+url.QueryEscape(q.Get("state")), http.StatusFound)
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		f.mu.Lock()
		f.lastFormValues = r.Form
		claims := f.claims
		fail := f.failCode
		f.mu.Unlock()
		if fail != "" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprintf(w, `{"error":%q}`, fail)
			return
		}
		raw, err := f.signIDToken(claims)
		if err != nil {
			t.Errorf("sign id token: %v", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"access_token":"at","token_type":"bearer","expires_in":3600,"id_token":%q}`, raw)
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	f.issuer = f.srv.URL
	return f
}

// claimsFor sets the extra claims for the next ID token minted.
func (f *fakeIdP) claimsFor(claims map[string]any) {
	f.mu.Lock()
	f.claims = claims
	f.mu.Unlock()
}

// failCode makes the next token exchange return this OAuth error code.
func (f *fakeIdP) setFailCode(code string) {
	f.mu.Lock()
	f.failCode = code
	f.mu.Unlock()
}

// signIDToken mints an RS256 JWT with the given extra claims.
func (f *fakeIdP) signIDToken(extra map[string]any) (string, error) {
	head := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","kid":` + fmt.Sprintf("%q", f.kid) + `,"typ":"JWT"}`))
	claims := map[string]any{
		"iss": f.issuer, "aud": "test-client", "sub": "user-1",
		"iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix(),
	}
	for k, v := range extra {
		claims[k] = v
	}
	body, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	payload := head + "." + base64.RawURLEncoding.EncodeToString(body)
	h := sha256.Sum256([]byte(payload))
	sig, err := rsa.SignPKCS1v15(rand.Reader, f.key, crypto.SHA256, h[:])
	if err != nil {
		return "", err
	}
	return payload + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

// lastFormValue returns the parsed body of the last token request.
func (f *fakeIdP) lastFormValue(key string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lastFormValues.Get(key)
}

// setNonce stamps the ID token with the nonce from the authorize request.
func (f *fakeIdP) setNonce(nonce string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.claims = mergeClaims(f.claims, map[string]any{"nonce": nonce})
}

func mergeClaims(base, extra map[string]any) map[string]any {
	out := make(map[string]any, len(base)+len(extra))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range extra {
		out[k] = v
	}
	return out
}
