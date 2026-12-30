package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// Read models for the admin web UI. Mutations go through the same audited
// store functions as the MCP tools; nothing here writes.

// OverviewData is everything the dashboard shows.
type OverviewData struct {
	Users, Groups int
	Folders, Docs int
	OpenProposals int
	LastDreamDay  string
	LastDreamPath string
	Recent        []AuditEvent
}

// AuditEvent is one row of the audit log.
type AuditEvent struct {
	ID     int64
	At     time.Time
	Who    string
	Action string
	Path   string
}

// Overview counts and recent activity for the tenant.
func (s *Store) Overview(ctx context.Context, id *Identity) (OverviewData, error) {
	var d OverviewData
	var err error
	if d.Users, err = s.countWhere(ctx, id.TenantID, "principals", "kind='user'"); err != nil {
		return d, err
	}
	if d.Groups, err = s.countWhere(ctx, id.TenantID, "principals", "kind='group'"); err != nil {
		return d, err
	}
	if d.Folders, err = s.countWhere(ctx, id.TenantID, "folders", "true"); err != nil {
		return d, err
	}
	if d.Docs, err = s.countWhere(ctx, id.TenantID, "documents", "purged_at IS NULL AND archived_at IS NULL"); err != nil {
		return d, err
	}
	if err = s.DB.QueryRow(ctx, `SELECT count(*) FROM proposals WHERE tenant_id=$1 AND status='open'`, id.TenantID).Scan(&d.OpenProposals); err != nil {
		return d, err
	}
	// Latest Dreamer report: the newest dream_report audit row.
	err = s.DB.QueryRow(ctx, `SELECT to_char(at,'YYYY-MM-DD'), path FROM audit
		WHERE tenant_id=$1 AND action='dream_report' ORDER BY id DESC LIMIT 1`, id.TenantID).
		Scan(&d.LastDreamDay, &d.LastDreamPath)
	if err != nil && err != pgx.ErrNoRows {
		return d, err
	}
	rows, err := s.DB.Query(ctx, `SELECT a.id, a.at, coalesce(p.name,'system'), a.action, a.path
		FROM audit a LEFT JOIN principals p ON p.id=a.principal_id
		WHERE a.tenant_id=$1 ORDER BY a.id DESC LIMIT 15`, id.TenantID)
	if err != nil {
		return d, err
	}
	d.Recent, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (AuditEvent, error) {
		var e AuditEvent
		return e, r.Scan(&e.ID, &e.At, &e.Who, &e.Action, &e.Path)
	})
	return d, err
}

func (s *Store) countWhere(ctx context.Context, tenant int64, table, where string) (int, error) {
	var n int
	err := s.DB.QueryRow(ctx, `SELECT count(*) FROM `+table+` WHERE tenant_id=$1 AND `+where, tenant).Scan(&n)
	return n, err
}

// User is one principal row with the groups it belongs to.
type User struct {
	Name     string
	Kind     string
	Admin    bool
	InGroups []string
	// Logins lists the external identities linked to this user.
	Logins []IdentityRow
}

// Group is one group with its members.
type Group struct {
	Name    string
	Members []string
}

// membershipRow is one row of the group-membership join.
type membershipRow struct {
	group  string
	member string
}

// UsersAndGroups lists every user and group of the tenant with memberships.
func (s *Store) UsersAndGroups(ctx context.Context, id *Identity) ([]User, []Group, error) {
	rows, err := s.DB.Query(ctx, `SELECT name, kind, is_admin FROM principals WHERE tenant_id=$1 ORDER BY kind, name`, id.TenantID)
	if err != nil {
		return nil, nil, err
	}
	users, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (User, error) {
		var u User
		return u, r.Scan(&u.Name, &u.Kind, &u.Admin)
	})
	if err != nil {
		return nil, nil, err
	}
	grows, err := s.DB.Query(ctx, `SELECT g.name, m.name FROM principals g
		JOIN memberships mem ON mem.group_id=g.id JOIN principals m ON m.id=mem.member_id
		WHERE g.tenant_id=$1 AND g.kind='group' ORDER BY g.name, m.name`, id.TenantID)
	if err != nil {
		return nil, nil, err
	}
	members, err := pgx.CollectRows(grows, func(r pgx.CollectableRow) (membershipRow, error) {
		var m membershipRow
		return m, r.Scan(&m.group, &m.member)
	})
	if err != nil {
		return nil, nil, err
	}
	var groups []Group
	idx := map[string]int{}
	for _, m := range members {
		i, ok := idx[m.group]
		if !ok {
			groups = append(groups, Group{Name: m.group})
			i = len(groups) - 1
			idx[m.group] = i
		}
		groups[i].Members = append(groups[i].Members, m.member)
		for j := range users {
			if users[j].Name == m.member {
				users[j].InGroups = append(users[j].InGroups, m.group)
			}
		}
	}
	// Attach the linked external identities to their users.
	idrows, err := s.ExternalIdentities(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	byPrincipal := map[int64][]IdentityRow{}
	for _, row := range idrows {
		byPrincipal[row.PrincipalID] = append(byPrincipal[row.PrincipalID], row)
	}
	for i := range users {
		// UsersAndGroups does not select ids; re-resolve by name is cheap and
		// names are unique per tenant.
		var pid int64
		if err := s.DB.QueryRow(ctx, `SELECT id FROM principals WHERE tenant_id=$1 AND name=$2`, id.TenantID, users[i].Name).Scan(&pid); err != nil {
			return nil, nil, err
		}
		if logins, ok := byPrincipal[pid]; ok {
			users[i].Logins = logins
		}
	}
	return users, groups, nil
}

// Folder is one folder row.
type Folder struct {
	Path        string
	Sealed      bool
	Description string
}

// GrantRow is one stored grant; Prefix names the folder it applies to.
type GrantRow struct {
	Prefix  string
	Subject string
	Level   int16
}

// FoldersAndGrants lists every folder and every stored grant.
func (s *Store) FoldersAndGrants(ctx context.Context, id *Identity) ([]Folder, []GrantRow, error) {
	rows, err := s.DB.Query(ctx, `SELECT path, sealed, coalesce(description,'') FROM folders WHERE tenant_id=$1 ORDER BY path`, id.TenantID)
	if err != nil {
		return nil, nil, err
	}
	folders, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Folder, error) {
		var f Folder
		return f, r.Scan(&f.Path, &f.Sealed, &f.Description)
	})
	if err != nil {
		return nil, nil, err
	}
	grows, err := s.DB.Query(ctx, `SELECT g.prefix, p.name, g.level FROM grants g JOIN principals p ON p.id=g.subject_id
		WHERE p.tenant_id=$1 ORDER BY g.prefix, p.name`, id.TenantID)
	if err != nil {
		return nil, nil, err
	}
	grants, err := pgx.CollectRows(grows, func(r pgx.CollectableRow) (GrantRow, error) {
		var gr GrantRow
		return gr, r.Scan(&gr.Prefix, &gr.Subject, &gr.Level)
	})
	return folders, grants, err
}

// RemoveMember takes a user out of a group; audited like AddMember.
func (s *Store) RemoveMember(ctx context.Context, id *Identity, group, member string) error {
	if err := requireAdmin(id); err != nil {
		return err
	}
	gid, err := s.principalID(ctx, id.TenantID, group)
	if err != nil {
		return err
	}
	mid, err := s.principalID(ctx, id.TenantID, member)
	if err != nil {
		return err
	}
	if _, err := s.DB.Exec(ctx, `DELETE FROM memberships WHERE group_id=$1 AND member_id=$2`, gid, mid); err != nil {
		return err
	}
	s.Audit(ctx, id, "admin_remove_member", "", map[string]any{"group": group, "member": member})
	return nil
}
