package ui

import (
	"context"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strconv"
	"testing"

	"github.com/lucasfth/company-brain/internal/store"
)

// newJar returns a cookie jar that persists cookies across requests.
type cookieJarHolder struct{ Jar *cookiejar.Jar }

func newJar(t *testing.T) *cookieJarHolder {
	t.Helper()
	j, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &cookieJarHolder{Jar: j}
}

// client returns an HTTP client that persists cookies and does not follow
// redirects, so 303 login responses are observed directly.
func (h *cookieJarHolder) client() *http.Client {
	return &http.Client{
		Jar:           h.Jar,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func readBody(r *http.Response) string {
	b, _ := io.ReadAll(r.Body)
	r.Body.Close()
	return string(b)
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// cookieValue reads one cookie from a jar for the test server URL.
func cookieValue(t *testing.T, j *cookiejar.Jar, tsURL, name string) string {
	t.Helper()
	u, err := url.Parse(tsURL)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range j.Cookies(u) {
		if c.Name == name {
			return c.Value
		}
	}
	return ""
}

func countAudit(t *testing.T, st *store.Store, ctx context.Context, action string) int {
	t.Helper()
	var n int
	if err := st.DB.QueryRow(ctx, `SELECT count(*) FROM audit WHERE action=$1`, action).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// sessionCSRF returns the CSRF token paired with a session cookie.
func sessionCSRF(t *testing.T, st *store.Store, ctx context.Context, cookie string) string {
	t.Helper()
	_, csrf, err := st.WebSessionIdentity(ctx, cookie)
	if err != nil {
		t.Fatal(err)
	}
	return csrf
}

func tokenIDFor(t *testing.T, st *store.Store, ctx context.Context, label string) int64 {
	t.Helper()
	var id int64
	err := st.DB.QueryRow(ctx, `SELECT id FROM tokens WHERE label=$1`, label).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	return id
}
