package store

// The encrypted backup: exports a tenant's documents to deterministic,
// age-encrypted files for git-backed storage. Postgres stays the source of
// truth; the backup is a rollback copy. It runs as the cb-backup system
// principal and records exactly one audit row per run — never document
// content. The git persistence and the nightly loop are layered on top.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/lucasfth/company-brain/internal/acl"
	"github.com/lucasfth/company-brain/internal/backup"
)

const backupName = "cb-backup"

// BackupReport summarises one tenant's backup run. It carries no content.
type BackupReport struct {
	Tenant     string `json:"tenant"`
	Docs       int    `json:"docs"`
	Revisions  int    `json:"revisions"`
	TreeHash   string `json:"tree_hash"`
	Dir        string `json:"dir"`
	Skipped    bool   `json:"skipped,omitempty"`
	CommitHash string `json:"commit_hash,omitempty"`
}

// backupConfig reads the backup configuration from the environment.
func backupConfig() (backup.Config, error) {
	nameKey := os.Getenv("BACKUP_NAME_KEY")
	if nameKey == "" {
		return backup.Config{}, fmt.Errorf("BACKUP_NAME_KEY is not set")
	}
	var recipients []string
	for _, r := range strings.Split(os.Getenv("BACKUP_AGE_RECIPIENTS"), ",") {
		if r = strings.TrimSpace(r); r != "" {
			recipients = append(recipients, r)
		}
	}
	if len(recipients) == 0 {
		return backup.Config{}, fmt.Errorf("BACKUP_AGE_RECIPIENTS is not set")
	}
	return backup.Config{
		NameKey:    []byte(nameKey),
		Recipients: recipients,
		GitDir:     os.Getenv("BACKUP_GIT_DIR"),
		GitRemote:  os.Getenv("BACKUP_GIT_REMOTE"),
		GitToken:   os.Getenv("BACKUP_GIT_TOKEN"),
	}, nil
}

// backupPrincipal returns the company's backup system principal, creating it
// on first use. It has no tokens and cannot get any.
func (s *Store) backupPrincipal(ctx context.Context, tenant int64) (*Identity, error) {
	var pid int64
	err := s.DB.QueryRow(ctx, `SELECT id FROM principals WHERE tenant_id=$1 AND name=$2`, tenant, backupName).Scan(&pid)
	if errors.Is(err, pgx.ErrNoRows) {
		err = s.DB.QueryRow(ctx, `INSERT INTO principals (tenant_id, kind, name, is_system) VALUES ($1,'user',$2,true) RETURNING id`,
			tenant, backupName).Scan(&pid)
	}
	if err != nil {
		return nil, fmt.Errorf("backup principal: %w", err)
	}
	return &Identity{TenantID: tenant, PrincipalID: pid, Name: backupName, Admin: true,
		Policy: acl.Policy{Admin: true, Cap: acl.Write}}, nil
}

// backupData reads every current document and the full revision history of
// one tenant. Purged tombstones contribute history rows with empty content.
func (s *Store) backupData(ctx context.Context, tenant int64) ([]backup.Doc, []backup.Rev, error) {
	rows, err := s.DB.Query(ctx, `
		SELECT d.path, d.current_rev, v.content, coalesce(p.name,''), d.updated_at
		FROM documents d
		JOIN versions v ON v.doc_id = d.id AND v.rev = d.current_rev
		LEFT JOIN principals p ON p.id = v.author_id
		WHERE d.tenant_id=$1 AND d.purged_at IS NULL
		ORDER BY d.path`, tenant)
	if err != nil {
		return nil, nil, err
	}
	docs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (backup.Doc, error) {
		var d backup.Doc
		return d, r.Scan(&d.Path, &d.Rev, &d.Content, &d.Author, &d.UpdatedAt)
	})
	if err != nil {
		return nil, nil, err
	}
	hrows, err := s.DB.Query(ctx, `
		SELECT d.path, v.rev, v.content, coalesce(p.name,''), v.reason, v.valid_from, v.valid_to,
		       (d.purged_at IS NOT NULL)
		FROM documents d
		JOIN versions v ON v.doc_id = d.id
		LEFT JOIN principals p ON p.id = v.author_id
		WHERE d.tenant_id=$1
		ORDER BY d.path, v.rev`, tenant)
	if err != nil {
		return nil, nil, err
	}
	hist, err := pgx.CollectRows(hrows, func(r pgx.CollectableRow) (backup.Rev, error) {
		var x backup.Rev
		return x, r.Scan(&x.Path, &x.Rev, &x.Content, &x.Author, &x.Reason, &x.ValidFrom, &x.ValidTo, &x.Purged)
	})
	return docs, hist, err
}

// tenantSlug maps a tenant id to its slug for reports.
func (s *Store) tenantSlug(ctx context.Context, tenant int64) (string, error) {
	var slug string
	err := s.DB.QueryRow(ctx, `SELECT slug FROM tenants WHERE id=$1`, tenant).Scan(&slug)
	return slug, err
}

// BackupTenant exports one tenant to dir. It records one audit row and one
// backup_runs row. When skipUnchanged is set and today's run already produced
// the same tree hash, it does nothing and reports Skipped.
func (s *Store) BackupTenant(ctx context.Context, tenant int64, dir string, skipUnchanged bool) (*BackupReport, error) {
	id, err := s.backupPrincipal(ctx, tenant)
	if err != nil {
		return nil, err
	}
	slug, err := s.tenantSlug(ctx, tenant)
	if err != nil {
		return nil, err
	}
	docs, hist, err := s.backupData(ctx, tenant)
	if err != nil {
		return nil, err
	}
	cfg, err := backupConfig()
	if err != nil {
		return nil, err
	}
	manifest, _, err := backup.BuildExport(cfg, slug, docs, hist)
	if err != nil {
		return nil, err
	}
	tree := backup.TreeHash(manifest)

	rep := &BackupReport{Tenant: slug, Docs: len(docs), Revisions: len(hist), TreeHash: tree, Dir: dir}
	if skipUnchanged {
		var prev string
		err := s.DB.QueryRow(ctx, `SELECT tree_hash FROM backup_runs
			WHERE tenant_id=$1 AND day=$2 AND error='' AND finished_at IS NOT NULL
			ORDER BY id DESC LIMIT 1`,
			tenant, time.Now().UTC().Format(time.DateOnly)).Scan(&prev)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		if err == nil && prev == tree && dir != "" {
			// Same data as today's last completed run: nothing to write.
			rep.Skipped = true
			s.Audit(ctx, id, "backup.export", "", map[string]any{"skipped": true, "tree_hash": tree, "docs": len(docs)})
			return rep, nil
		}
	}
	if _, err := backup.WriteStaging(cfg, dir, slug, docs, hist); err != nil {
		return nil, err
	}
	commit, err := cfg.GitCommit(dir, fmt.Sprintf("backup %s %s: %d docs", slug, time.Now().UTC().Format(time.DateOnly), len(docs)))
	if err != nil {
		return nil, fmt.Errorf("git: %w", err)
	}
	rep.CommitHash = commit
	s.recordBackupRun(ctx, tenant, tree, len(docs), commit)
	s.Audit(ctx, id, "backup.export", "", map[string]any{"docs": len(docs), "revisions": len(hist), "tree_hash": tree, "commit": commit, "dir": dir})
	return rep, nil
}

func (s *Store) recordBackupRun(ctx context.Context, tenant int64, tree string, docs int, commit string) {
	_, _ = s.DB.Exec(ctx, `INSERT INTO backup_runs (tenant_id, day, tree_hash, doc_count, commit_hash, finished_at)
		VALUES ($1, $2, $3, $4, $5, now())`,
		tenant, time.Now().UTC().Format(time.DateOnly), tree, docs, commit)
}

// BackupAll runs the backup for every tenant (or one slug when slug is set).
func (s *Store) BackupAll(ctx context.Context, dir, slug string, skipUnchanged bool) ([]*BackupReport, error) {
	q := `SELECT id FROM tenants`
	args := []any{}
	if slug != "" {
		q += ` WHERE slug=$1`
		args = append(args, slug)
	}
	q += ` ORDER BY id`
	rows, err := s.DB.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	tenants, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, err
	}
	var reps []*BackupReport
	var errs []error
	for _, t := range tenants {
		rep, err := s.BackupTenant(ctx, t, dir, skipUnchanged)
		switch {
		case err != nil:
			errs = append(errs, fmt.Errorf("%s: %w", slugOrID(t), err))
		default:
			reps = append(reps, rep)
		}
	}
	return reps, errors.Join(errs...)
}

func slugOrID(id int64) string { return fmt.Sprintf("tenant %d", id) }

// BackupDue runs the backup for every tenant whose nightly backup is due:
// setting backup_enabled (default off) and backup_hour (UTC, default 3), once
// per day per tenant, skipping unchanged data. Mirrors DreamDue. dir is where
// the encrypted, git-versioned backup lives (BACKUP_GIT_DIR).
func (s *Store) BackupDue(ctx context.Context, now time.Time, force bool, dir string) ([]*BackupReport, error) {
	rows, err := s.DB.Query(ctx, `SELECT id FROM tenants ORDER BY id`)
	if err != nil {
		return nil, err
	}
	tenants, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, err
	}
	now = now.UTC()
	var reps []*BackupReport
	var errs []error
	for _, t := range tenants {
		if !force {
			if dir == "" || s.settingVal(ctx, t, "backup_enabled", 0) == 0 ||
				now.Hour() < s.settingVal(ctx, t, "backup_hour", 3) {
				continue
			}
			var done bool
			if err := s.DB.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM backup_runs
				WHERE tenant_id=$1 AND day=$2 AND error='' AND finished_at IS NOT NULL)`,
				t, now.Format(time.DateOnly)).Scan(&done); err != nil {
				return reps, err
			}
			if done {
				continue
			}
		}
		slug, _ := s.tenantSlug(ctx, t)
		rep, err := s.BackupTenant(ctx, t, dir, true)
		switch {
		case err != nil:
			errs = append(errs, fmt.Errorf("%s: %w", slug, err))
		default:
			reps = append(reps, rep)
		}
	}
	return reps, errors.Join(errs...)
}

// RestoreReport summarises a restore.
type RestoreReport struct {
	Tenant    string `json:"tenant"`
	Docs      int    `json:"docs"`
	Revisions int    `json:"revisions"`
	DryRun    bool   `json:"dry_run,omitempty"`
}

// Restore recreates a tenant's documents and full revision history from an
// encrypted backup directory. The target tenant must be empty. at (a commit
// hash or ref) checks out a point in time first; empty uses the working tree.
// Documents are recreated through the normal write path as the cb-backup
// principal, so history, audit and the ACL all apply. The restoring principal
// is recorded as author (original authorship and timestamps are not carried);
// each revision's original reason is preserved.
func (s *Store) Restore(ctx context.Context, slug, fromDir, identityFile, at string, dryRun bool) (*RestoreReport, error) {
	var tenantID int64
	if err := s.DB.QueryRow(ctx, `SELECT id FROM tenants WHERE slug=$1`, slug).Scan(&tenantID); err != nil {
		return nil, fmt.Errorf("tenant %q: %w", slug, err)
	}
	var docCount int
	if err := s.DB.QueryRow(ctx, `SELECT count(*) FROM documents WHERE tenant_id=$1`, tenantID).Scan(&docCount); err != nil {
		return nil, err
	}
	if docCount > 0 && !dryRun {
		return nil, fmt.Errorf("tenant %q already has %d documents; restore needs an empty tenant", slug, docCount)
	}
	cfg, err := backupConfig()
	if err != nil {
		return nil, err
	}
	if err := backup.GitCheckout(fromDir, at); err != nil {
		return nil, err
	}
	restored, err := backup.ReadDir(cfg, fromDir, identityFile)
	if err != nil {
		return nil, err
	}
	rep := &RestoreReport{Tenant: slug, Docs: len(restored.Docs), Revisions: len(restored.History), DryRun: dryRun}
	if dryRun {
		return rep, nil
	}
	id, err := s.backupPrincipal(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	byPath := make(map[string][]backup.HistoryLine)
	for _, l := range restored.History {
		byPath[l.Path] = append(byPath[l.Path], l)
	}
	paths := make([]string, 0, len(byPath))
	for p := range byPath {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		revs := byPath[p] // grouped in (path, rev) order from the export
		for i, l := range revs {
			in := WriteInput{Path: p, Content: l.Content, Reason: l.Reason}
			if i > 0 {
				er := revs[i-1].Rev
				in.ExpectedRev = &er
			}
			if _, err := s.Write(ctx, id, in); err != nil {
				return nil, fmt.Errorf("restore %s rev %d: %w", p, l.Rev, err)
			}
		}
	}
	s.Audit(ctx, id, "backup.restore", "", map[string]any{"docs": len(restored.Docs), "revisions": len(restored.History), "from": fromDir, "at": at})
	return rep, nil
}
