package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/lucasfth/company-brain/internal/acl"
)

// conceptEmbedder maps words to concept dimensions so Danish and English
// synonyms land on the same vector, like a real multilingual model.
type conceptEmbedder struct{ fail bool }

var concepts = [][]string{
	{"vacation", "holiday", "ferie", "fridage"},
	{"salary", "pay", "løn", "lønning"},
	{"invoice", "faktura", "bill"},
	{"rocket", "raket"},
}

func (e *conceptEmbedder) Embed(_ context.Context, texts []string, _ bool) ([][]float32, error) {
	if e.fail {
		return nil, errors.New("embedder down")
	}
	out := make([][]float32, len(texts))
	for i, t := range texts {
		v := make([]float32, len(concepts)+1)
		v[len(concepts)] = 0.01 // never a zero vector
		for _, w := range strings.Fields(strings.ToLower(t)) {
			w = strings.Trim(w, ".,#:!?")
			for c, syn := range concepts {
				for _, s := range syn {
					if w == s {
						v[c]++
					}
				}
			}
		}
		out[i] = v
	}
	return out, nil
}

func TestHybridSearch(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	emb := &conceptEmbedder{}
	must(s.EnableVectors(ctx, emb, len(concepts)+1))
	must(s.EnableVectors(ctx, emb, len(concepts)+1)) // idempotent

	tok, err := s.Bootstrap(ctx, "acme", "Acme", "root", time.Hour)
	must(err)
	admin := auth(t, s, tok)
	must(s.CreatePrincipal(ctx, admin, "user", "bob", false))
	must(s.CreatePrincipal(ctx, admin, "group", "employees", false))
	must(s.AddMember(ctx, admin, "employees", "bob"))
	must(s.SetGrant(ctx, admin, "employees", "company/", acl.Read))
	must(s.SetFolder(ctx, admin, "company/hr/", true, "HR only"))
	bobTok, _, err := s.CreateToken(ctx, admin, "bob", "agent", acl.Write, 0)
	must(err)
	bob := auth(t, s, bobTok)

	write := func(path, content string) {
		t.Helper()
		_, err := s.Write(ctx, admin, WriteInput{Path: path, Content: content})
		must(err)
	}
	write("company/ferie.md", "# Ferieregler\nAlle ansatte har 25 fridage om året.")
	write("company/hr/loen.md", "# Løn\nLønning sker den sidste bankdag.")
	write("company/rockets.md", "# Rockets\nOur rocket launches on Friday.")
	// A long document: the match is only in a late chunk.
	write("company/manual.md", "# Manual\n"+strings.Repeat("filler text here. ", 300)+"Send the invoice to finance.")

	n, err := s.EmbedPending(ctx, 100)
	must(err)
	if n != 4 {
		t.Fatalf("embedded %d, want 4", n)
	}
	if n, _ := s.EmbedPending(ctx, 100); n != 0 {
		t.Fatalf("second pass embedded %d, want 0", n)
	}
	var chunks int
	must(s.DB.QueryRow(ctx, `SELECT count(*) FROM chunks c JOIN documents d ON d.id=c.doc_id WHERE d.path='company/manual.md'`).Scan(&chunks))
	if chunks < 2 {
		t.Fatalf("long doc has %d chunks, want several", chunks)
	}

	paths := func(h []Hit) []string {
		var p []string
		for _, x := range h {
			p = append(p, x.Path)
		}
		return p
	}

	// English query finds the Danish document: no shared keyword.
	h, err := s.Search(ctx, bob, SearchInput{Query: "vacation", Mode: "semantic", Limit: 2})
	must(err)
	if len(h) == 0 || h[0].Path != "company/ferie.md" || h[0].Snippet == "" {
		t.Fatalf("cross-lingual semantic: %v", paths(h))
	}
	if h, _ := s.Search(ctx, bob, SearchInput{Query: "vacation", Mode: "keyword"}); len(h) != 0 {
		t.Fatalf("keyword should not match: %v", paths(h))
	}
	// Hybrid merges both and still ranks the right one first.
	h, err = s.Search(ctx, bob, SearchInput{Query: "vacation"})
	must(err)
	if len(h) == 0 || h[0].Path != "company/ferie.md" {
		t.Fatalf("hybrid: %v", paths(h))
	}
	// Late-chunk match.
	h, err = s.Search(ctx, bob, SearchInput{Query: "faktura", Mode: "semantic", Limit: 1})
	must(err)
	if len(h) != 1 || h[0].Path != "company/manual.md" || strings.HasPrefix(h[0].Snippet, "# Manual") {
		t.Fatalf("late chunk: snippet should come from the matching chunk, got %+v", h)
	}

	// Permissions: bob cannot find the sealed HR doc by meaning; admin can.
	for _, mode := range []string{"semantic", "hybrid"} {
		h, err = s.Search(ctx, bob, SearchInput{Query: "salary", Mode: mode, Limit: 50})
		must(err)
		for _, x := range h {
			if strings.HasPrefix(x.Path, "company/hr/") {
				t.Fatalf("%s leaked sealed doc to bob: %v", mode, paths(h))
			}
		}
	}
	h, err = s.Search(ctx, admin, SearchInput{Query: "salary", Mode: "semantic", Limit: 1})
	must(err)
	if len(h) != 1 || h[0].Path != "company/hr/loen.md" {
		t.Fatalf("admin semantic: %v", paths(h))
	}

	// Supersede: stale vectors are ignored until re-embedded.
	write("company/rockets.md", "# Rockets\nThe launch is now about invoices.")
	h, _ = s.Search(ctx, bob, SearchInput{Query: "rocket", Mode: "semantic", Limit: 50})
	for _, x := range h {
		if x.Path == "company/rockets.md" {
			t.Fatalf("stale vector served: %v", paths(h))
		}
	}
	if n, _ := s.EmbedPending(ctx, 100); n != 1 {
		t.Fatalf("re-embedded %d, want 1", n)
	}

	// Purge erases the vectors too.
	_, err = s.Purge(ctx, admin, "company/hr/loen.md", "gdpr")
	must(err)
	var left int
	must(s.DB.QueryRow(ctx, `SELECT count(*) FROM chunks c JOIN documents d ON d.id=c.doc_id WHERE d.path='company/hr/loen.md'`).Scan(&left))
	if left != 0 {
		t.Fatalf("purge left %d chunks", left)
	}
	if n, _ := s.EmbedPending(ctx, 100); n != 0 {
		t.Fatalf("purged doc re-embedded (%d)", n)
	}

	// Embedder outage: hybrid degrades to keyword, semantic errors.
	emb.fail = true
	h, err = s.Search(ctx, bob, SearchInput{Query: "Rockets"})
	must(err)
	if len(h) != 1 {
		t.Fatalf("degraded hybrid: %v", paths(h))
	}
	if _, err := s.Search(ctx, bob, SearchInput{Query: "Rockets", Mode: "semantic"}); err == nil {
		t.Fatal("semantic should fail when the embedder is down")
	}
	if _, err := s.Search(ctx, bob, SearchInput{Query: "x", Mode: "bogus"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad mode: %v", err)
	}
}

func TestChunk(t *testing.T) {
	if c := chunk("short"); len(c) != 1 || c[0] != [2]int{0, 5} {
		t.Fatalf("short: %v", c)
	}
	long := strings.Repeat("æ", 3000)
	c := chunk(long)
	if c[0][0] != 0 || c[len(c)-1][0]+c[len(c)-1][1] != 3000 {
		t.Fatalf("coverage: %v", c)
	}
	for i := 1; i < len(c); i++ {
		if c[i][0] >= c[i-1][0]+c[i-1][1] {
			t.Fatalf("no overlap at %d: %v", i, c)
		}
	}
}
