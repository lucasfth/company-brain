// Package connector is the base for source connectors: every connector syncs
// documents into the company brain through the normal store write path, under
// a dedicated system principal, so ACL, history and audit all apply.
package connector

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/lucasfth/company-brain/internal/acl"
	"github.com/lucasfth/company-brain/internal/store"
)

// Result reports what a sync did, per file. Removed lists documents that
// exist under the prefix but are absent from the source: they are left in
// place, never deleted.
type Result struct {
	Created   []string `json:"created"`
	Updated   []string `json:"updated"`
	Unchanged []string `json:"unchanged"`
	Skipped   []string `json:"skipped"`
	Removed   []string `json:"removed_at_source"`
	SyncedAt  string   `json:"synced_at"`
}

// File describes one source file as it was walked.
type File struct {
	Path    string // slash-separated path relative to the source root
	Content []byte
	SHA256  string
}

// Connector syncs one source into the brain.
type Connector interface {
	// Name is the stable identifier of the connector, e.g. "markdown".
	Name() string
	// DefaultPrefix is the connector's default target folder prefix, or
	// the empty string when it has none.
	DefaultPrefix() string
	// Sync walks the source and writes every changed document under
	// prefix, removing nothing: a document deleted at the source is left
	// in place and listed in Result.Removed.
	Sync(ctx context.Context, st *store.Store, tenant int64, prefix string) (Result, error)
}

// Walk returns every non-hidden *.md file under root, skipping dot
// directories, with cleaned slash paths relative to root.
func Walk(root string) ([]File, error) {
	var out []File
	root = filepath.Clean(root)
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != root && strings.HasPrefix(d.Name(), ".") {
				return fs.SkipDir
			}
			return nil
		}
		if strings.HasPrefix(d.Name(), ".") || !strings.HasSuffix(strings.ToLower(d.Name()), ".md") {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		out = append(out, File{Path: filepath.ToSlash(rel), Content: b, SHA256: hexSHA(b)})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

func hexSHA(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// System returns a system identity for the named connector, creating the
// principal on first use. It has no tokens and cannot get any.
func System(ctx context.Context, st *store.Store, tenant int64, name string) (*store.Identity, error) {
	var pid int64
	err := st.DB.QueryRow(ctx, `SELECT id FROM principals WHERE tenant_id=$1 AND is_system AND name=$2`, tenant, name).Scan(&pid)
	if errors.Is(err, pgx.ErrNoRows) {
		err = st.DB.QueryRow(ctx, `INSERT INTO principals (tenant_id, kind, name, is_system) VALUES ($1,'user',$2,true) RETURNING id`, tenant, name).Scan(&pid)
	}
	if err != nil {
		return nil, fmt.Errorf("connector system principal %q: %w", name, err)
	}
	return &store.Identity{TenantID: tenant, PrincipalID: pid, Name: name, Admin: true,
		Policy: acl.Policy{Admin: true, Cap: acl.Write}}, nil
}

// Registry maps connector names to constructors, so both the CLI and the
// admin_sync tool build a connector the same way.
var registry = map[string]func() (Connector, error){
	"affine": func() (Connector, error) { return NewAFFiNE() },
}

// New builds the named connector from environment.
func New(name string) (Connector, error) {
	f, ok := registry[name]
	if !ok {
		return nil, fmt.Errorf("unknown connector %q (known: affine)", name)
	}
	return f()
}

// DefaultPrefix returns the connector's default target folder prefix, or
// the empty string when it has none.
func (a *AFFiNE) DefaultPrefix() string { return AFFINE_PREFIX }

// Sync walks files into the brain under prefix, hash-comparing each and
func Sync(ctx context.Context, st *store.Store, me *store.Identity, tenant int64, prefix string, files []File) (Result, error) {
	// Normalize the prefix once so writes and the removed-source scan
	// address exactly the same folder, trailing slash included.
	prefix, err := acl.CleanFolderPath(prefix)
	if err != nil {
		return Result{}, fmt.Errorf("prefix %q: %w", prefix, err)
	}
	res := Result{Created: []string{}, Updated: []string{}, Unchanged: []string{}, Skipped: []string{}, Removed: []string{}}
	for _, f := range files {
		target, err := acl.CleanDocPath(path.Join(prefix, f.Path))
		if err != nil {
			res.Skipped = append(res.Skipped, f.Path+" ("+err.Error()+")")
			continue
		}
		cur, err := st.Read(ctx, me, store.ReadInput{Path: target})
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return res, fmt.Errorf("read %s: %w", f.Path, err)
		}
		if err == nil && cur.SHA256 == f.SHA256 {
			res.Unchanged = append(res.Unchanged, f.Path)
			continue
		}
		reason := "import: new content"
		if cur != nil {
			reason = "import: updated"
		}
		wr, err := st.Write(ctx, me, store.WriteInput{Path: target, Content: string(f.Content), Reason: reason})
		if err != nil {
			return res, fmt.Errorf("write %s: %w", f.Path, err)
		}
		if wr.Status != "written" {
			res.Skipped = append(res.Skipped, f.Path+" ("+wr.Status+")")
			continue
		}
		if cur == nil {
			res.Created = append(res.Created, f.Path)
		} else {
			res.Updated = append(res.Updated, f.Path)
		}
	}
	// Report, never delete: documents under the prefix that the source no
	// longer has are listed and left in place. Query directly so the set
	// is complete, not capped by a page.
	seen := make(map[string]bool, len(files))
	for _, f := range files {
		seen[filepath.ToSlash(path.Join(prefix, f.Path))] = true
	}
	rows, err := st.DB.Query(ctx, `SELECT d.path FROM documents d
	     WHERE d.tenant_id=$1 AND d.purged_at IS NULL AND d.archived_at IS NULL
	       AND starts_with(d.path, $2) ORDER BY d.path`, tenant, prefix)
	if err != nil {
		return res, fmt.Errorf("list %s: %w", prefix, err)
	}
	defer rows.Close()
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return res, err
		}
		if !seen[p] {
			res.Removed = append(res.Removed, p)
		}
	}
	res.SyncedAt = time.Now().UTC().Format(time.RFC3339)
	return res, nil
}
