// import walks a local directory or clones a git URL and syncs every *.md
// file into the brain under a prefix. Re-running is idempotent: unchanged
// content is skipped by content hash.
package main

import (
	"context"
	"flag"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/transport"
	"github.com/go-git/go-git/v5/plumbing/transport/http"
	"github.com/lucasfth/company-brain/internal/acl"
	"github.com/lucasfth/company-brain/internal/connector"
	"github.com/lucasfth/company-brain/internal/store"
)

func runImport(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("import", flag.ExitOnError)
	tenant := fs.String("tenant", "", "company slug (required)")
	src := fs.String("src", "", "directory path or Git URL (required)")
	prefixFlag := fs.String("prefix", "", "path under which documents are stored, e.g. company/docs (required)")
	ref := fs.String("ref", "", "git branch or tag (only for Git URL sources)")
	fs.Parse(args)
	if *tenant == "" || *src == "" || *prefixFlag == "" {
		fmt.Fprintln(fs.Output(), "usage: company-brain import -tenant <slug> -src <dir|git URL> -prefix company/docs [-ref <branch>]")
		return fmt.Errorf("import needs -tenant, -src and -prefix")
	}
	prefix, err := acl.CleanFolderPath(*prefixFlag)
	if err != nil {
		return fmt.Errorf("prefix %q: %w", *prefixFlag, err)
	}
	p, err := sourcePath(ctx, *src, *ref)
	if err != nil {
		return err
	}
	if p.cleanup {
		defer os.RemoveAll(p.dir)
	}

	files, err := connector.Walk(p.dir)
	if err != nil {
		return err
	}

	st, err := openStore(ctx)
	if err != nil {
		return err
	}
	defer st.Close()

	id, err := tenantID(ctx, st, *tenant)
	if err != nil {
		return err
	}
	pr, err := connector.System(ctx, st, id, "import")
	if err != nil {
		return fmt.Errorf("system identity: %w", err)
	}

	out, err := connector.Sync(ctx, st, pr, id, prefix, files)
	if err != nil {
		return err
	}
	fmt.Printf("import: tenant=%s src=%s prefix=%s\n", *tenant, redactURL(*src), prefix)
	fmt.Printf("  created   %d\n  updated   %d\n  unchanged %d\n  removed   %d\n  skipped   %d\n",
		len(out.Created), len(out.Updated), len(out.Unchanged), len(out.Removed), len(out.Skipped))
	return nil
}

// sourcePath resolves a source to a directory on disk. A Git URL is cloned
// into a temp dir with go-git (optionally checking out ref); a local path
// is used directly.
type localPath struct {
	dir     string
	cleanup bool
}

func sourcePath(ctx context.Context, src, ref string) (*localPath, error) {
	if isGitURL(src) {
		return cloneSrc(ctx, src, ref)
	}
	abs, err := filepath.Abs(src)
	if err != nil {
		return nil, fmt.Errorf("local source not reachable: %w", err)
	}
	if _, err := os.Stat(abs); err != nil {
		return nil, fmt.Errorf("local source not reachable: %w", err)
	}
	return &localPath{dir: abs}, nil
}

func isGitURL(s string) bool {
	return strings.HasPrefix(s, "git@") || strings.HasPrefix(s, "https://") || strings.HasPrefix(s, "http://")
}

// redactURL hides userinfo (user:pass@) in a URL before it is printed.
func redactURL(s string) string {
	if i := strings.Index(s, "@"); i != -1 && strings.Index(s, "://") < i && !strings.Contains(s[:i], "/") {
		// scp-style git@host:path — no userinfo to hide.
		return s
	}
	if u, err := url.Parse(s); err == nil && u.User != nil {
		return u.Redacted()
	}
	return s
}

// cloneSrc clones the URL into a temp dir with go-git (pure Go, no git
// executable), checking out ref when given.
func cloneSrc(ctx context.Context, raw, ref string) (*localPath, error) {
	dir, err := os.MkdirTemp("", "cb-import-")
	if err != nil {
		return nil, err
	}
	repo, err := gogit.PlainCloneContext(ctx, dir, false, &gogit.CloneOptions{
		URL:  raw,
		Auth: authFromURL(raw),
	})
	if err != nil {
		os.RemoveAll(dir)
		return nil, fmt.Errorf("clone %s: %w", redactURL(raw), err)
	}
	if ref != "" {
		w, err := repo.Worktree()
		if err != nil {
			os.RemoveAll(dir)
			return nil, err
		}
		h, err := repo.ResolveRevision(plumbing.Revision("refs/remotes/origin/" + ref))
		if err != nil {
			os.RemoveAll(dir)
			return nil, fmt.Errorf("checkout %s: %w", ref, err)
		}
		if err := w.Checkout(&gogit.CheckoutOptions{Hash: *h, Force: true}); err != nil {
			os.RemoveAll(dir)
			return nil, fmt.Errorf("checkout %s: %w", ref, err)
		}
	}
	return &localPath{dir: dir, cleanup: true}, nil
}

// authFromURL builds go-git credentials from a URL's userinfo.
func authFromURL(raw string) transport.AuthMethod {
	u, err := url.Parse(raw)
	if err != nil || u.User == nil {
		return nil
	}
	pass, _ := u.User.Password()
	return &http.BasicAuth{Username: u.User.Username(), Password: pass}
}

// tenantID looks a tenant up by slug, creating nothing.
func tenantID(ctx context.Context, st *store.Store, slug string) (int64, error) {
	var id int64
	err := st.DB.QueryRow(ctx, `SELECT id FROM tenants WHERE slug=$1`, slug).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("unknown tenant %q: %w", slug, err)
	}
	return id, nil
}
