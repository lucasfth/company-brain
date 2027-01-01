package store

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/lucasfth/company-brain/internal/acl"
)

// Read-only views for the Tokens, Settings and Audit admin pages, plus token
// revocation and the proposal-vs-current diff. Every mutation and read audits
// exactly as the MCP tool path does.

// TokenRow is one token in the admin token list.
type TokenRow struct {
	ID         int64
	User       string
	Label      string
	MaxLevel   string
	CreatedAt  time.Time
	ExpiresAt  time.Time
	RevokedAt  *time.Time
	LastUsedAt *time.Time
	Status     string
}

// Tokens lists every token with its owner and derived status.
func (s *Store) Tokens(ctx context.Context, id *Identity) ([]TokenRow, error) {
	if err := requireAdmin(id); err != nil {
		return nil, err
	}
	rows, err := s.DB.Query(ctx, `
		SELECT t.id, p.name, t.label, t.max_level, t.created_at, t.expires_at, t.revoked_at, t.last_used_at
		FROM tokens t JOIN principals p ON p.id = t.principal_id
		WHERE t.principal_id IN (SELECT id FROM principals WHERE tenant_id=$1)
		ORDER BY p.name, t.created_at`, id.TenantID)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (TokenRow, error) {
		var t TokenRow
		var lvl int16
		err := r.Scan(&t.ID, &t.User, &t.Label, &lvl, &t.CreatedAt, &t.ExpiresAt, &t.RevokedAt, &t.LastUsedAt)
		t.MaxLevel = acl.Level(lvl).String()
		switch {
		case t.RevokedAt != nil:
			t.Status = "revoked"
		case t.ExpiresAt.Before(time.Now()):
			t.Status = "expired"
		default:
			t.Status = "active"
		}
		return t, err
	})
	if err != nil {
		return nil, err
	}
	s.Audit(ctx, id, "admin_tokens", "", map[string]any{"count": len(out)})
	return out, nil
}

// RevokeToken retires a token before its expiry. Audited like CreateToken.
func (s *Store) RevokeToken(ctx context.Context, id *Identity, tokenID int64) error {
	if err := requireAdmin(id); err != nil {
		return err
	}
	tag, err := s.DB.Exec(ctx, `
		UPDATE tokens t SET revoked_at=now()
		FROM principals p
		WHERE t.id=$1 AND t.principal_id=p.id AND p.tenant_id=$2 AND t.revoked_at IS NULL`, tokenID, id.TenantID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	s.Audit(ctx, id, "admin_revoke_token", "", map[string]any{"token_id": tokenID})
	return nil
}

// SettingRow is one admin_setting key with its stored or default value.
type SettingRow struct {
	Key      string
	Value    string
	IsString bool
}

// Settings lists every setting key the admin UI manages, current value first.
func (s *Store) Settings(ctx context.Context, id *Identity) ([]SettingRow, error) {
	if err := requireAdmin(id); err != nil {
		return nil, err
	}
	out := make([]SettingRow, 0, len(settingKeys)+1)
	for _, key := range []string{"archive_after_days", "audit_retention_days", "audit_retention_bytes", "token_default_days", "dream_enabled", "dream_hour", "dream_promote"} {
		out = append(out, SettingRow{Key: key, Value: strconv.Itoa(s.settingVal(ctx, id.TenantID, key, settingDefault(key)))})
	}
	out = append(out, SettingRow{Key: "company_prompt", Value: s.settingString(ctx, id.TenantID, "company_prompt"), IsString: true})
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

// settingDefault mirrors the defaults documented on the MCP tools.
func settingDefault(key string) int {
	switch key {
	case "archive_after_days":
		return 30
	case "audit_retention_days":
		return 365
	case "audit_retention_bytes":
		return 0
	case "token_default_days":
		return 90
	case "dream_enabled":
		return 1
	case "dream_hour":
		return 2
	case "dream_promote":
		return 1
	}
	return 0
}

// AuditPage is one page of audit events with total counts for paging.
type AuditPage struct {
	Events []AuditEvent
	Total  int
	Page   int
	Pages  int
}

// AuditList returns one page of audit events, newest first, optionally
// filtered by exact principal name and/or action substring. Audited.
func (s *Store) AuditList(ctx context.Context, id *Identity, who, action string, page int) (AuditPage, error) {
	if err := requireAdmin(id); err != nil {
		return AuditPage{}, err
	}
	if page < 1 {
		page = 1
	}
	const pageSize = 50
	cond := []string{"a.tenant_id=$1"}
	args := []any{id.TenantID}
	n := len(args)
	if who != "" {
		n++
		cond = append(cond, "p.name=$"+strconv.Itoa(n))
		args = append(args, who)
	}
	if action != "" {
		n++
		cond = append(cond, "a.action ILIKE $"+strconv.Itoa(n))
		args = append(args, "%"+action+"%")
	}
	where := strings.Join(cond, " AND ")
	var total int
	if err := s.DB.QueryRow(ctx, `SELECT count(*) FROM audit a LEFT JOIN principals p ON p.id=a.principal_id WHERE `+where, args...).Scan(&total); err != nil {
		return AuditPage{}, err
	}
	args = append(args, pageSize, (page-1)*pageSize)
	rows, err := s.DB.Query(ctx, `
		SELECT a.id, a.at, coalesce(p.name, ''), a.action, a.path
		FROM audit a LEFT JOIN principals p ON p.id=a.principal_id
		WHERE `+where+` ORDER BY a.id DESC LIMIT $`+strconv.Itoa(n+1)+` OFFSET $`+strconv.Itoa(n+2), args...)
	if err != nil {
		return AuditPage{}, err
	}
	events, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (AuditEvent, error) {
		var e AuditEvent
		return e, r.Scan(&e.ID, &e.At, &e.Who, &e.Action, &e.Path)
	})
	if err != nil {
		return AuditPage{}, err
	}
	pages := (total + pageSize - 1) / pageSize
	s.Audit(ctx, id, "admin_audit", "", map[string]any{"page": page, "count": len(events)})
	return AuditPage{Events: events, Total: total, Page: page, Pages: pages}, nil
}

// ProposalView is a proposal with its current document content for the diff.
type ProposalView struct {
	Proposal Proposal
	Current  string
	Found    bool // false when the document is gone or the caller cannot read it
}

// ProposalWithCurrent loads one open proposal plus the current content of its
// path, so the UI can show a diff. Visibility matches Proposals: only the
// proposer or a caller with write on the path may see it. The current content
// comes from a read-only query: unlike store.Read it does not restore
// archived documents or touch last_accessed_at.
func (s *Store) ProposalWithCurrent(ctx context.Context, id *Identity, pid int64) (ProposalView, error) {
	if view, handled, err := s.promotionView(ctx, id, pid); handled || err != nil {
		return view, err
	}
	v := ProposalView{}
	var content, status string
	var proposer int64
	err := s.DB.QueryRow(ctx, `
		SELECT coalesce(p.content,''), p.path, p.status, p.proposer_id, p.base_rev, p.reason, p.created_at
		FROM proposals p
		WHERE p.id=$1 AND p.tenant_id=$2 AND NOT (p.reason LIKE 'dreamer: promoted from %' AND EXISTS (SELECT 1 FROM principals WHERE id=p.proposer_id AND is_system))`, pid, id.TenantID).
		Scan(&content, &v.Proposal.Path, &status, &proposer, &v.Proposal.BaseRev, &v.Proposal.Reason, &v.Proposal.CreatedAt)
	if err != nil {
		if err == pgx.ErrNoRows {
			return v, ErrNotFound
		}
		return v, err
	}
	v.Proposal.ID = pid
	v.Proposal.Status = status
	var proposerName string
	_ = s.DB.QueryRow(ctx, `SELECT name FROM principals WHERE id=$1`, proposer).Scan(&proposerName)
	v.Proposal.Proposer = proposerName
	// Visibility precedes the status check: a non-proposer without write on
	// the path gets ErrDenied for any proposal, whatever its status.
	if proposer != id.PrincipalID && id.Policy.LevelFor(v.Proposal.Path) < acl.Write {
		s.Audit(ctx, id, "denied_proposal", v.Proposal.Path, nil)
		return v, ErrDenied
	}
	if status != "open" {
		return v, fmt.Errorf("%w: proposal is %s", ErrInvalid, status)
	}
	// Return content only when the caller may decide the proposal, matching
	// the Proposals list rule: the proposer or a writer on the path.
	if id.Policy.LevelFor(v.Proposal.Path) >= acl.Write || proposer == id.PrincipalID {
		v.Proposal.Content = content
	}
	var docID int64
	var curRev int
	err = s.DB.QueryRow(ctx, `
		SELECT d.id, v.rev, v.content
		FROM documents d JOIN versions v ON v.doc_id = d.id AND v.rev = d.current_rev
		WHERE d.tenant_id=$1 AND d.path=$2 AND d.purged_at IS NULL`, id.TenantID, v.Proposal.Path).
		Scan(&docID, &curRev, &v.Current)
	if err == nil {
		v.Found = true
		// Audit like store.Read, marked as a proposal-diff view.
		s.Audit(ctx, id, "read", v.Proposal.Path, map[string]any{"rev": curRev, "via": "proposal_diff"})
	} else if err != pgx.ErrNoRows {
		return v, err
	}
	return v, nil
}
