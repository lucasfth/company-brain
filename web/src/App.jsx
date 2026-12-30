import { useEffect, useState } from "react";
import { FileText, Moon, Network, Search, GitPullRequest } from "lucide-react";
import { Passkey1 } from "@/components/passkey1";
import { Timeline9 } from "@/components/timeline9";
import { IssueList1 } from "@/components/issue-list1";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Sidebar, SidebarContent, SidebarGroup, SidebarGroupContent, SidebarGroupLabel, SidebarHeader, SidebarInset, SidebarMenu, SidebarMenuButton, SidebarMenuItem, SidebarProvider, SidebarTrigger, useSidebar } from "@/components/ui/sidebar";
import { TooltipProvider } from "@/components/ui/tooltip";
import Graph from "./Graph";
import { diff, docs, folder, level, md, proposals, readable, title } from "./data";

const Diff = ({ a, b }) => <pre className="my-2 overflow-auto rounded-lg border bg-card p-2 text-sm whitespace-pre-wrap">{diff(a, b).map(([s, t], i) => <div key={i} data-d={s} className={s === "+" ? "bg-green-500/20" : s === "−" ? "bg-red-500/20" : ""}>{s} {t}</div>)}</pre>;

// Frame adapted from shadcnblocks Application Shell 1 (free block)
function Nav({ user, view, path, go }) {
  const { setOpenMobile } = useSidebar();
  const to = (v, p) => { go(v, p); setOpenMobile(false); };
  const paths = readable(user);
  return (
    <Sidebar>
      <SidebarHeader className="px-4 py-3 font-semibold">🧠 Company Brain</SidebarHeader>
      <SidebarContent>
        <SidebarGroup><SidebarMenu>
          {[["search", "Search", Search], ["graph", "Graph", Network], ["proposals", "Proposals", GitPullRequest]].map(([v, label, Icon]) => (
            <SidebarMenuItem key={v}><SidebarMenuButton data-nav={v} isActive={view === v} onClick={() => to(v)}><Icon />{label}</SidebarMenuButton></SidebarMenuItem>
          ))}
        </SidebarMenu></SidebarGroup>
        {[...new Set(paths.map(folder))].map((f) => (
          <SidebarGroup key={f}><SidebarGroupLabel>{f}</SidebarGroupLabel><SidebarGroupContent><SidebarMenu>
            {paths.filter((p) => folder(p) === f).map((p) => (
              <SidebarMenuItem key={p}><SidebarMenuButton data-page={p} isActive={view === "page" && path === p} onClick={() => to("page", p)}><FileText />{title(p)}</SidebarMenuButton></SidebarMenuItem>
            ))}
          </SidebarMenu></SidebarGroupContent></SidebarGroup>
        ))}
      </SidebarContent>
    </Sidebar>
  );
}

function Page({ user, path, go, bump }) {
  const h = docs[path], n = h.length, l = level(user, path);
  const [rev, setRev] = useState(n);
  const [edit, setEdit] = useState(null);
  const [msg, setMsg] = useState(null);
  const x = h[rev - 1];
  const add = (by, why, text, ok) => { h.push({ by, why, text, ok }); setRev(h.length); bump(); };
  const save = () => {
    if (edit.base !== h.length) { setMsg(<><b>Not saved.</b> The page moved to rev {h.length} while you were editing. This changed:<Diff a={h[edit.base - 1].text} b={h.at(-1).text} />Merge it into your text, then save again.</>); setEdit({ ...edit, base: h.length }); return; }
    if (l === "write") { add(user, "edited in browser", edit.text); setMsg(`Saved as rev ${h.length}`); }
    else { (proposals[path] ??= []).push({ by: user, text: edit.text, base: h.length }); setMsg("Sent for review. Switch to alice to accept it."); bump(); }
    setEdit(null);
  };
  return (
    <div className="grid flex-1 grid-cols-1 gap-4 p-4 lg:grid-cols-[minmax(0,1fr)_280px]">
      <article className="min-w-0">
        <p className="text-xs text-muted-foreground">{path} · rev {rev}{rev === n ? " (latest)" : ""} · you can {l}</p>
        {msg && <Card className="my-3 block border-primary p-3 text-sm">{msg}</Card>}
        {(proposals[path] ?? []).map((p, i) => (
          <Card key={i} className="my-3 block p-3 text-sm">Proposed by <b>{p.by}</b><Diff a={h.at(-1).text} b={p.text} />
            {l !== "write" ? "Waiting for review" : p.base !== n ? "Page changed since this was proposed." : <Button size="sm" data-act="accept" onClick={() => { proposals[path].splice(i, 1); add(p.by, "accepted proposal", p.text, user); setMsg("Accepted"); }}>Accept</Button>}
          </Card>
        ))}
        {edit ? (<div className="mt-3 grid gap-3 xl:grid-cols-2">
          <textarea aria-label="Markdown" className="h-80 rounded-lg border bg-card p-3 font-mono text-sm" value={edit.text} onChange={(e) => setEdit({ ...edit, text: e.target.value })} />
          <div className="md rounded-lg border p-3" dangerouslySetInnerHTML={{ __html: md(user, edit.text) }} />
          <div className="flex flex-wrap gap-2 xl:col-span-2">
            <Button data-act="save" onClick={save}>{l === "write" ? "Save" : "Propose change"}</Button>
            <Button variant="outline" data-act="cancel" onClick={() => { setEdit(null); setMsg(null); }}>Cancel</Button>
            <Button variant="ghost" data-act="clash" onClick={() => { h.push({ by: "bob", why: "edit made meanwhile", text: h.at(-1).text + "\nAsk Bob for door access." }); setMsg("Bob just saved. Now press Save."); bump(); }}>Simulate someone else saving</Button>
          </div>
        </div>) : (<>
          {rev < n && <Card className="my-3 block p-3"><p className="text-sm font-medium">Changes from rev {rev} to latest</p><Diff a={x.text} b={h.at(-1).text} />{l === "write" && <Button size="sm" data-act="restore" onClick={() => { add(user, `restored rev ${rev}`, x.text); setMsg(`Restored as rev ${h.length}`); }}>Restore as new revision</Button>}</Card>}
          <div className="md" onClick={(e) => e.target.dataset.w && go("page", e.target.dataset.w)} dangerouslySetInnerHTML={{ __html: md(user, x.text) }} />
          {rev === n && l !== "read" && <Button className="mt-4" data-act="edit" onClick={() => { setEdit({ base: n, text: x.text }); setMsg(null); }}>{l === "write" ? "Edit" : "Suggest an edit"}</Button>}
        </>)}
      </article>
      <aside><p className="mb-2 text-sm font-semibold">History</p><Timeline9 entries={h.map((e, i) => ({ ...e, rev: i + 1 })).reverse()} selected={rev} onSelect={(r) => { setRev(r); setEdit(null); setMsg(null); }} /></aside>
    </div>
  );
}

export default function App() {
  const [signed, setSigned] = useState(false);
  const [user, setUser] = useState("alice");
  const [dark, setDark] = useState(matchMedia("(prefers-color-scheme: dark)").matches);
  const [view, setView] = useState("graph");
  const [path, setPath] = useState("company/eng/onboarding.md");
  const [q, setQ] = useState("");
  const [filter, setFilter] = useState("all");
  const [, setTick] = useState(0);
  useEffect(() => { document.documentElement.classList.toggle("dark", dark); }, [dark]);
  useEffect(() => { const k = (e) => { if ((e.metaKey || e.ctrlKey) && e.key === "k") { e.preventDefault(); document.getElementById("q")?.focus(); } }; addEventListener("keydown", k); return () => removeEventListener("keydown", k); }, []);
  const go = (v, p) => { setView(v); if (p) setPath(p); };

  if (!signed) return <Passkey1 logo={null} fallbackLink={null} heading="Company Brain" description="Preview with made-up data. No real sign-in happens here." button={{ text: "Sign in with Pocket ID", url: "#" }} submittingLabel="Signing in…" successMessage="Signed in" onSubmit={async () => setSigned(true)} />;

  const paths = readable(user);
  const hits = paths.filter((p) => (filter === "all" || folder(p).startsWith(filter)) && docs[p].at(-1).text.toLowerCase().includes(q.toLowerCase()))
    .map((p) => { const t = docs[p].at(-1).text; const i = Math.max(0, t.toLowerCase().indexOf(q.toLowerCase()) - 30); return { path: p, title: title(p), snippet: t.slice(i, i + 110) }; });
  const waiting = paths.filter((p) => proposals[p]?.length);

  return (
    <TooltipProvider>
      <SidebarProvider>
        <Nav user={user} view={view} path={path} go={go} />
        <SidebarInset className="min-w-0">
          <header className="flex h-14 shrink-0 items-center gap-2 border-b px-3">
            <SidebarTrigger />
            <Input id="q" placeholder="Search what you can read (⌘K)" value={q} onChange={(e) => { setQ(e.target.value); setView("search"); }} className="max-w-md" />
            <select aria-label="View as" className="ml-auto h-9 rounded-md border bg-card px-2 text-sm" value={user} onChange={(e) => { const u = e.target.value; setUser(u); setQ(""); if (!level(u, path)) setPath("company/eng/onboarding.md"); }}><option>alice</option><option>bob</option></select>
            <Button variant="outline" size="icon" aria-label="Theme" onClick={() => setDark(!dark)}><Moon /></Button>
          </header>
          {view === "graph" && <Graph key={user} user={user} dark={dark} onOpen={(p) => go("page", p)} />}
          {view === "page" && <Page key={user + path} user={user} path={path} go={go} bump={() => setTick((t) => t + 1)} />}
          {view === "search" && <IssueList1 heading="Search results" items={hits} filters={["all", "company", "personal"]} filter={filter} onFilter={setFilter} onOpen={(p) => go("page", p)} />}
          {view === "proposals" && <IssueList1 heading="Waiting for review" items={waiting.map((p) => ({ path: p, title: title(p), snippet: `Proposed by ${proposals[p][0].by}` }))} filters={[]} onOpen={(p) => go("page", p)} />}
        </SidebarInset>
      </SidebarProvider>
    </TooltipProvider>
  );
}
