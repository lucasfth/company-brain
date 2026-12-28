// Package server exposes the store as an MCP server over streamable HTTP.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/lucasfth/company-brain/internal/acl"
	"github.com/lucasfth/company-brain/internal/codemode"
	"github.com/lucasfth/company-brain/internal/connector"
	"github.com/lucasfth/company-brain/internal/oidc"
	"github.com/lucasfth/company-brain/internal/store"
	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Version is set at build time.
var Version = "dev"

const instructions = `company-brain is the shared memory of a company plus a personal vault per employee.
Paths: company/... is shared, personal/<you>/... is yours. Search before writing; read before editing and
pass expected_rev to avoid overwriting someone else's change. If you only have propose access, write files a
proposal instead of editing. Nothing is deleted: every write is a new revision and history stays readable.

Skills are ordinary documents, not a separate tool. Shared skills live at skills/<name>.md; reading needs
a grant on skills/ and editing needs write there. Personal skills live at personal/<you>/skills/<name>.md.
Call whoami to learn <you>. Use frontmatter title, description and updated. description is one line:
"Use when <trigger>. <behavior>." Find them with search or list (the argument is folder, not a prefix).
Read a skill before following or editing it. Edit with write and the expected_rev you just read. A new
skill, including when someone says save this as a skill, is write with expected_rev 0: skills/<name>.md
when it is shared, or personal/<you>/skills/<name>.md when it is yours. If you cannot write, propose
instead. Never put secrets or personal data in skills/. The Dreamer never merges, splits or promotes a skill.`

// Handler returns the HTTP handler serving MCP and the OAuth protected-
// resource metadata, guarded by bearer tokens: internal cb_* tokens and
// IdP-issued JWTs (MCP authorization spec, 2025-06-18). issuer/audience
// configure JWT verification; publicURL is the public base URL for the
// resource metadata endpoint (empty hides it; challenges then omit the hint).
func Handler(st *store.Store, logger *slog.Logger, issuer, audience, publicURL string) (http.Handler, error) {
	if logger == nil {
		logger = slog.Default()
	}
	// The verifier is built lazily on the first non-cb_ token so an IdP
	// outage at startup does not break existing bearer-token traffic. A
	// failed init is not cached: the next token retries.
	var (
		ver   *oidc.Verifier
		verMu sync.Mutex
	)
	verify := func(ctx context.Context, tok string, req *http.Request) (*auth.TokenInfo, error) {
		// Internal cb_ tokens take precedence and keep working unchanged.
		if strings.HasPrefix(tok, "cb_") {
			id, err := st.Authenticate(ctx, tok)
			if err != nil {
				if errors.Is(err, store.ErrDenied) {
					return nil, auth.ErrInvalidToken
				}
				return nil, err
			}
			return &auth.TokenInfo{
				UserID:     fmt.Sprintf("%d", id.PrincipalID),
				Expiration: time.Now().Add(time.Hour),
				Extra:      map[string]any{"identity": id},
			}, nil
		}
		// External JWT: verify via cached JWKS, map issuer+subject to principal.
		if issuer == "" {
			return nil, auth.ErrInvalidToken
		}
		v, vErr := func() (*oidc.Verifier, error) {
			verMu.Lock()
			defer verMu.Unlock()
			if ver == nil {
				v, err := oidc.NewVerifier(issuer, audience)
				if err != nil {
					return nil, err
				}
				ver = v
			}
			return ver, nil
		}()
		if vErr != nil {
			logger.Warn("mcp: jwt verifier unavailable", "error", vErr, "method", req.Method, "path", req.URL.Path)
			return nil, auth.ErrInvalidToken
		}
		ext, err := v.Verify(ctx, tok)
		if err != nil {
			logger.Warn("mcp: jwt verification failed", "error", err, "method", req.Method, "path", req.URL.Path)
			return nil, fmt.Errorf("%w: %v", auth.ErrInvalidToken, err)
		}
		id, err := st.LookupExternalPrincipal(ctx, store.ExternalIdentity{Issuer: ext.Issuer, Subject: ext.Subject})
		if err != nil {
			if errors.Is(err, store.ErrDenied) {
				logger.Warn("mcp: jwt principal not linked", "issuer", ext.Issuer, "subject", ext.Subject, "method", req.Method, "path", req.URL.Path)
				return nil, auth.ErrInvalidToken
			}
			return nil, err
		}
		return &auth.TokenInfo{
			UserID:     fmt.Sprintf("%d", id.PrincipalID),
			Expiration: time.Now().Add(time.Hour),
			Extra:      map[string]any{"identity": id, "external_subject": ext.Subject},
		}, nil
	}
	srv := New(st, logger)
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{
		Stateless:    true,
		JSONResponse: true,
		Logger:       logger,
	})
	opts := &auth.RequireBearerTokenOptions{}
	if publicURL != "" {
		opts.ResourceMetadataURL = strings.TrimRight(publicURL, "/") + "/.well-known/oauth-protected-resource"
	}
	mux := http.NewServeMux()
	mux.Handle("/mcp", auth.RequireBearerToken(verify, opts)(h))
	mux.Handle("/.well-known/oauth-protected-resource", resourceMetaHandler(publicURL, issuer))
	return mux, nil
}

// RunStdio serves the MCP server over stdin/stdout. Container catalogs such
// as Glama run a stdio MCP server and bridge it with mcp-proxy; this shares
// the same tools as Handler. It does not require the database at startup, so
// pair it with a lazily opened store (store.OpenLazy): catalogs call
// tools/list, which works while PostgreSQL is unreachable.
func RunStdio(ctx context.Context, st *store.Store, logger *slog.Logger) error {
	if logger == nil {
		logger = slog.Default()
	}
	return New(st, logger).Run(ctx, &mcp.StdioTransport{})
}

func identity(req *mcp.CallToolRequest) (*store.Identity, error) {
	if req.Extra == nil || req.Extra.TokenInfo == nil {
		return nil, store.ErrDenied
	}
	id, ok := req.Extra.TokenInfo.Extra["identity"].(*store.Identity)
	if !ok {
		return nil, store.ErrDenied
	}
	return id, nil
}

// tool adapts a store call into a typed MCP tool that resolves the caller.
func tool[In, Out any](s *mcp.Server, name, desc string, readOnly bool, fn func(context.Context, *store.Identity, In) (Out, error)) {
	t := &mcp.Tool{Name: name, Description: desc, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: readOnly}}
	mcp.AddTool(s, t, func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
		var zero Out
		id, err := identity(req)
		if err != nil {
			return nil, zero, err
		}
		out, err := fn(ctx, id, in)
		if err != nil {
			return nil, zero, publicError(err)
		}
		return nil, out, nil
	})
}

// publicError keeps internal details (SQL, hosts) out of tool results.
func publicError(err error) error {
	for _, e := range []error{store.ErrDenied, store.ErrNotFound, store.ErrConflict, store.ErrInvalid} {
		if errors.Is(err, e) {
			return err
		}
	}
	slog.Error("tool failed", "err", err)
	return errors.New("internal error")
}

type (
	SearchIn struct {
		Query           string `json:"query" jsonschema:"keywords or a phrase; supports \"quoted phrases\", OR and -exclusion"`
		Folder          string `json:"folder,omitempty" jsonschema:"limit to this folder, e.g. company/sales/"`
		Limit           int    `json:"limit,omitempty" jsonschema:"max results, default 10, max 50"`
		IncludeArchived bool   `json:"include_archived,omitempty" jsonschema:"also search documents archived for inactivity"`
		Mode            string `json:"mode,omitempty" jsonschema:"hybrid (default: keywords + meaning), keyword (exact terms, codes, names) or semantic (meaning only)"`
	}
	HitsOut struct {
		Results []store.Hit `json:"results"`
	}
	ReadIn struct {
		Path string `json:"path" jsonschema:"document path, e.g. company/handbook.md"`
		Rev  int    `json:"rev,omitempty" jsonschema:"specific revision"`
		AsOf string `json:"as_of,omitempty" jsonschema:"RFC 3339 time; return the revision valid then"`
	}
	WriteIn struct {
		Path        string `json:"path" jsonschema:"document path ending in a file name, e.g. company/sales/pricing.md"`
		Content     string `json:"content" jsonschema:"full new Markdown content"`
		ExpectedRev *int   `json:"expected_rev,omitempty" jsonschema:"revision you based the edit on; 0 for a new document. Strongly recommended"`
		Reason      string `json:"reason,omitempty" jsonschema:"one line on why"`
	}
	HistoryIn struct {
		Path string `json:"path"`
	}
	HistoryOut struct {
		Revisions []store.HistoryEntry `json:"revisions"`
	}
	ListIn struct {
		Folder          string `json:"folder,omitempty" jsonschema:"folder to list, e.g. company/ ; empty lists everything visible"`
		Limit           int    `json:"limit,omitempty"`
		IncludeArchived bool   `json:"include_archived,omitempty"`
	}
	ProposalsIn struct {
		WithContent bool `json:"with_content,omitempty"`
	}
	ProposalsOut struct {
		Proposals []store.Proposal `json:"proposals"`
	}
	DecideIn struct {
		ID     int64  `json:"id"`
		Accept bool   `json:"accept"`
		Note   string `json:"note,omitempty"`
	}
	WhoAmIOut struct {
		Name     string `json:"name"`
		Admin    bool   `json:"admin"`
		TokenCap string `json:"token_cap"`
		Personal string `json:"personal_vault"`
	}
	EmptyIn struct{}
	GrantIn struct {
		Subject string `json:"subject" jsonschema:"user or group name"`
		Folder  string `json:"folder" jsonschema:"folder ending in /, or empty for everything"`
		Level   string `json:"level" jsonschema:"none, read, propose or write"`
	}
	FolderIn struct {
		Folder      string `json:"folder"`
		Sealed      bool   `json:"sealed" jsonschema:"sealed folders ignore grants from parent folders"`
		Description string `json:"description,omitempty"`
	}
	PrincipalIn struct {
		Kind  string `json:"kind" jsonschema:"user or group"`
		Name  string `json:"name"`
		Admin bool   `json:"admin,omitempty"`
	}
	MemberIn struct {
		Group  string `json:"group"`
		Member string `json:"member"`
	}
	TokenIn struct {
		User     string `json:"user"`
		Label    string `json:"label" jsonschema:"what uses the token, e.g. claude-desktop"`
		MaxLevel string `json:"max_level" jsonschema:"read, propose or write"`
		Days     int    `json:"days,omitempty" jsonschema:"lifetime; default from settings (90)"`
	}
	TokenOut struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	PurgeIn struct {
		Path   string `json:"path"`
		Reason string `json:"reason" jsonschema:"required, e.g. GDPR request reference"`
	}
	PurgeOut struct {
		Path           string `json:"path"`
		VersionsErased int    `json:"versions_erased"`
	}
	PromptIn struct {
		Text string `json:"text" jsonschema:"what the company does, its teams and what knowledge is worth sharing"`
	}
	SettingIn struct {
		Key   string `json:"key"`
		Value int    `json:"value"`
	}
	SyncIn struct {
		Connector string `json:"connector" jsonschema:"connector name, e.g. affine"`
		Prefix    string `json:"prefix,omitempty" jsonschema:"target folder; empty uses the connector default"`
	}
	OK struct {
		OK bool `json:"ok"`
	}
	CodeIn struct {
		Code string `json:"code" jsonschema:"body of an async JavaScript function; return a JSON-serialisable value"`
	}
	ReadCodeIn struct {
		ReadIn
		MaxChars int `json:"max_chars,omitempty"`
	}
)

const readCodeDesc = `Advanced, read-only: run a short JavaScript program to combine many searches and reads in one call and return only what you need. Use await call(op, args) with:
search {query, folder?, limit?, mode?, include_archived?} -> [{path, vault, title, rev, score, snippet}]
read {path, rev?, as_of?, max_chars?} -> {path, title, rev, content, ...}
list {folder?, limit?, include_archived?} -> [{path, title, rev, updated_at}]
history {path} -> [{rev, author, reason, valid_from}]
Same permissions as the normal tools. No network, files or timers; 5 s, 50 calls, 200 kB result. console.log lines are returned.
Example: const hits = await call("search", {query: "pricing", limit: 5}); return Promise.all(hits.map(h => call("read", {path: h.path, max_chars: 400})));`

// codeOps exposes the read-only tools to code mode for one caller.
func codeOps(st *store.Store, id *store.Identity) map[string]codemode.Op {
	decode := func(args map[string]any, v any) error {
		b, _ := json.Marshal(args)
		if err := json.Unmarshal(b, v); err != nil {
			return fmt.Errorf("%w: bad arguments: %v", store.ErrInvalid, err)
		}
		return nil
	}
	pub := func(v any, err error) (any, error) {
		if err != nil {
			return nil, publicError(err)
		}
		return v, nil
	}
	return map[string]codemode.Op{
		"search": func(ctx context.Context, a map[string]any) (any, error) {
			var in SearchIn
			if err := decode(a, &in); err != nil {
				return nil, err
			}
			return pub(st.Search(ctx, id, store.SearchInput{Query: in.Query, Folder: in.Folder, Limit: in.Limit, IncludeArchived: in.IncludeArchived, Mode: in.Mode}))
		},
		"read": func(ctx context.Context, a map[string]any) (any, error) {
			var in ReadCodeIn
			if err := decode(a, &in); err != nil {
				return nil, err
			}
			ri := store.ReadInput{Path: in.Path, Rev: in.Rev}
			if in.AsOf != "" {
				t, err := time.Parse(time.RFC3339, in.AsOf)
				if err != nil {
					return nil, fmt.Errorf("%w: as_of must be RFC 3339", store.ErrInvalid)
				}
				ri.AsOf = &t
			}
			d, err := st.Read(ctx, id, ri)
			if err != nil {
				return nil, publicError(err)
			}
			if r := []rune(d.Content); in.MaxChars > 0 && len(r) > in.MaxChars {
				d.Content = string(r[:in.MaxChars]) + "…"
			}
			return d, nil
		},
		"list": func(ctx context.Context, a map[string]any) (any, error) {
			var in ListIn
			if err := decode(a, &in); err != nil {
				return nil, err
			}
			return pub(st.List(ctx, id, in.Folder, in.Limit, in.IncludeArchived))
		},
		"history": func(ctx context.Context, a map[string]any) (any, error) {
			var in HistoryIn
			if err := decode(a, &in); err != nil {
				return nil, err
			}
			return pub(st.History(ctx, id, in.Path))
		},
	}
}

// New builds the MCP server with all tools.
func New(st *store.Store, logger *slog.Logger) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "company-brain", Version: Version},
		&mcp.ServerOptions{Instructions: instructions, Logger: logger})

	tool(s, "whoami", "Who the token belongs to, whether it is admin, its cap, and its personal folder (personal/<name>/).", true,
		func(ctx context.Context, id *store.Identity, _ EmptyIn) (WhoAmIOut, error) {
			return WhoAmIOut{Name: id.Name, Admin: id.Admin, TokenCap: id.Policy.Cap.String(), Personal: "personal/" + id.Name + "/"}, nil
		})
	tool(s, "search", "Search every document you can read, company and personal. Hybrid by default: matches exact terms and meaning, across languages when semantic search is enabled.", true,
		func(ctx context.Context, id *store.Identity, in SearchIn) (HitsOut, error) {
			h, err := st.Search(ctx, id, store.SearchInput{Query: in.Query, Folder: in.Folder, Limit: in.Limit, IncludeArchived: in.IncludeArchived, Mode: in.Mode})
			return HitsOut{Results: h}, err
		})
	tool(s, "list", "List documents in a folder, most recently changed first. Pass folder (for example skills/ or personal/<you>/skills/); an empty folder lists everything you can see.", true,
		func(ctx context.Context, id *store.Identity, in ListIn) (HitsOut, error) {
			h, err := st.List(ctx, id, in.Folder, in.Limit, in.IncludeArchived)
			return HitsOut{Results: h}, err
		})
	tool(s, "read", "Read a document: current revision, a given rev, or as it was at a point in time.", true,
		func(ctx context.Context, id *store.Identity, in ReadIn) (*store.Doc, error) {
			ri := store.ReadInput{Path: in.Path, Rev: in.Rev}
			if in.AsOf != "" {
				t, err := time.Parse(time.RFC3339, in.AsOf)
				if err != nil {
					return nil, fmt.Errorf("%w: as_of must be RFC 3339", store.ErrInvalid)
				}
				ri.AsOf = &t
			}
			return st.Read(ctx, id, ri)
		})
	tool(s, "history", "List every revision of a document with author and reason.", true,
		func(ctx context.Context, id *store.Identity, in HistoryIn) (HistoryOut, error) {
			h, err := st.History(ctx, id, in.Path)
			return HistoryOut{Revisions: h}, err
		})
	tool(s, "read_code", readCodeDesc, true,
		func(ctx context.Context, id *store.Identity, in CodeIn) (*codemode.Result, error) {
			r, err := codemode.Run(ctx, in.Code, codeOps(st, id), codemode.DefaultLimits)
			st.Audit(ctx, id, "read_code", "", map[string]any{"bytes": len(in.Code), "ok": err == nil})
			if errors.Is(err, codemode.ErrGuest) {
				// The program's own error; safe and useful to show.
				return nil, fmt.Errorf("%w: %v", store.ErrInvalid, err)
			}
			return r, err
		})
	tool(s, "write", "Create or replace a document. Pass expected_rev 0 for a new document and the rev from read when editing. The old revision stays in history. With propose-only access this files a proposal instead.", false,
		func(ctx context.Context, id *store.Identity, in WriteIn) (*store.WriteResult, error) {
			return st.Write(ctx, id, store.WriteInput{Path: in.Path, Content: in.Content, ExpectedRev: in.ExpectedRev, Reason: in.Reason})
		})
	tool(s, "proposals", "Open proposals you can decide, plus your own.", true,
		func(ctx context.Context, id *store.Identity, in ProposalsIn) (ProposalsOut, error) {
			p, err := st.Proposals(ctx, id, in.WithContent)
			return ProposalsOut{Proposals: p}, err
		})
	tool(s, "decide_proposal", "Accept or reject a proposal (needs write access), or withdraw your own.", false,
		func(ctx context.Context, id *store.Identity, in DecideIn) (*store.WriteResult, error) {
			return st.Decide(ctx, id, in.ID, in.Accept, in.Note)
		})

	// Admin tools. They are listed for everyone but refuse non-admins.
	tool(s, "admin_create_principal", "Admin: create a user (with a personal vault) or a group.", false,
		func(ctx context.Context, id *store.Identity, in PrincipalIn) (OK, error) {
			return OK{true}, st.CreatePrincipal(ctx, id, in.Kind, in.Name, in.Admin)
		})
	tool(s, "admin_add_member", "Admin: add a user to a group.", false,
		func(ctx context.Context, id *store.Identity, in MemberIn) (OK, error) {
			return OK{true}, st.AddMember(ctx, id, in.Group, in.Member)
		})
	tool(s, "admin_grant", "Admin: give a user or group read, propose or write on a folder (none removes it). Subfolders inherit unless sealed.", false,
		func(ctx context.Context, id *store.Identity, in GrantIn) (OK, error) {
			lvl, err := acl.ParseLevel(in.Level)
			if err != nil {
				return OK{}, fmt.Errorf("%w: %v", store.ErrInvalid, err)
			}
			return OK{true}, st.SetGrant(ctx, id, in.Subject, in.Folder, lvl)
		})
	tool(s, "admin_folder", "Admin: create or update a folder; sealed folders ignore parent grants.", false,
		func(ctx context.Context, id *store.Identity, in FolderIn) (OK, error) {
			return OK{true}, st.SetFolder(ctx, id, in.Folder, in.Sealed, in.Description)
		})
	tool(s, "admin_create_token", "Admin: issue a bearer token for a user. Shown once.", false,
		func(ctx context.Context, id *store.Identity, in TokenIn) (TokenOut, error) {
			lvl, err := acl.ParseLevel(in.MaxLevel)
			if err != nil {
				return TokenOut{}, fmt.Errorf("%w: %v", store.ErrInvalid, err)
			}
			tok, exp, err := st.CreateToken(ctx, id, in.User, in.Label, lvl, time.Duration(in.Days)*24*time.Hour)
			return TokenOut{Token: tok, ExpiresAt: exp}, err
		})
	tool(s, "admin_setting", "Admin: set archive_after_days (30), audit_retention_days (365), audit_retention_bytes (0 = no cap), token_default_days (90), dream_enabled (1), dream_hour (2, UTC) or dream_promote (0 off, 1 propose for review, 2 write directly; default 1)", false,
		func(ctx context.Context, id *store.Identity, in SettingIn) (OK, error) {
			return OK{true}, st.SetSetting(ctx, id, in.Key, in.Value)
		})
	tool(s, "admin_company_prompt", "Admin: describe the company so the nightly Dreamer can tell which personal notes are worth sharing.", false,
		func(ctx context.Context, id *store.Identity, in PromptIn) (OK, error) {
			return OK{true}, st.SetCompanyPrompt(ctx, id, in.Text)
		})
	tool(s, "admin_dream_now", "Admin: run the Dreamer now (dedupe, split, promote, report) instead of waiting for the night.", false,
		func(ctx context.Context, id *store.Identity, _ EmptyIn) (*store.DreamReport, error) {
			return st.DreamNow(ctx, id)
		})
	tool(s, "admin_sync", "Admin: run a connector now (connector=affine) and report what it synced.", false,
		func(ctx context.Context, id *store.Identity, in SyncIn) (*connector.Result, error) {
			if err := store.RequireAdmin(id); err != nil {
				return nil, err
			}
			c, err := connector.New(in.Connector)
			if err != nil {
				return nil, fmt.Errorf("%w: %v", store.ErrInvalid, err)
			}
			prefix := in.Prefix
			if prefix == "" {
				prefix = c.DefaultPrefix()
			}
			if prefix != "" {
				if prefix, err = acl.CleanFolderPath(prefix); err != nil {
					return nil, fmt.Errorf("%w: %v", store.ErrInvalid, err)
				}
			}
			out, err := c.Sync(ctx, st, id.TenantID, prefix)
			if err != nil {
				return nil, err
			}
			if err := st.RecordConnectorSync(ctx, id, c.Name(), time.Now().UTC(),
				map[string]any{"created": len(out.Created), "updated": len(out.Updated), "unchanged": len(out.Unchanged),
					"removed_at_source": len(out.Removed), "skipped": len(out.Skipped)}); err != nil {
				return nil, err
			}
			return &out, nil
		})
	tool(s, "admin_purge", "Admin: permanently erase every revision of a document (GDPR). Leaves a logged tombstone.", false,
		func(ctx context.Context, id *store.Identity, in PurgeIn) (PurgeOut, error) {
			n, err := st.Purge(ctx, id, in.Path, in.Reason)
			return PurgeOut{Path: in.Path, VersionsErased: n}, err
		})
	return s
}
