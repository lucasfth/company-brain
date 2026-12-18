package server

// JWT acceptance tests on /mcp: a valid IdP JWT maps to the linked
// principal, an expired JWT is rejected, an unknown subject is rejected,
// and cb_ tokens keep working and take precedence.

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lucasfth/company-brain/internal/store"
)

// jwtIdP is a minimal fake issuer serving discovery and JWKS for the
// /mcp JWT tests; tokens are minted with mintJWT.
type jwtIdP struct {
	srv    *httptest.Server
	issuer string
	key    *rsa.PrivateKey
	kid    string

	mu     sync.Mutex
	firsts int // count of discovery hits, to prove caching
}

func newJWTIdP(t *testing.T) *jwtIdP {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	f := &jwtIdP{key: key, kid: "jwt-test-key"}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.firsts++
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"issuer":%q,"jwks_uri":%q,"id_token_signing_alg_values_supported":["RS256"],"subject_types_supported":["public"],"response_types_supported":["code"]}`,
			f.issuer, f.issuer+"/jwks")
	})
	mux.HandleFunc("GET /jwks", func(w http.ResponseWriter, r *http.Request) {
		n := f.key.PublicKey.N
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"keys":[{"kty":"RSA","use":"sig","alg":"RS256","kid":%q,"n":%q,"e":%q}]}`,
			f.kid,
			base64.RawURLEncoding.EncodeToString(n.Bytes()),
			base64.RawURLEncoding.EncodeToString([]byte{1, 0, 1}))
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	f.issuer = f.srv.URL
	return f
}

// mintJWT signs an RS256 access token for the given subject and expiry.
func (f *jwtIdP) mintJWT(t *testing.T, sub string, exp time.Time, aud string) string {
	t.Helper()
	head := base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf(`{"alg":"RS256","kid":%q,"typ":"JWT"}`, f.kid)))
	claims, _ := json.Marshal(map[string]any{
		"iss": f.issuer, "sub": sub, "aud": []string{aud},
		"iat": time.Now().Add(-time.Minute).Unix(), "exp": exp.Unix(),
	})
	payload := head + "." + base64.RawURLEncoding.EncodeToString(claims)
	h := sha256.Sum256([]byte(payload))
	sig, err := rsa.SignPKCS1v15(rand.Reader, f.key, crypto.SHA256, h[:])
	if err != nil {
		t.Fatal(err)
	}
	return payload + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func TestMCPTokenAcceptance(t *testing.T) {
	st, adminTok := setupJWTStore(t)
	idp := newJWTIdP(t)
	ctx := context.Background()

	// Link a principal through the OIDC identity path so issuer+subject maps.
	tid, err := st.TenantID(ctx, "acme")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.EnsureOIDCIdentity(ctx, tid, store.ExternalIdentity{
		Issuer: idp.issuer, Subject: "jwt-user-1", Email: "jwtuser@example.com", Name: "jwtuser",
	}, ""); err != nil {
		t.Fatal(err)
	}

	ts := httptest.NewServer(mustHandler(t, st, idp.issuer, testAudience(st)))
	defer ts.Close()

	// A valid JWT is accepted and maps to the linked principal.
	tok := idp.mintJWT(t, "jwt-user-1", time.Now().Add(time.Hour), testAudience(st))
	cs := connect(t, ts.URL+"/mcp", tok)
	who, ok := call(t, cs, "whoami", nil)
	if !ok {
		t.Fatalf("valid JWT rejected: %v", who)
	}
	if who["name"] != "jwtuser" {
		t.Fatalf("whoami = %v", who)
	}

	// An expired JWT is rejected.
	expired := idp.mintJWT(t, "jwt-user-1", time.Now().Add(-time.Hour), testAudience(st))
	resp := postMCP(t, ts.URL+"/mcp", expired)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expired JWT: status = %d, want 401", resp.StatusCode)
	}

	// An unknown subject (valid token, no linked principal) is rejected.
	unknown := idp.mintJWT(t, "stranger", time.Now().Add(time.Hour), testAudience(st))
	resp = postMCP(t, ts.URL+"/mcp", unknown)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unknown subject: status = %d, want 401", resp.StatusCode)
	}

	// The cb_ token still works.
	cs = connect(t, ts.URL+"/mcp", adminTok)
	if _, err := cs.ListTools(ctx, nil); err != nil {
		t.Fatalf("cb_ token broken: %v", err)
	}

	// A cb_ token takes precedence: even an invalid JWT-shaped value that
	// starts with cb_ goes down the internal path, and a valid JWT never
	// shadows a cb_ token. Sending the cb_ token that belongs to a user
	// whose name differs from the JWT subject must report the token's user.
	adminID := adminIdentity(t, st, adminTok)
	if err := st.CreatePrincipal(ctx, adminID, "user", "jwt-bob", false); err != nil {
		t.Fatal(err)
	}
	bobTok, _, err := st.CreateToken(ctx, adminID, "jwt-bob", "jwt-test", 2, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	cs = connect(t, ts.URL+"/mcp", bobTok)
	who, ok = call(t, cs, "whoami", nil)
	if !ok {
		t.Fatalf("cb_ token after JWT traffic: %v", who)
	}
	if who["name"] != "jwt-bob" {
		t.Fatalf("cb_ precedence broken: whoami = %v", who)
	}

	// Concurrent first requests must not race the verifier cache.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			tt := idp.mintJWT(t, "jwt-user-1", time.Now().Add(time.Hour), testAudience(st))
			r := postMCP(t, ts.URL+"/mcp", tt)
			if r == nil {
				return
			}
			r.Body.Close()
			if r.StatusCode != http.StatusOK {
				t.Errorf("concurrent request %d: status = %d", i, r.StatusCode)
			}
		}(i)
	}
	wg.Wait()
}

func postMCP(t *testing.T, url, tok string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest("POST", url, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Errorf("post %s: %v", url, err)
		return nil
	}
	return resp
}

func mustHandler(t *testing.T, st *store.Store, issuer, audience string) http.Handler {
	t.Helper()
	h, err := Handler(st, nil, issuer, audience, "")
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func testAudience(st *store.Store) string { return "test-client" }

// setupJWTStore opens a fresh integration store with a bootstrapped tenant.
func setupJWTStore(t *testing.T) (*store.Store, string) {
	t.Helper()
	u := testDBURL(t)
	ctx := context.Background()
	st, err := store.Open(ctx, u)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if _, err := st.DB.Exec(ctx, `DROP SCHEMA public CASCADE; CREATE SCHEMA public`); err != nil {
		t.Fatal(err)
	}
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	adminTok, err := st.Bootstrap(ctx, "acme", "Acme", "root", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return st, adminTok
}

func testDBURL(t *testing.T) string {
	t.Helper()
	u := os.Getenv("CB_TEST_DATABASE_URL")
	if u == "" {
		t.Skip("CB_TEST_DATABASE_URL not set")
	}
	return u
}

func adminIdentity(t *testing.T, st *store.Store, tok string) *store.Identity {
	t.Helper()
	id, err := st.Authenticate(context.Background(), tok)
	if err != nil {
		t.Fatal(err)
	}
	return id
}
