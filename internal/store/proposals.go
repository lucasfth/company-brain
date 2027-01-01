package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/lucasfth/company-brain/internal/acl"
)

// Proposal is an edit waiting for someone with write access.
type Proposal struct {
	ID        int64     `json:"id"`
	Path      string    `json:"path"`
	Vault     string    `json:"vault"`
	BaseRev   int       `json:"base_rev"`
	Proposer  string    `json:"proposer"`
	Reason    string    `json:"reason,omitempty"`
	Status    string    `json:"status"`
	CreatedAt time.Time `json:"created_at"`
	Content   string    `json:"content,omitempty"`

	// CanDecide is true when the caller holds write on the path and may
	// accept the proposal. CanWithdraw is true when the caller proposed it
	// and may withdraw it (Decide with accept=false). Set by Proposals.
	CanDecide   bool   `json:"can_decide"`
	CanWithdraw bool   `json:"can_withdraw"`
	CanRelease  bool   `json:"can_release,omitempty"`
	Stage       string `json:"stage,omitempty"`
	SourcePath  string `json:"source_path,omitempty"` // owner projection only
}

// Proposals lists open proposals the caller may decide (write access on the
// path) plus the caller's own.
func (s *Store) Proposals(ctx context.Context, id *Identity, withContent bool) ([]Proposal, error) {
	rows, err := s.DB.Query(ctx, `
		SELECT p.id, p.path, p.base_rev, pr.name, p.reason, p.status, p.created_at, p.content
		FROM proposals p JOIN principals pr ON pr.id = p.proposer_id
		WHERE p.tenant_id=$1 AND p.status='open' AND NOT (pr.is_system AND p.reason LIKE 'dreamer: promoted from %') ORDER BY p.created_at LIMIT 500`, id.TenantID)
	if err != nil {
		return nil, err
	}
	all, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Proposal, error) {
		var p Proposal
		err := r.Scan(&p.ID, &p.Path, &p.BaseRev, &p.Proposer, &p.Reason, &p.Status, &p.CreatedAt, &p.Content)
		return p, err
	})
	if err != nil {
		return nil, err
	}
	out := []Proposal{}
	for _, p := range all {
		if p.Proposer != id.Name && id.Policy.LevelFor(p.Path) < acl.Write {
			continue
		}
		if !withContent {
			p.Content = ""
		}
		p.Vault = id.Vault(p.Path)
		p.CanDecide = id.Policy.LevelFor(p.Path) >= acl.Write
		p.CanWithdraw = p.Proposer == id.Name
		out = append(out, p)
	}
	reviews, err := s.promotionProposals(ctx, id, withContent)
	if err != nil {
		return nil, err
	}
	out = append(out, reviews...)
	s.Audit(ctx, id, "proposals", "", map[string]any{"count": len(out)})
	return out, nil
}

// Decide accepts or rejects a proposal. Accepting writes it as a new version
// and fails with ErrConflict if the document moved past the proposal's base.
// The proposer may withdraw their own proposal with accept=false.
func (s *Store) Decide(ctx context.Context, id *Identity, pid int64, accept bool, note string) (*WriteResult, error) {
	action := "reject"
	if accept {
		action = "accept"
	}
	if res, handled, err := s.decidePromotion(ctx, id, pid, action); handled || err != nil {
		return res, err
	}
	var res *WriteResult
	err := pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		var path, content, reason, status string
		var base int
		var proposer int64
		err := tx.QueryRow(ctx, `SELECT path, content, reason, base_rev, proposer_id, status FROM proposals
			WHERE id=$1 AND tenant_id=$2 AND NOT (reason LIKE 'dreamer: promoted from %' AND EXISTS (SELECT 1 FROM principals WHERE id=proposer_id AND is_system)) FOR UPDATE`, pid, id.TenantID).Scan(&path, &content, &reason, &base, &proposer, &status)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if status != "open" {
			return fmt.Errorf("%w: proposal is %s", ErrInvalid, status)
		}
		own := proposer == id.PrincipalID
		canWrite := id.Policy.LevelFor(path) >= acl.Write
		newStatus := "rejected"
		switch {
		case accept && canWrite:
			newStatus = "accepted"
		case !accept && canWrite:
		case !accept && own:
			newStatus = "withdrawn"
		default:
			return ErrDenied
		}
		res = &WriteResult{Status: newStatus, Path: path, ProposalID: pid}
		if accept {
			if reason == "" {
				reason = fmt.Sprintf("proposal %d", pid)
			}
			author := &Identity{TenantID: id.TenantID, PrincipalID: proposer}
			rev, err := writeVersion(ctx, tx, author, path, content, &base, reason, id.PrincipalID)
			if err != nil {
				return err
			}
			res.Rev = rev
		}
		_, err = tx.Exec(ctx, `UPDATE proposals SET status=$2, decided_by=$3, decided_at=now(), decision_note=$4 WHERE id=$1`,
			pid, newStatus, id.PrincipalID, note)
		return err
	})
	if err != nil {
		return nil, err
	}
	s.Audit(ctx, id, "proposal_"+res.Status, res.Path, map[string]any{"proposal_id": pid, "rev": res.Rev})
	return res, nil
}
