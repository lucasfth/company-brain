# Web UI contract
SPA at /app/ (built from web/, embedded in the Go binary). API under /api/web/. JSON. Auth: existing cb_session cookie (Pocket ID / OIDC login via GET /auth/login). Agent bearer tokens are NOT accepted here.
Errors: {"error":"..."} with 401 (no session), 403 (CSRF), 404 (missing OR not readable: never distinguish), 409 (rev conflict, includes "current_rev"), 400.
Every POST needs header X-CSRF-Token equal to the value from /me.
All data goes through the existing permission-checked store methods.

GET  /api/web/me                      {"name","admin","csrf"}
GET  /api/web/pages                   {"pages":[{"path","title","rev","updated_at","can":"read|propose|write"}]}  readable pages only
GET  /api/web/page?path=&rev=         store.Doc fields + "can"
GET  /api/web/history?path=           {"revisions":[store.HistoryEntry]}
GET  /api/web/search?q=&folder=       {"hits":[store.Hit]}
GET  /api/web/graph                   {"nodes":[{"path","title","tags":[]}],"links":[{"source","target"}]}  readable pages only; links are [[wiki]] and relative .md links found in page content; a bare [[name]] also matches the only readable page of that name; a link to an unreadable or missing page is omitted entirely
POST /api/web/page   {"path","content","expected_rev","reason"}  store.WriteResult (status written|proposed)
GET  /api/web/proposals               {"proposals":[store.Proposal with content]}
POST /api/web/proposals/decide {"id","accept","note"} or {"id","release":true}  store.WriteResult
Restore = POST /page with the old content and current expected_rev.
Logout = POST /auth/logout.
No emojis anywhere in UI, code or docs. Icons only (lucide).

## Shared drafts

`GET /proposals` returns `stage: "source_review"` only to an authorized source
owner and `stage: "destination_review"` only to a different destination writer
once the owner releases the draft. The response includes the destination `path`
and exact draft `content`. Only the source owner gets `source_path` so they can
reopen their own note; the destination reviewer gets no source metadata or text.

Send `{"id":…, "release":true}` to release an eligible draft (`status: "released"`,
no write). Send `{"id":…, "accept":true}` as a destination reviewer to publish
it (`status: "accepted"`). `accept:false` rejects or withdraws according to role.
The server rechecks the proposal stage and source revision and rejects an occupied
destination. Routine edit proposals still use the existing `accept`/`note` fields.

## GET /activity?after=N

Reads and writes logged after cursor `N`, oldest first, only for pages the
caller may read. No actor is returned. Omit `after` to get the current cursor.
Events from the last few seconds can be returned again; drop repeats by `id`.

    {"events": [{"id": 43, "kind": "read", "path": "company/handbook.md"}], "cursor": 42}
