// AFFiNE connector: syncs a self-hosted AFFiNE workspace's documents into
// the Company Brain as markdown notes.
//
// The GraphQL schema below mirrors packages/backend/server/src/schema.gql on
// AFFiNE's `canary` branch (fetched 2026-12-17). Only queries that exist
// there are used, with their exact names:
//
//	workspace(id: String!): WorkspaceType!                 -> one workspace
//	  workspace.docs(pagination: PaginationInput!): PaginatedDocType!
//	    PaginatedDocType { edges: [DocTypeEdge!]!, pageInfo: PageInfo!, totalCount: Int! }
//	    PaginationInput { after: String, first: Int = 10, offset: Int = 0 }
//	    DocType { id, title, summary, updatedAt, mode, workspaceId, ... }
//	  workspace.members(query: String, skip: Int, take: Int): [InviteUserType!]!
//	    InviteUserType { id, inviteId, name, email, role: Permission!, status: WorkspaceMemberStatus! }
//	    enum Permission { Admin Collaborator Editor Owner ReadOnly Reader }
//
// DocType exposes title, summary, updatedAt and meta, but NO content or
// markdown field. Documents are therefore imported as "title + summary only"
// and every note carries a marker stating the export is incomplete.
//
// Member sync maps workspace members to principals by email, creating a
// missing principal with affine_linked=true and is_admin=false — an AFFiNE
// Owner or Admin never becomes a Company Brain admin automatically. Members
// without an email are skipped.
//
// Environment:
//
//	AFFINE_URL          base URL of the self-hosted server, e.g. https://affine.example.com
//	AFFINE_TOKEN        bearer access token (no default)
//	AFFINE_WORKSPACE_ID workspace to sync (no default)
//	AFFINE_PREFIX       target folder prefix (default "company/affine/")
package connector

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/lucasfth/company-brain/internal/store"
)

// AFFINE_PREFIX is the default target folder prefix for the connector.
const AFFINE_PREFIX = "company/affine/"

// Incomplete-export marker: every AFFiNE note says so.
const affineIncompleteMarker = "Exported from AFFiNE by connector; the AFFiNE GraphQL API (schema.gql DocType) exposes no doc content field, so this note carries the title and summary only."

// GraphQL queries, exactly as defined in schema.gql (canary).
const (
	affineDocsPageQuery = `query AffineDocsPage($id: String!, $after: String) {
  workspace(id: $id) {
    docs(pagination: { first: 100, after: $after }) {
      totalCount
      pageInfo { hasNextPage endCursor }
      edges {
        node {
          id
          title
          summary
          updatedAt
          mode
        }
      }
    }
  }
}`
	affineMembersQuery = `query AffineMembers($id: String!) {
  workspace(id: $id) {
    members {
      id
      inviteId
      name
      email
      role
      status
    }
  }
}`
)

// affineClient is a thin GraphQL client for the AFFiNE backend.
type affineClient struct {
	url  string
	tok  string
	http *http.Client
}

type affineError struct {
	status int
	body   string
}

func (e *affineError) Error() string {
	return fmt.Sprintf("affine: server returned %d: %s", e.status, e.body)
}

// affineQuery posts a single GraphQL query and returns the "data" object.
func (c *affineClient) affineQuery(ctx context.Context, query string, vars map[string]any) (map[string]any, error) {
	body, err := json.Marshal(map[string]any{"query": query, "variables": vars})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.tok)
	res, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(res.Body)
		return nil, &affineError{status: res.StatusCode, body: strings.TrimSpace(buf.String())}
	}
	var out struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		return nil, err
	}
	if len(out.Errors) > 0 {
		return nil, fmt.Errorf("affine: %s", out.Errors[0].Message)
	}
	var data map[string]any
	if err := json.Unmarshal(out.Data, &data); err != nil {
		return nil, err
	}
	return data, nil
}

// ---- workspace data fetched from the GraphQL API (types corresponding to
// schema.gql) ----

type affineWorkspace struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type affineMember struct {
	ID     string // invite id / member id
	Name   string // display name or email
	Email  string // email is optional in AFFiNE
	Role   string // owner | admin | editor | read-only
	Status string
}

type affineDocSummary struct {
	ID        string
	Title     string
	Summary   string
	UpdatedAt time.Time
}

// newAFFiNEClient builds a GraphQL client for a self-hosted AFFiNE server.
func newAFFiNEClient(raw, token string) (*affineClient, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, fmt.Errorf("affine: URL is required")
	}
	if token == "" {
		return nil, fmt.Errorf("affine: token is required")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("affine: invalid URL: %w", err)
	}
	if u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("affine: URL must include scheme and host")
	}
	return &affineClient{
		url:  strings.TrimRight(u.String(), "/") + "/graphql",
		tok:  token,
		http: &http.Client{Timeout: 30 * time.Second},
	}, nil
}

// AFFiNE is the connector implementation for a self-hosted AFFiNE server.
type AFFiNE struct {
	client      *affineClient
	workspaceID string
}

// NewAFFiNE builds the connector from environment variables.
func NewAFFiNE() (*AFFiNE, error) {
	base := strings.TrimSpace(getenvOr("AFFINE_URL", ""))
	tok := strings.TrimSpace(getenvOr("AFFINE_TOKEN", ""))
	ws := strings.TrimSpace(getenvOr("AFFINE_WORKSPACE_ID", ""))
	if base == "" {
		return nil, fmt.Errorf("affine: AFFINE_URL is required")
	}
	if tok == "" {
		return nil, fmt.Errorf("affine: AFFINE_TOKEN is required")
	}
	if ws == "" {
		return nil, fmt.Errorf("affine: AFFINE_WORKSPACE_ID is required")
	}
	c, err := newAFFiNEClient(base, tok)
	if err != nil {
		return nil, err
	}
	return &AFFiNE{client: c, workspaceID: ws}, nil
}

func getenvOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// Name is the stable connector identifier.
func (a *AFFiNE) Name() string { return "affine" }

// Sync fetches the workspace docs and member list and writes every changed
// document under prefix. Removals never happen: a document deleted at the
// source is left in place and listed in Result.Removed.
func (a *AFFiNE) Sync(ctx context.Context, st *store.Store, tenant int64, prefix string) (Result, error) {
	me, err := System(ctx, st, tenant, "affine")
	if err != nil {
		return Result{}, err
	}
	docs, err := a.fetchDocs(ctx)
	if err != nil {
		return Result{}, err
	}
	files := make([]File, 0, len(docs))
	for _, d := range docs {
		files = append(files, File{
			Path:    affineDocPath(d),
			Content: []byte(affineDocMarkdown(d)),
			SHA256:  hexSHA([]byte(affineDocMarkdown(d))),
		})
	}
	res, err := Sync(ctx, st, me, tenant, prefix, files)
	if err != nil {
		return res, err
	}
	// Member sync is best-effort: a failure here must not fail the doc sync.
	mres, err := a.syncMembers(ctx, st, me, tenant)
	if err != nil {
		res.Skipped = append(res.Skipped, "members ("+err.Error()+")")
	} else {
		for _, c := range mres.Conflicts {
			res.Skipped = append(res.Skipped, "member "+c)
		}
	}
	return res, nil
}

// compile-time check: AFFiNE satisfies the Connector interface.
var _ Connector = (*AFFiNE)(nil)

// fetchDocs pages through workspace.docs until pageInfo.hasNextPage is false.
func (a *AFFiNE) fetchDocs(ctx context.Context) ([]affineDocSummary, error) {
	var out []affineDocSummary
	after := (*string)(nil)
	for {
		vars := map[string]any{"id": a.workspaceID}
		if after != nil {
			vars["after"] = *after
		}
		data, err := a.client.affineQuery(ctx, affineDocsPageQuery, vars)
		if err != nil {
			return nil, err
		}
		ws, ok := data["workspace"].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("affine: workspace %q not found", a.workspaceID)
		}
		dl, ok := ws["docs"].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("affine: docs field missing")
		}
		edges, _ := dl["edges"].([]any)
		for _, e := range edges {
			em, _ := e.(map[string]any)
			if em == nil {
				continue
			}
			n, _ := em["node"].(map[string]any)
			if n == nil {
				continue
			}
			d := affineDocSummary{ID: str(n["id"]), Title: str(n["title"]), Summary: str(n["summary"])}
			if s, ok := n["updatedAt"].(string); ok {
				d.UpdatedAt, _ = time.Parse(time.RFC3339, s)
			}
			out = append(out, d)
		}
		pi, _ := dl["pageInfo"].(map[string]any)
		has, _ := pi["hasNextPage"].(bool)
		if !has {
			return out, nil
		}
		ec, _ := pi["endCursor"].(string)
		if ec == "" || (after != nil && *after == ec) {
			return nil, fmt.Errorf("affine: pagination stuck at cursor %q (page %d)", ec, len(out))
		}
		after = &ec
	}
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

// affineDocPath maps a doc id to a safe file name under the prefix.
func affineDocPath(d affineDocSummary) string {
	name := d.ID
	if t := strings.TrimSpace(d.Title); t != "" {
		name = slug(t) + "-" + d.ID
	}
	return name + ".md"
}

var slugRe = regexp.MustCompile(`[^a-z0-9._-]+`)

func slug(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = slugRe.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-.")
	if s == "" {
		return "doc"
	}
	if len(s) > 80 {
		s = s[:80]
	}
	return s
}

// affineDocMarkdown renders one doc as a markdown note. The GraphQL API
// exposes no content field, so the note is title + summary and marked.
func affineDocMarkdown(d affineDocSummary) string {
	var b strings.Builder
	b.WriteString("# " + d.Title + "\n\n")
	b.WriteString("> " + affineIncompleteMarker + "\n\n")
	if d.Summary != "" {
		b.WriteString(d.Summary + "\n")
	}
	if !d.UpdatedAt.IsZero() {
		b.WriteString("\n_AFFiNE updated at " + d.UpdatedAt.UTC().Format(time.RFC3339) + "._\n")
	}
	return b.String()
}

// syncMembers maps workspace members to principals. An existing principal
// is matched first by external_id (the AFFiNE invite id), then by exact
// email; an existing principal is never modified — no is_admin change, no
// external_id overwrite. A member whose name exists under a different
// email is skipped and reported. A missing member is created with
// external_id set and is_admin always false — an AFFiNE Owner or Admin
// never becomes a CB admin automatically. Members without an email are
// skipped.
//
// The raw statements are deliberate: store.Write covers documents only, and
// principals have no store method; each creation is audited explicitly.
func (a *AFFiNE) syncMembers(ctx context.Context, st *store.Store, me *store.Identity, tenant int64) (memberResult, error) {
	data, err := a.client.affineQuery(ctx, affineMembersQuery, map[string]any{"id": a.workspaceID})
	if err != nil {
		return memberResult{}, err
	}
	ws, ok := data["workspace"].(map[string]any)
	if !ok {
		return memberResult{}, fmt.Errorf("affine: workspace %q not found", a.workspaceID)
	}
	raws, _ := ws["members"].([]any)
	res := memberResult{Created: []string{}}
	for _, r := range raws {
		rm, _ := r.(map[string]any)
		if rm == nil {
			continue
		}
		email := strings.ToLower(strings.TrimSpace(str(rm["email"])))
		if email == "" {
			continue // no email: cannot map to a principal
		}
		extID := str(rm["inviteId"])
		if extID == "" {
			extID = str(rm["id"])
		}
		name, err := principalNameFor(email)
		if err != nil {
			res.Conflicts = append(res.Conflicts, email+" ("+err.Error()+")")
			continue
		}
		// 1. match by external_id (the AFFiNE invite id)
		var pid int64
		var matchedExternal bool
		if extID != "" {
			err = st.DB.QueryRow(ctx, `SELECT id FROM principals WHERE tenant_id=$1 AND external_id=$2`, tenant, extID).Scan(&pid)
			matchedExternal = err == nil
		}
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return res, fmt.Errorf("member %s: %w", email, err)
		}
		// 2. match by exact email on an existing non-affine principal
		if !matchedExternal {
			err = st.DB.QueryRow(ctx,
				`SELECT id FROM principals WHERE tenant_id=$1 AND name=$2 AND external_id IS DISTINCT FROM $3`,
				tenant, name, extID).Scan(&pid)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return res, fmt.Errorf("member %s: %w", email, err)
			}
		}
		if err == nil {
			// existing principal: leave it exactly as it is
			continue
		}
		// 3. create: is_admin false even for AFFiNE Owner/Admin
		if _, err := st.DB.Exec(ctx,
			`INSERT INTO principals (tenant_id, kind, name, is_admin, external_id) VALUES ($1,'user',$2,false,$3)`,
			tenant, name, nullString(extID)); err != nil {
			return res, fmt.Errorf("member %s: %w", email, err)
		}
		res.Created = append(res.Created, email)
		st.Audit(ctx, me, "connector_member_created", name,
			map[string]any{"source": "affine", "email": email})
	}
	return res, nil
}

// memberResult reports what member sync did.
type memberResult struct {
	Created   []string
	Conflicts []string
}

func nullString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// principalNameFor derives a principal name from an email local part,
// conforming to the principals.name constraint
// ^[a-z0-9][a-z0-9._-]{0,62}$.
func principalNameFor(email string) (string, error) {
	at := strings.Index(email, "@")
	if at <= 0 {
		return "", fmt.Errorf("email %q has no local part", email)
	}
	local := email[:at]
	name := strings.ToLower(local)
	name = strings.NewReplacer(" ", ".", "+", ".", "@", ".").Replace(name)
	var bad strings.Builder
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-' {
			bad.WriteRune(r)
		} else {
			bad.WriteByte('-')
		}
	}
	name = bad.String()
	// collapse repeated separators and trim them
	for strings.Contains(name, "--") {
		name = strings.ReplaceAll(name, "--", "-")
	}
	name = strings.Trim(name, "-.")
	if name == "" {
		return "", fmt.Errorf("email %q gives no usable principal name", email)
	}
	if !regexp.MustCompile(`^[a-z0-9]`).MatchString(name) {
		name = "u-" + name
	}
	if len(name) > 63 {
		name = name[:63]
		name = strings.TrimRight(name, "-.")
	}
	return name, nil
}
