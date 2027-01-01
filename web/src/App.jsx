import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { LogOut, Moon, Network, Search, GitPullRequest, Sun } from "lucide-react";
import { SignInCard } from "@/components/sign-in-card";
import { Timeline9 } from "@/components/timeline9";
import { IssueList1 } from "@/components/issue-list1";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Sidebar, SidebarContent, SidebarGroup, SidebarHeader, SidebarInset, SidebarMenu, SidebarMenuButton, SidebarMenuItem, SidebarProvider, SidebarTrigger, useSidebar } from "@/components/ui/sidebar";
import { TooltipProvider } from "@/components/ui/tooltip";
import Graph from "./Graph";
import Tree from "./PageTree";
import { buildTree } from "./tree";
import { DiffView } from "./diff";
import { render, setLinkResolver } from "./markdown";
import { releaseProposal, ApiError, decideProposal, getGraph, getHistory, getMe, getPage, getProposals, logout, search, setCsrf, writePage } from "./api";

const DEMO = typeof __DEMO__ !== "undefined" && __DEMO__;
// The demo build swaps ./api for ./demo-api at build time (vite alias);
// importing the demo helpers directly keeps both builds tree-shakeable.
import { demoUsers, getDemoUser, setDemoUser } from "./demo-api";

const folderOf = (p) => { const i = p.lastIndexOf("/"); return i === -1 ? "" : p.slice(0, i); };

// Frame adapted from shadcnblocks Application Shell 1 (free block)
function Nav({ tree, view, path, go }) {
  const { setOpenMobile } = useSidebar();
  const to = (v, p) => { go(v, p); setOpenMobile(false); };
  return (
    <Sidebar>
      <SidebarHeader className="px-4 py-3 font-semibold">Company Brain</SidebarHeader>
      <SidebarContent>
        <SidebarGroup><SidebarMenu>
          {[["search", "Search", Search], ["graph", "Graph", Network], ["proposals", "Proposals", GitPullRequest]].map(([v, label, Icon]) => (
            <SidebarMenuItem key={v}>
              <SidebarMenuButton data-nav={v} isActive={view === v} onClick={() => to(v)}><Icon />{label}</SidebarMenuButton>
            </SidebarMenuItem>
          ))}
        </SidebarMenu></SidebarGroup>
        <Tree root={tree} current={view === "page" ? path : null} onOpen={(p) => to("page", p)} />
      </SidebarContent>
    </Sidebar>
  );
}

// resolvePath applies "." and ".." to a relative link; null if it leaves the root.
function resolvePath(base, href) {
  const out = base ? base.split("/") : [];
  for (const part of href.split("/")) {
    if (part === "..") { if (!out.length) return null; out.pop(); }
    else if (part && part !== ".") out.push(part);
  }
  return out.join("/");
}

function Markdown({ text, onNav, baseFolder }) {
  return <div className="md" onClick={(e) => {
    const w = e.target.dataset?.w;
    const h = e.target.dataset?.href;
    if (w) onNav(w);
    else if (h) {
      // relative .md links: resolve against the current page's folder.
      const target = resolvePath(baseFolder, h);
      if (target) onNav(target);
    }
  }} dangerouslySetInnerHTML={{ __html: render(text) }} />;
}

function Page({ path, go, onRefreshPages }) {
  const [doc, setDoc] = useState(null);
  const [olderContent, setOlderContent] = useState(null);
  const [history, setHistory] = useState([]);
  const [rev, setRev] = useState(null);
  const [edit, setEdit] = useState(null);
  const [msg, setMsg] = useState(null);
  const [err, setErr] = useState(null);
  const [proposalsForPath, setProposalsForPath] = useState([]);

  const latestLoad = useRef(0);
  const [saving, setSaving] = useState(false);

  const load = useCallback(async (r) => {
    const n = ++latestLoad.current;
    setErr(null);
    try {
      // doc is always the latest revision (its rev is used for saves and
      // restores); when an older revision is selected, its content is
      // fetched separately for display via olderContent.
      const missing = (e) => { if (e instanceof ApiError && e.status === 404) return null; throw e; };
      const [found, h, props] = await Promise.all([getPage(path).catch(missing), getHistory(path).catch(missing), getProposals()]);
      if (n !== latestLoad.current) return;
      const mine = (props.proposals ?? []).filter((p) => !p.stage && p.path === path);
      if (!found && !mine.length) throw new ApiError(404, "not found");
      // A proposed new page has no document yet: diff against an empty one.
      const d = found ?? { rev: 0, content: "", can: "read" };
      const want = r ?? d.rev;
      setDoc(d);
      setHistory(h?.revisions ?? []);
      setRev(want);
      setProposalsForPath(mine);
      if (want !== d.rev) {
        const old = await getPage(path, want);
        if (n !== latestLoad.current) return;
        setOlderContent(old.content);
      } else {
        setOlderContent(null);
      }
    } catch (e) {
      if (n !== latestLoad.current) return;
      if (e instanceof ApiError && e.status === 404) setErr("This page does not exist or you cannot read it.");
      else if (e instanceof ApiError && e.status === 403) setErr(e.message);
      else setErr(e.message || String(e));
    }
  }, [path]);

  useEffect(() => { load(); }, [load]);

  const latest = history[0];
  const shownText = doc?.content ?? "";
  const viewedText = olderContent ?? shownText;
  const canWrite = doc?.can === "write";
  const canPropose = doc?.can === "propose";

  const save = async () => {
    setErr(null);
    setSaving(true);
    try {
      const reason = edit.reason || "";
      const res = await writePage(path, edit.text, edit.base, reason);
      setEdit(null);
      setMsg(res.status === "written" ? `Saved as rev ${res.rev}.` : "Sent for review.");
      if (res.status === "written") { await load(); onRefreshPages(); }
    } catch (e) {
      if (e instanceof ApiError && e.status === 409) {
        setMsg({ conflict: true, currentRev: e.currentRev });
      } else setErr(e.message || String(e));
    } finally { setSaving(false); }
  };

  const restore = async () => {
    setErr(null);
    try {
      const target = await getPage(path, rev);
      // The document being replaced is at doc.rev; the content comes from
      // the older revision being restored. Send doc.rev so a concurrent
      // edit still conflicts, per the contract's restore rule.
      const res = await writePage(path, target.content, doc.rev, `restored rev ${rev}`);
      setMsg(res.status === "written" ? `Restored as rev ${res.rev}.` : "Restore sent for review.");
      if (res.status === "written") { await load(); onRefreshPages(); }
    } catch (e) { setErr(e.message || String(e)); }
  };

  const decide = async (p, accept) => {
    setErr(null);
    try {
      const res = await decideProposal(p.id, accept, "");
      setMsg(res.status === "written" ? "Accepted." : "Decision recorded.");
      if (!accept && doc.rev === 0 && proposalsForPath.length === 1) { go("proposals"); return; }
      await load();
      onRefreshPages();
    } catch (e) { setErr(e.message || String(e)); }
  };

  if (err && !doc) return <div className="p-4"><Card className="block p-3 text-sm">{err}</Card></div>;
  if (!doc) return <div className="p-4 text-sm text-muted-foreground">Loading…</div>;

  const older = rev !== null && latest && rev < latest.rev;

  return (
    <div className="grid flex-1 grid-cols-1 gap-4 p-4 lg:grid-cols-[minmax(0,1fr)_280px]">
      <article className="min-w-0">
        <p className="text-xs text-muted-foreground">{path} · rev {rev}{latest && rev === latest.rev ? " (latest)" : ""} · you can {doc.can}</p>
        {msg && (
          <Card className="my-3 block border-primary p-3 text-sm">
            {msg.conflict ? (
              <>
                <p><b>Not saved.</b> The page moved to rev {msg.currentRev} while you were editing. Merge the changes into your text, then save again.</p>
                <Button size="sm" className="mt-2" onClick={async () => {
                  try {
                    const cur = await getPage(path, msg.currentRev);
                    setEdit((old) => (old ? { ...old, base: msg.currentRev, text: mergeText(old.text, cur.content) } : old));
                    setMsg(null);
                  } catch (e) { setErr(e.message || String(e)); }
                }}>Reload latest into editor</Button>
              </>
            ) : msg}
          </Card>
        )}
        {err && <Card role="alert" className="my-3 block border-primary p-3 text-sm">{err}</Card>}
        {proposalsForPath.map((p) => (
          <Card key={p.id} className="my-3 block p-3 text-sm">
            Proposed by <b>{p.proposer}</b>{p.reason ? `: ${p.reason}` : ""}
            <DiffView a={shownText} b={p.content} />
            {p.can_decide ? (
              <div className="flex gap-2">
                <Button size="sm" data-act="accept" onClick={() => decide(p, true)}>Accept</Button>
                <Button size="sm" variant="outline" data-act="reject" onClick={() => decide(p, false)}>Reject</Button>
              </div>
            ) : "Waiting for review"}
          </Card>
        ))}
        {edit ? (
          <div className="mt-3 grid gap-3 xl:grid-cols-2">
            <textarea aria-label="Markdown" className="h-80 rounded-lg border bg-card p-3 font-mono text-sm" value={edit.text} readOnly={saving} onChange={(e) => setEdit({ ...edit, text: e.target.value })} />
            <Markdown text={edit.text} onNav={(p) => go("page", p)} baseFolder={folderOf(path)} />
            <div className="flex flex-wrap items-center gap-2 xl:col-span-2">
              <Input aria-label="Reason" placeholder="Reason (optional)" className="max-w-xs" value={edit.reason} readOnly={saving} onChange={(e) => setEdit({ ...edit, reason: e.target.value })} />
              <Button data-act="save" disabled={saving} onClick={save}>{canWrite ? "Save" : "Propose change"}</Button>
              <Button variant="outline" data-act="cancel" disabled={saving} onClick={() => { setEdit(null); setMsg(null); }}>Cancel</Button>
            </div>
          </div>
        ) : (<>
          {older && (
            <Card className="my-3 block p-3">
              <p className="text-sm font-medium">Changes from rev {rev} to rev {latest.rev}</p>
              <DiffView a={viewedText} b={shownText} />
              {canWrite && <Button size="sm" data-act="restore" onClick={restore}>Restore as new revision</Button>}
            </Card>
          )}
          <Markdown text={viewedText} onNav={(p) => go("page", p)} baseFolder={folderOf(path)} />
          {latest && rev === latest.rev && doc.can !== "read" && (
            <Button className="mt-4" data-act="edit" onClick={() => { setEdit({ base: doc.rev, text: shownText, reason: "" }); setMsg(null); }}>
              {canWrite ? "Edit" : "Suggest an edit"}
            </Button>
          )}
        </>)}
      </article>
      <aside>
        <p className="mb-2 text-sm font-semibold">History</p>
        <Timeline9 entries={[...history].reverse()} selected={rev} onSelect={(r) => { setRev(r); setEdit(null); setMsg(null); load(r); }} />
      </aside>
    </div>
  );
}

// naive merge: keep the edited lines and append lines only present in the
// latest revision so nothing is silently lost on a conflict.
function mergeText(mine, theirs) {
  const myLines = mine.split("\n");
  const missing = theirs.split("\n").filter((l) => l.trim() !== "" && !myLines.includes(l));
  return mine + (missing.length ? "\n" + missing.join("\n") : "");
}

function DemoBanner({ onSwitch }) {
  if (!DEMO) return null;
  return (
    <div data-demo-banner className="flex flex-wrap items-center gap-3 border-b bg-muted px-4 py-2 text-xs text-muted-foreground">
      <span>Demo with made-up data. No server; everything resets on reload.</span>
      <span className="ml-auto flex items-center gap-1">
        <span>View as</span>
        <select aria-label="Demo user" data-demo-user value={getDemoUser()} onChange={(e) => { setDemoUser(e.target.value); onSwitch(); }} className="h-7 rounded-md border bg-card px-1.5 text-xs">
          {demoUsers.map((u) => <option key={u} value={u}>{u}</option>)}
        </select>
      </span>
    </div>
  );
}

function SharedDrafts({ drafts, onChange, onOpenSource }) {
  const [busy, setBusy] = useState(false);
  const [notice, setNotice] = useState(null);
  if (!drafts.length && !notice) return null;
  const decide = async (p, action) => {
    setBusy(true);
    setNotice(null);
    try {
      const result = await (action === "release" ? releaseProposal(p.id) : decideProposal(p.id, action === "publish", ""));
      const expected = action === "release" ? "released" : action === "publish" ? "accepted" : p.can_withdraw ? "withdrawn" : "rejected";
      if (result.status !== expected) throw new Error("Unexpected review result. Check the draft before retrying.");
      setNotice({ text: { release: "Sent for destination review. Nothing published.", publish: "Draft published.", reject: "Draft closed." }[action] });
    } catch (e) {
      setNotice({ error: true, text: e.status === 409 ? "The source or destination changed. No approval was recorded." : e.message });
    } finally { await onChange(); setBusy(false); }
  };
  return <section aria-label="Shared drafts" className="space-y-3 px-4 pt-4">
    <h2 className="text-base font-semibold">Shared drafts</h2>
    {notice && <p role={notice.error ? "alert" : "status"} className="text-sm">{notice.text}</p>}
    {drafts.map((p) => <Card key={p.id} className="block space-y-3 p-3 text-sm">
      <p className="font-medium">{p.stage === "source_review" ? p.can_release ? "Private review · only you can release this draft" : "Waiting for destination review" : "Destination review · ready to publish"}</p>
      <p className="break-all text-muted-foreground">Destination: {p.path}</p>
      <pre aria-label="Exact proposed text" className="max-h-80 overflow-auto whitespace-pre-wrap break-words rounded border bg-muted p-3 text-xs">{p.content}</pre>
      <div className="flex flex-wrap gap-2">
        {p.source_path && <Button size="sm" variant="outline" disabled={busy} onClick={() => onOpenSource(p.source_path)}>Open my source note</Button>}
        {p.can_release && <Button size="sm" disabled={busy} onClick={() => decide(p, "release")}>Send for destination review</Button>}
        {p.can_decide && <Button size="sm" disabled={busy} onClick={() => decide(p, "publish")}>Publish draft</Button>}
        {(p.can_decide || p.can_withdraw) && <Button size="sm" variant="outline" disabled={busy} onClick={() => decide(p, "reject")}>{p.can_withdraw ? "Withdraw draft" : "Reject draft"}</Button>}
      </div>
    </Card>)}
  </section>;
}

export default function App() {
  const [me, setMe] = useState(null);
  const [authState, setAuthState] = useState("loading"); // loading | signed-out | signed-in
  const [graph, setGraph] = useState(null);
  const [dark, setDark] = useState(() => matchMedia("(prefers-color-scheme: dark)").matches);
  const [view, setView] = useState("graph");
  const [path, setPath] = useState(null);
  const [q, setQ] = useState("");
  const [hits, setHits] = useState([]);
  const [folderFilter, setFolderFilter] = useState("");
  const [proposals, setProposals] = useState([]);
  const [demoNonce, setDemoNonce] = useState(0);

  useEffect(() => { document.documentElement.classList.toggle("dark", dark); }, [dark]);
  useEffect(() => {
    const k = (e) => { if ((e.metaKey || e.ctrlKey) && e.key === "k") { e.preventDefault(); document.getElementById("q")?.focus(); } };
    addEventListener("keydown", k);
    return () => removeEventListener("keydown", k);
  }, []);

  const boot = useCallback(async () => {
    try {
      const m = await getMe();
      setCsrf(m.csrf);
      setMe(m);
      setAuthState("signed-in");
    } catch (e) {
      if (e instanceof ApiError && e.status === 401) { setAuthState("signed-out"); setMe(null); }
      else setAuthState("signed-out");
    }
  }, []);

  useEffect(() => { boot(); }, [boot]);

  // The graph response lists every readable page, so it also feeds the tree.
  const refreshPages = useCallback(async () => {
    try {
      setGraph(await getGraph());
    } catch { setGraph((g) => g ?? { nodes: [], links: [] }); }
  }, []);

  useEffect(() => {
    if (authState === "signed-in") refreshPages();
  }, [authState, refreshPages, demoNonce]);

  const pages = useMemo(() => graph?.nodes ?? [], [graph]);
  const tree = useMemo(() => buildTree(pages), [pages]);

  const proposalRequest = useRef(0);
  const refreshProposals = useCallback(async () => {
    const request = ++proposalRequest.current;
    const list = await getProposals().then((r) => r.proposals ?? []).catch(() => []);
    if (request === proposalRequest.current) setProposals(list);
  }, []);
  useEffect(() => {
    if (authState === "signed-in" && view === "proposals") refreshProposals();
    return () => { proposalRequest.current++; };
  }, [authState, view, demoNonce, refreshProposals]);

  useEffect(() => {
    if (authState !== "signed-in" || view !== "search" || !q.trim()) { setHits([]); return; }
    let stale = false;
    const t = setTimeout(() => {
      const show = (found) => { if (!stale) setHits(found); };
      search(q, folderFilter).then((r) => show(r.hits ?? [])).catch(() => show([]));
    }, 200);
    return () => { stale = true; clearTimeout(t); };
  }, [authState, view, q, folderFilter]);

  // wiki-link resolver: slug (filename without .md) -> readable path
  useEffect(() => {
    const bySlug = new Map();
    for (const p of pages) {
      const slug = p.path.split("/").pop().replace(/\.md$/, "");
      if (!bySlug.has(slug)) bySlug.set(slug, p.path);
    }
    setLinkResolver((slug) => bySlug.get(slug) ?? null);
  }, [pages]);

  const go = (v, p) => { setView(v); if (p !== undefined) setPath(p); };

  // demo user switch: re-boot so pages, graph and search all change. The
  // mock's csrf token changes with the user, so boot() must run after
  // setDemoUser; the nonce forces the data effects to re-run.
  const switchDemoUser = useCallback(() => {
    proposalRequest.current++;
    setProposals([]); setPath(null); setQ(""); setHits([]); setView("graph");
    setDemoNonce((n) => n + 1);
    boot();
  }, [boot]);

  if (authState === "loading") return <div className="flex h-svh items-center justify-center text-sm text-muted-foreground">Loading…</div>;
  if (authState === "signed-out") return <SignInCard />;

  const folders = [...new Set(pages.map((p) => p.path.split("/").slice(0, -1).slice(0, 2).join("/")))].filter(Boolean).sort();
  const filteredHits = folderFilter ? hits.filter((h) => h.path.startsWith(folderFilter + "/")) : hits;

  return (
    <TooltipProvider>
      <SidebarProvider>
        <Nav tree={tree} view={view} path={path} go={go} />
        <SidebarInset className="min-w-0">
          <DemoBanner onSwitch={switchDemoUser} />
          <header className="flex h-14 shrink-0 items-center gap-2 border-b px-3">
            <SidebarTrigger />
            <Input id="q" placeholder="Search what you can read (Cmd K)" value={q} onChange={(e) => { setQ(e.target.value); setView("search"); }} className="max-w-md" />
            <span className="ml-auto text-xs text-muted-foreground">{me.name}{me.admin ? " (admin)" : ""}</span>
            <Button variant="outline" size="icon" aria-label="Theme" onClick={() => setDark(!dark)}>{dark ? <Sun /> : <Moon />}</Button>
            {!DEMO && (
              <Button variant="outline" size="icon" aria-label="Sign out" onClick={async () => { await logout(); window.location.href = "/app/"; }}>
                <LogOut />
              </Button>
            )}
          </header>
          {view === "graph" && <Graph graph={graph} dark={dark} onOpen={(p) => go("page", p)} />}
          {view === "page" && path && (
            <Page
              key={path}
              path={path}
              go={go}
              onRefreshPages={refreshPages}
            />
          )}
          {view === "search" && (
            <IssueList1
              heading="Search results"
              items={filteredHits.map((h) => ({ path: h.path, title: h.title || h.path, snippet: h.snippet }))}
              filters={["", ...folders]}
              filter={folderFilter}
              onFilter={setFolderFilter}
              onOpen={(p) => go("page", p)}
            />
          )}
          {view === "proposals" && (<>
            <SharedDrafts key={demoNonce} drafts={proposals.filter((p) => p.stage)} onOpenSource={(source) => go("page", source)} onChange={async () => { await refreshProposals(); refreshPages(); }} />
            <IssueList1
              heading="Edits waiting for review"
              items={proposals.filter((p) => !p.stage).map((p) => ({ path: `${p.path}#proposal-${p.id}`, title: p.path, snippet: `Proposed by ${p.proposer}${p.reason ? `: ${p.reason}` : ""}` }))}
              filters={[]}
              onOpen={(key) => go("page", key.replace(/#proposal-\d+$/, ""))}
            />
          </>)}
        </SidebarInset>
      </SidebarProvider>
    </TooltipProvider>
  );
}
