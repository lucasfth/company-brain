// Package webapi serves the /api/web/ JSON contract for the browser SPA:
// session-cookie auth, CSRF on every POST, and permission-checked store
// access only. The SPA itself is embedded from dist/ and served at /app/.
package webapi

import (
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"path"
	"strconv"
	"strings"

	"github.com/lucasfth/company-brain/internal/store"
)

// dist holds the built SPA. Only .gitkeep is tracked, so a fresh clone
// compiles; build web/ to fill it.
//
//go:embed all:dist
var distFS embed.FS

// API serves the web API. Paths on the mux are relative to /api/web;
// main.go mounts it under that prefix.
type API struct {
	st  *store.Store
	log *slog.Logger
}

// New returns an API bound to a store.
func New(st *store.Store, log *slog.Logger) *API {
	if log == nil {
		log = slog.Default()
	}
	return &API{st: st, log: log}
}

// Handler returns the mux for the /api/web/ endpoints.
func (a *API) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /me", a.me)
	mux.HandleFunc("GET /pages", a.pages)
	mux.HandleFunc("GET /page", a.page)
	mux.HandleFunc("POST /page", a.writePage)
	mux.HandleFunc("GET /history", a.history)
	mux.HandleFunc("GET /search", a.search)
	mux.HandleFunc("GET /graph", a.graph)
	mux.HandleFunc("GET /activity", a.activity)
	mux.HandleFunc("GET /proposals", a.proposals)
	mux.HandleFunc("POST /proposals/decide", a.decide)
	return mux
}

// SPA returns a handler serving the embedded SPA. Mount it at /app with
// StripPrefix("/app", ...) or mount the whole thing directly; paths inside
// are relative to the mount point, with an index.html fallback for
// client-side routes.
func (a *API) SPA() http.Handler {
	sub, err := fs.Sub(distFS, "dist")
	if err != nil {
		panic(err)
	}
	return spaHandler{sub}
}

// spaHandler serves embedded files; the root serves index.html and unknown
// paths fall back to it so the SPA router can act.
type spaHandler struct{ sub fs.FS }

func (s spaHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/")
	if name == "" {
		http.ServeFileFS(w, r, s.sub, "index.html")
		return
	}
	if f, err := fs.Stat(s.sub, name); err == nil && !f.IsDir() {
		http.ServeFileFS(w, r, s.sub, name)
		return
	}
	http.ServeFileFS(w, r, s.sub, "index.html")
}

// identity resolves the cb_session cookie to the caller's Identity. A
// missing or unknown cookie is ErrInvalidSession so the handler answers 401,
// per the contract; WebSessionIdentity reports that as ErrDenied, so
// translate. TokenID stays 0: a session was not minted from a token, and
// proposals.token_id references tokens(id).
func (a *API) identity(r *http.Request) (*store.Identity, string, error) {
	c, err := r.Cookie(store.SessionCookie)
	if err != nil {
		return nil, "", store.ErrInvalidSession
	}
	id, csrf, err := a.st.WebSessionIdentity(r.Context(), c.Value)
	if errors.Is(err, store.ErrDenied) {
		return nil, "", store.ErrInvalidSession
	}
	if id != nil {
		id.TokenID = 0
	}
	return id, csrf, err
}

// requireCSRF verifies the X-CSRF-Token header against the session's token.
func requireCSRF(r *http.Request, csrf string) bool {
	return subtle.ConstantTimeCompare([]byte(r.Header.Get("X-CSRF-Token")), []byte(csrf)) == 1
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeErr maps store errors to the contract statuses: 401 no session,
// 403 CSRF or denied write, 404 missing OR unreadable, 409 rev conflict,
// 400 everything else. The conflict body carries the current rev.
func writeErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrInvalidSession):
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "no session"})
	case errors.Is(err, store.ErrDenied):
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "denied"})
	case errors.Is(err, store.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "not found"})
	case errors.Is(err, store.ErrConflict):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "current_rev": currentRevFrom(err)})
	case errors.Is(err, store.ErrInvalid):
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
	default:
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "internal"})
	}
}

// currentRevFrom extracts "current rev is N" from a conflict error.
func currentRevFrom(err error) int {
	_, rest, ok := strings.Cut(err.Error(), "current rev is ")
	if !ok {
		return 0
	}
	n, _ := strconv.Atoi(strings.TrimSpace(rest))
	return n
}

// me returns the caller's name, admin flag and CSRF token.
func (a *API) me(w http.ResponseWriter, r *http.Request) {
	id, csrf, err := a.identity(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"name": id.Name, "admin": id.Admin, "csrf": csrf})
}

// pageOut is one page in the /pages listing.
type pageOut struct {
	Path      string `json:"path"`
	Title     string `json:"title"`
	Rev       int    `json:"rev"`
	UpdatedAt string `json:"updated_at"`
	Can       string `json:"can"`
}

// pages lists every readable page with the caller's level on it.
func (a *API) pages(w http.ResponseWriter, r *http.Request) {
	id, _, err := a.identity(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	hits, err := a.st.List(r.Context(), id, r.URL.Query().Get("folder"), 500, false)
	if err != nil {
		writeErr(w, err)
		return
	}
	pages := make([]pageOut, 0, len(hits))
	for _, h := range hits {
		pages = append(pages, pageOut{
			Path:      h.Path,
			Title:     h.Title,
			Rev:       h.Rev,
			UpdatedAt: h.UpdatedAt.Format("2006-01-02T15:04:05Z07:00"),
			Can:       id.Policy.LevelFor(h.Path).String(),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"pages": pages})
}

// pageGet is the wire shape of GET /page: store.Doc plus the caller's level.
type pageGet struct {
	store.Doc
	Can string `json:"can"`
}

// page returns one document version (current, or ?rev=) with the caller's
// level. Missing and unreadable are indistinguishable: 404 for both.
func (a *API) page(w http.ResponseWriter, r *http.Request) {
	id, _, err := a.identity(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	q := r.URL.Query()
	in := store.ReadInput{Path: q.Get("path")}
	if rev := q.Get("rev"); rev != "" {
		n, err := strconv.Atoi(rev)
		if err != nil || n < 1 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "rev must be a positive integer"})
			return
		}
		in.Rev = n
	}
	doc, err := a.st.Read(r.Context(), id, in)
	if err != nil {
		if errors.Is(err, store.ErrDenied) {
			writeErr(w, store.ErrNotFound) // never distinguish missing from unreadable
			return
		}
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, pageGet{Doc: *doc, Can: id.Policy.LevelFor(doc.Path).String()})
}

// writeIn is the body of POST /page.
type writeIn struct {
	Path        string `json:"path"`
	Content     string `json:"content"`
	ExpectedRev *int   `json:"expected_rev"`
	Reason      string `json:"reason"`
}

// writePage stores an edit (direct write or proposal per the caller's level).
func (a *API) writePage(w http.ResponseWriter, r *http.Request) {
	id, csrf, err := a.identity(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if !requireCSRF(r, csrf) {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "bad csrf token"})
		return
	}
	var in writeIn
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}
	res, err := a.st.Write(r.Context(), id, store.WriteInput{
		Path:        in.Path,
		Content:     in.Content,
		ExpectedRev: in.ExpectedRev,
		Reason:      in.Reason,
	})
	if err != nil {
		a.log.Error("webapi write", "err", err)
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// history returns one page's revisions, newest first.
func (a *API) history(w http.ResponseWriter, r *http.Request) {
	id, _, err := a.identity(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	entries, err := a.st.History(r.Context(), id, r.URL.Query().Get("path"))
	if err != nil {
		if errors.Is(err, store.ErrDenied) {
			writeErr(w, store.ErrNotFound)
			return
		}
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"revisions": entries})
}

// search returns ranked hits over readable documents.
func (a *API) search(w http.ResponseWriter, r *http.Request) {
	id, _, err := a.identity(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	q := r.URL.Query()
	hits, err := a.st.Search(r.Context(), id, store.SearchInput{
		Query:  q.Get("q"),
		Folder: q.Get("folder"),
		Limit:  10,
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"hits": hits})
}

// activity returns reads and writes since the "after" cursor, for the graph.
func (a *API) activity(w http.ResponseWriter, r *http.Request) {
	id, _, err := a.identity(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	after, err := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	if err != nil {
		after = -1
	}
	events, cursor, err := a.st.RecentActivity(r.Context(), id, after)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": events, "cursor": cursor})
}

// Graph node and link wire shapes.
type graphNode struct {
	Path  string   `json:"path"`
	Title string   `json:"title"`
	Tags  []string `json:"tags"`
}

type graphLink struct {
	Source string `json:"source"`
	Target string `json:"target"`
}

// graphLimit bounds the page tree and graph of one response.
const graphLimit = 20000

// graph returns readable pages as nodes and their wiki/relative links as
// edges. Links to unreadable or missing pages are omitted entirely.
func (a *API) graph(w http.ResponseWriter, r *http.Request) {
	id, _, err := a.identity(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	pages, err := a.st.GraphPages(r.Context(), id, graphLimit+1)
	if err != nil {
		writeErr(w, err)
		return
	}
	// Past the cap a name cannot be known to be unique, so bare links then
	// only match within their own folder.
	truncated := len(pages) > graphLimit
	if truncated {
		pages = pages[:graphLimit]
	}
	readable := make(map[string]bool, len(pages))
	for _, p := range pages {
		readable[p.Path] = true
	}
	nodes := make([]graphNode, 0, len(pages))
	// Collect links from every readable page's content.
	links := []graphLink{}
	seen := map[string]bool{}
	// A bare [[name]] also matches the only readable page of that name.
	byName := map[string]string{}
	for _, p := range pages {
		name := path.Base(p.Path)
		if _, dup := byName[name]; dup {
			byName[name] = ""
		} else {
			byName[name] = p.Path
		}
	}
	addLink := func(source string, link pageLink) {
		target := link.target
		if !readable[target] {
			if !link.bare || truncated {
				return
			}
			target = byName[path.Base(target)]
		}
		if target == "" || target == source {
			return
		}
		key := source + "\x00" + target
		if seen[key] {
			return
		}
		seen[key] = true
		links = append(links, graphLink{Source: source, Target: target})
	}
	for _, p := range pages {
		tags := store.TagsOf(p.Content)
		if tags == nil {
			tags = []string{}
		}
		nodes = append(nodes, graphNode{Path: p.Path, Title: p.Title, Tags: tags})
		for _, link := range linksIn(p.Path, p.Content) {
			addLink(p.Path, link)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"nodes": nodes, "links": links})
}

// linksIn extracts [[wiki]] targets and relative .md link targets from
// markdown content and resolves them against the source page's folder.
// Targets keep their raw form here; resolveLink normalises them.
// pageLink is a resolved link target. bare marks a [[name]] without a
// folder, which may also match by name.
type pageLink struct {
	target string
	bare   bool
}

func linksIn(fromPath, content string) []pageLink {
	var out []pageLink
	dir := fromPath[:strings.LastIndex(fromPath, "/")+1]
	for _, line := range strings.Split(content, "\n") {
		// [[wiki]] and [[wiki|alias]]
		for {
			i := strings.Index(line, "[[")
			if i < 0 {
				break
			}
			rest := line[i+2:]
			j := strings.Index(rest, "]]")
			if j < 0 {
				break
			}
			target := rest[:j]
			if k := strings.IndexByte(target, '|'); k >= 0 {
				target = target[:k]
			}
			target = strings.TrimSpace(target)
			if t := resolveLink(dir, target); t != "" {
				out = append(out, pageLink{t, !strings.Contains(target, "/")})
			}
			line = rest[j+2:]
		}
		// [text](relative.md) and [text](relative.md#anchor)
		for {
			i := strings.Index(line, "](")
			if i < 0 {
				break
			}
			rest := line[i+2:]
			j := strings.Index(rest, ")")
			if j < 0 {
				break
			}
			target := rest[:j]
			if k := strings.IndexAny(target, " \t"); k >= 0 { // strip optional title
				target = target[:k]
			}
			if k := strings.IndexByte(target, '#'); k >= 0 {
				target = target[:k]
			}
			if !strings.HasPrefix(target, "/") && strings.HasSuffix(target, ".md") {
				if t := resolveLink(dir, target); t != "" {
					out = append(out, pageLink{target: t})
				}
			}
			line = rest[j+1:]
		}
	}
	return out
}

// resolveLink turns a wiki or relative link into a normalised document
// path. Absolute targets are taken from the vault root; relative ones from
// the source page's folder. Targets without a .md suffix get one appended
// so wiki names like [[handbook]] map to handbook.md.
func resolveLink(dir, target string) string {
	if target == "" {
		return ""
	}
	var p string
	if strings.HasPrefix(target, "/") {
		p = path.Clean(strings.TrimPrefix(target, "/"))
	} else {
		p = path.Clean(dir + target)
	}
	if p == "." || p == ".." || strings.HasPrefix(p, "../") {
		return "" // escapes the vault root
	}
	if !strings.HasSuffix(p, ".md") {
		p += ".md"
	}
	return p
}

// proposals lists open proposals the caller may decide or withdraw.
func (a *API) proposals(w http.ResponseWriter, r *http.Request) {
	id, _, err := a.identity(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	ps, err := a.st.Proposals(r.Context(), id, true)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"proposals": ps})
}

// decideIn is the body of POST /proposals/decide.
type decideIn struct {
	ID      int64  `json:"id"`
	Accept  bool   `json:"accept"`
	Note    string `json:"note"`
	Release bool   `json:"release"`
}

// decide accepts, rejects or withdraws a proposal.
func (a *API) decide(w http.ResponseWriter, r *http.Request) {
	id, csrf, err := a.identity(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if !requireCSRF(r, csrf) {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "bad csrf token"})
		return
	}
	var in decideIn
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}
	if in.ID <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "id is required"})
		return
	}
	var res *store.WriteResult
	if in.Release {
		if in.Accept || in.Note != "" {
			writeErr(w, store.ErrInvalid)
			return
		}
		res, err = a.st.ReleasePromotion(r.Context(), id, in.ID)
	} else {
		res, err = a.st.Decide(r.Context(), id, in.ID, in.Accept, in.Note)
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}
