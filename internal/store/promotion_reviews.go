package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/lucasfth/company-brain/internal/acl"
)

// Serialize promotion transitions with purge before taking either document or
// review row locks. A purge cannot miss a concurrently queued draft.
func lockPromotionChanges(ctx context.Context, tx pgx.Tx, tenant int64) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1,$2)`, int32(0x43425052), int32(tenant))
	return err
}

func (s *Store) queuePromotion(ctx context.Context, me *Identity, sourceID int64, sourceRev int, sourcePath, destination, draft string) error {
	owner, ok := acl.PersonalOwner(sourcePath)
	if !ok {
		return ErrInvalid
	}
	return pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		if err := lockPromotionChanges(ctx, tx, me.TenantID); err != nil {
			return err
		}
		var rev int
		err := tx.QueryRow(ctx, `SELECT current_rev FROM documents WHERE id=$1 AND tenant_id=$2 AND path=$3 AND purged_at IS NULL FOR UPDATE`, sourceID, me.TenantID, sourcePath).Scan(&rev)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrConflict
		}
		if err != nil {
			return err
		}
		if rev != sourceRev {
			return ErrConflict
		}
		tag, err := tx.Exec(ctx, `INSERT INTO dream_judgements (doc_id,rev,promote,target) VALUES ($1,$2,true,$3) ON CONFLICT DO NOTHING`, sourceID, sourceRev, destination)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrConflict
		}
		tag, err = tx.Exec(ctx, `INSERT INTO promotion_reviews (tenant_id,source_id,source_path,source_rev,owner_id,proposer_id,destination,draft)
    SELECT $1,$2,$3,$4,id,$5,$6,$7 FROM principals WHERE tenant_id=$1 AND name=$8 AND kind='user' AND disabled_at IS NULL AND NOT is_system`, me.TenantID, sourceID, sourcePath, sourceRev, me.PrincipalID, destination, draft, owner)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrConflict
		}
		return nil
	})
}

const promotionOwnerStage = "source_review"
const promotionDestinationStage = "destination_review"

type promotionReview struct {
	ID, SourceID, OwnerID, ProposerID     int64
	SourcePath, Destination, Draft, State string
	SourceRev                             int
	CreatedAt                             time.Time
}

const promotionFields = `p.id,p.source_id,p.owner_id,p.proposer_id,p.source_path,p.destination,p.draft,p.state,p.source_rev,p.created_at`

func scanPromotion(r pgx.Row) (p promotionReview, err error) {
	err = r.Scan(&p.ID, &p.SourceID, &p.OwnerID, &p.ProposerID, &p.SourcePath, &p.Destination, &p.Draft, &p.State, &p.SourceRev, &p.CreatedAt)
	return
}

func (p promotionReview) view(id *Identity, withContent bool) (Proposal, bool) {
	if id.TokenID != 0 {
		return Proposal{}, false
	}
	v := Proposal{ID: p.ID, Path: p.Destination, Vault: id.Vault(p.Destination), Status: "open", CreatedAt: p.CreatedAt, Proposer: "Dreamer"}
	switch {
	case id.PrincipalID == p.OwnerID && id.Policy.LevelFor(p.SourcePath) >= acl.Read && (p.State == "private" || p.State == "released"):
		v.Stage, v.CanRelease, v.CanWithdraw = promotionOwnerStage, p.State == "private", true
		v.SourcePath = p.SourcePath
	case id.PrincipalID != p.OwnerID && p.State == "released" && id.Policy.LevelFor(p.Destination) >= acl.Write:
		v.Stage, v.CanDecide = promotionDestinationStage, true
	default:
		return Proposal{}, false
	}
	if withContent {
		v.Content = p.Draft
	}
	return v, true
}

// countOpenReviews is for tenant-wide admin reports, not a caller's proposal list.
func (s *Store) countOpenReviews(ctx context.Context, tenant int64) (n int, err error) {
	err = s.DB.QueryRow(ctx, `SELECT
  (SELECT count(*) FROM proposals WHERE tenant_id=$1 AND status='open') +
  (SELECT count(*) FROM promotion_reviews p JOIN documents d ON d.id=p.source_id AND d.tenant_id=p.tenant_id
   WHERE p.tenant_id=$1 AND p.state IN ('private','released') AND d.current_rev=p.source_rev AND d.path=p.source_path AND d.purged_at IS NULL)`, tenant).Scan(&n)
	return
}

func (s *Store) promotionProposals(ctx context.Context, id *Identity, withContent bool) ([]Proposal, error) {
	if id.TokenID != 0 {
		return nil, nil
	}
	rows, err := s.DB.Query(ctx, `SELECT `+promotionFields+` FROM promotion_reviews p
 JOIN documents d ON d.id=p.source_id AND d.tenant_id=p.tenant_id AND d.current_rev=p.source_rev AND d.path=p.source_path AND d.purged_at IS NULL
 WHERE p.tenant_id=$1 AND ((p.state='private' AND p.owner_id=$2) OR p.state='released') ORDER BY p.created_at,p.id`, id.TenantID, id.PrincipalID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Proposal{}
	for rows.Next() {
		p, err := scanPromotion(rows)
		if err != nil {
			return nil, err
		}
		if v, ok := p.view(id, withContent); ok {
			out = append(out, v)
		}
		if len(out) == 500 {
			break
		}
	}
	return out, rows.Err()
}

func (s *Store) promotionView(ctx context.Context, id *Identity, pid int64) (ProposalView, bool, error) {
	p, err := scanPromotion(s.DB.QueryRow(ctx, `SELECT `+promotionFields+` FROM promotion_reviews p WHERE p.tenant_id=$1 AND p.id=$2`, id.TenantID, pid))
	if errors.Is(err, pgx.ErrNoRows) {
		return ProposalView{}, false, nil
	}
	if err != nil {
		return ProposalView{}, true, err
	}
	v, ok := p.view(id, true)
	if !ok {
		return ProposalView{}, true, ErrNotFound
	}
	var valid bool
	err = s.DB.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM documents WHERE id=$1 AND tenant_id=$2 AND path=$3 AND current_rev=$4 AND purged_at IS NULL)`, p.SourceID, id.TenantID, p.SourcePath, p.SourceRev).Scan(&valid)
	if err != nil {
		return ProposalView{}, true, err
	}
	if !valid {
		return ProposalView{}, true, ErrConflict
	}
	return ProposalView{Proposal: v}, true, nil
}

// ReleasePromotion records the owner's explicit review. It does not publish.
func (s *Store) ReleasePromotion(ctx context.Context, id *Identity, pid int64) (*WriteResult, error) {
	r, handled, err := s.decidePromotion(ctx, id, pid, "release")
	if err != nil {
		return nil, err
	}
	if !handled {
		return nil, ErrNotFound
	}
	return r, err
}

func (s *Store) decidePromotion(ctx context.Context, id *Identity, pid int64, action string) (res *WriteResult, handled bool, err error) {
	err = pgx.BeginTxFunc(ctx, s.DB, pgx.TxOptions{IsoLevel: pgx.Serializable}, func(tx pgx.Tx) error {
		if err := lockPromotionChanges(ctx, tx, id.TenantID); err != nil {
			return err
		}
		p, err := scanPromotion(tx.QueryRow(ctx, `SELECT `+promotionFields+` FROM promotion_reviews p WHERE p.tenant_id=$1 AND p.id=$2 FOR UPDATE`, id.TenantID, pid))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		handled = true
		// Re-evaluate the mutable ACL within the decision transaction, retaining the caller's cap.
		current := *id
		err = tx.QueryRow(ctx, `SELECT name,is_admin FROM principals WHERE id=$1 AND tenant_id=$2 AND disabled_at IS NULL AND NOT is_system FOR SHARE`, id.PrincipalID, id.TenantID).Scan(&current.Name, &current.Admin)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if err := loadPolicy(ctx, tx, &current, id.Policy.Cap); err != nil {
			return err
		}
		v, ok := p.view(&current, false)
		if !ok {
			return ErrNotFound
		}
		next := ""
		switch {
		case action == "release" && v.CanRelease:
			next = "released"
		case action == "accept" && v.CanDecide:
			next = "accepted"
		case action == "reject" && v.CanDecide:
			next = "rejected"
		case action == "reject" && v.CanWithdraw:
			next = "withdrawn"
		default:
			return ErrDenied
		}
		res = &WriteResult{Status: next, Path: p.Destination, ProposalID: p.ID}
		if next == "released" || next == "accepted" {
			// Lock the live source until commit: a concurrent edit or purge cannot slip past approval.
			var revision int
			err = tx.QueryRow(ctx, `SELECT current_rev FROM documents WHERE id=$1 AND tenant_id=$2 AND path=$3 AND purged_at IS NULL FOR UPDATE`, p.SourceID, id.TenantID, p.SourcePath).Scan(&revision)
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrConflict
			}
			if err != nil {
				return err
			}
			if revision != p.SourceRev {
				return ErrConflict
			}
		}
		if next == "accepted" {
			base := 0 // Never turn this review into an overwrite.
			author := &Identity{TenantID: id.TenantID, PrincipalID: p.ProposerID}
			res.Rev, err = writeVersion(ctx, tx, author, p.Destination, p.Draft, &base, "approved shared draft", id.PrincipalID)
			if err != nil {
				return err
			}
		}
		_, err = tx.Exec(ctx, `UPDATE promotion_reviews SET state=$2 WHERE id=$1`, p.ID, next)
		return err
	})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && (pgErr.Code == "40001" || pgErr.Code == "23505") {
			err = ErrConflict
		}
		return nil, handled, err
	}
	if handled {
		s.Audit(ctx, id, "promotion_"+res.Status, res.Path, map[string]any{"proposal_id": pid})
	}
	return
}
