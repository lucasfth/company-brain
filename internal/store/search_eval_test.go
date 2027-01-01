package store

import (
	"context"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lucasfth/company-brain/internal/acl"
	"github.com/lucasfth/company-brain/internal/embed"
)

// TestSearchQualityEval compares production retrieval on synthetic notes. The
// concept embedder is deliberately deterministic, not a learned model.
func TestSearchQualityEval(t *testing.T) {
	runSearchQualityEval(t, &conceptEmbedder{}, len(concepts)+1)
}

func TestSearchQualityModelEval(t *testing.T) {
	if os.Getenv("CB_SEARCH_MODEL_EVAL") != "1" {
		t.Skip("set CB_SEARCH_MODEL_EVAL=1 with the local evaluation server running")
	}
	if os.Getenv("CB_TEST_DATABASE_URL") == "" {
		t.Fatal("set CB_TEST_DATABASE_URL to an empty, disposable database")
	}
	client := &embed.Client{
		URL: "http://127.0.0.1:48763/v1", Model: "Xenova/multilingual-e5-small",
		QueryPrefix: "query: ", DocPrefix: "passage: ",
		HTTP: &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
	}
	runSearchQualityEval(t, client, 384)
}

func runSearchQualityEval(t *testing.T, model Embedder, dim int) {
	t.Helper()
	s := testStore(t)
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.EnableVectors(ctx, model, dim))
	tok, err := s.Bootstrap(ctx, "retrieval-eval", "Retrieval Eval", "root", time.Hour)
	must(err)
	admin := auth(t, s, tok)
	must(s.CreatePrincipal(ctx, admin, "user", "reader", false))
	must(s.CreatePrincipal(ctx, admin, "group", "staff", false))
	must(s.AddMember(ctx, admin, "staff", "reader"))
	must(s.SetGrant(ctx, admin, "staff", "company/", acl.Read))
	must(s.SetFolder(ctx, admin, "company/hr/", true, "HR only"))
	tok, _, err = s.CreateToken(ctx, admin, "reader", "eval", acl.Read, 0)
	must(err)
	reader := auth(t, s, tok)
	const sealed = "company/hr/salary.md"
	for _, doc := range [][2]string{
		{"company/billing.md", "Email the invoice to the accounts team."},
		{"company/credits.md", "Attach the original invoice when requesting a credit."},
		{"company/time-off.md", "Planlæg ferie med din leder."},
		{"company/launch.md", "The rocket launches after the final check."},
		{"company/incident.md", "For storefront outage CB742, notify the on-call lead."},
		{sealed, "Salary adjustments take effect next month."},
	} {
		_, err := s.Write(ctx, admin, WriteInput{Path: doc[0], Content: doc[1]})
		must(err)
	}
	n, err := s.EmbedPending(ctx, 100)
	must(err)
	if n != 6 {
		t.Fatalf("embedded %d docs, want 6", n)
	}
	cases := []struct {
		query    string
		relevant []string
	}{
		{"invoice", []string{"company/billing.md", "company/credits.md"}},
		{"faktura", []string{"company/billing.md", "company/credits.md"}},
		{"vacation", []string{"company/time-off.md"}},
		{"raket", []string{"company/launch.md"}},
		{"CB742", []string{"company/incident.md"}},
	}
	const k, rounds = 3, 20
	search := func(id *Identity, mode, query string) []Hit {
		t.Helper()
		hits, err := s.Search(ctx, id, SearchInput{Query: query, Mode: mode, Limit: k})
		must(err)
		return hits
	}
	contains := func(hits []Hit, path string) bool {
		return slices.ContainsFunc(hits, func(h Hit) bool { return h.Path == path })
	}
	modes := [...]string{"keyword", "semantic", "hybrid"}
	type stats struct {
		rr, recall float64
		timings    []time.Duration
	}
	var results [len(modes)]stats
	for i, mode := range modes {
		if !contains(search(admin, mode, "salary"), sealed) {
			t.Fatalf("%s: administrator positive control failed", mode)
		}
		if contains(search(reader, mode, "salary"), sealed) {
			t.Fatalf("%s: restricted result visible to reader", mode)
		}
		for _, c := range cases {
			hits := search(reader, mode, c.query)
			matched := 0
			for rank, hit := range hits {
				if strings.HasPrefix(hit.Path, "company/hr/") {
					t.Fatalf("%s: restricted result visible for %q", mode, c.query)
				}
				if slices.Contains(c.relevant, hit.Path) {
					if matched == 0 {
						results[i].rr += 1 / float64(rank+1)
					}
					matched++
				}
			}
			results[i].recall += float64(matched) / float64(len(c.relevant))
		}
	}
	for r := range rounds {
		for j, c := range cases {
			for off := range modes {
				i := (r + j + off) % len(modes)
				start := time.Now()
				search(reader, modes[i], c.query)
				results[i].timings = append(results[i].timings, time.Since(start))
			}
		}
	}
	for i, result := range results {
		// A failed hybrid vector leg can silently fall back to keyword. Check
		// the mode actually executed, including during timed calls.
		var calls int
		must(s.DB.QueryRow(ctx, `SELECT count(*) FROM audit
			WHERE tenant_id=$1 AND action='search' AND detail->>'mode'=$2`, admin.TenantID, modes[i]).Scan(&calls))
		if want := 2 + len(cases)*(1+rounds); calls != want {
			t.Fatalf("%s: executed %d searches, want %d", modes[i], calls, want)
		}
		slices.Sort(result.timings)
		p95 := result.timings[(95*len(result.timings)+99)/100-1]
		t.Logf("%s: MRR@%d=%.3f recall@%d=%.3f p95=%s (%d warm queries)", modes[i], k, result.rr/float64(len(cases)), k, result.recall/float64(len(cases)), p95, len(result.timings))
	}
}
