import { useEffect, useMemo, useRef, useState } from "react";
import ForceGraph2D from "force-graph";
import ForceGraph3D from "3d-force-graph";
import { X } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { ancestors, buildTree, subfolders } from "./tree";

const palette = ["#8839ef", "#1e66f5", "#179299", "#40a02b", "#df8e1d", "#e64553", "#ea76cb", "#04a5e5"];
const PER_FOLDER = 120;
const groupOf = (path) => path.split("/").slice(0, 2).join("/");
const colorOf = (path) => {
  let h = 0;
  for (const c of groupOf(path)) h = (h * 31 + c.charCodeAt(0)) >>> 0;
  return palette[h % palette.length];
};
// force-graph renders labels as HTML; titles come from page content.
const escapeHtml = (s) => s.replace(/[&<>"]/g, (c) => `&#${c.charCodeAt(0)};`);
const endOf = (e) => (typeof e === "object" ? e.path : e);
// folder ids end in "/", so a folder never collides with a page of the same path
const folderId = (path) => (path ? `${path}/` : "");

// What is drawn: a hub, every folder whose parent is open, and pages of open folders.
function view(tree, open, links, extra) {
  const nodes = [{ id: "", path: "", name: "Company Brain", kind: "root", size: 40 }];
  const edges = [];
  const shownAs = new Map(); // page path -> id of the node that stands for it
  const walk = (dir) => {
    for (const f of subfolders(dir)) {
      nodes.push({ id: folderId(f.path), path: f.path, name: f.name, kind: "folder", count: f.count, open: open.has(f.path), size: 4 + Math.sqrt(f.count) });
      edges.push({ source: folderId(dir.path), target: folderId(f.path), tree: true });
      if (open.has(f.path)) walk(f);
    }
    for (const p of dir.pages.filter((p, i) => i < PER_FOLDER || p.path === extra)) {
      nodes.push({ id: p.path, path: p.path, name: p.title, kind: "page", size: 2 });
      edges.push({ source: folderId(dir.path), target: p.path, tree: true });
      shownAs.set(p.path, p.path);
    }
  };
  walk(tree);
  const ids = new Set(nodes.map((n) => n.id));
  const standIn = (path) => shownAs.get(path) ?? ancestors(path).reverse().map(folderId).find((a) => ids.has(a)) ?? "";
  const seen = new Set();
  for (const l of links) {
    const s = standIn(endOf(l.source)), t = standIn(endOf(l.target));
    if (s === t || seen.has(`${s}|${t}`)) continue;
    seen.add(`${s}|${t}`);
    edges.push({ source: s, target: t });
  }
  return { nodes, links: edges };
}

export default function Graph({ graph, dark, onOpen }) {
  const box = useRef(null), fg = useRef(null), memo = useRef(new Map()), style = useRef({});
  const [mode, setMode] = useState("2D");
  const [open, setOpen] = useState(() => new Set(["company", "personal"]));
  const [picked, setPicked] = useState(null);
  const [q, setQ] = useState("");
  const [failed, setFailed] = useState(false);

  const pages = useMemo(() => graph?.nodes ?? [], [graph]);
  const links = useMemo(() => graph?.links ?? [], [graph]);
  const tree = useMemo(() => buildTree(pages), [pages]);
  const titles = useMemo(() => new Map(pages.map((p) => [p.path, p.title])), [pages]);
  style.current = { dark, picked, find: q.trim().toLowerCase() };

  const toggle = (id) => setOpen((s) => {
    const next = new Set(s);
    if (!next.delete(id)) next.add(id);
    return next;
  });
  const reveal = (path) => {
    setOpen((s) => new Set([...s, ...ancestors(path)]));
    setPicked(path);
  };

  // one graph instance per mode; data and colours are updated in place
  useEffect(() => {
    const el = box.current;
    let g;
    try {
      g = mode === "3D" ? new ForceGraph3D(el, { controlType: "orbit" }) : new ForceGraph2D(el);
    } catch { setFailed(true); return; }
    setFailed(false);
    const lit = (n) => !style.current.find || n.name.toLowerCase().includes(style.current.find);
    const fill = (n) => (n.id === style.current.picked ? "#fe640b" : !lit(n) ? "#88888855" : n.kind === "root" ? (style.current.dark ? "#cdd6f4" : "#4c4f69") : colorOf(n.path));
    g.width(el.clientWidth).height(el.clientHeight).nodeVal("size")
      .nodeLabel((n) => escapeHtml(n.kind === "folder" ? `${n.path} (${n.count})` : n.name))
      .linkColor((l) => (l.tree ? (style.current.dark ? "#585b70" : "#bcc0cc") : "#fe640b"))
      .linkWidth((l) => (l.tree ? 1 : mode === "3D" ? 0.6 : 1.5))
      .onNodeClick((n) => {
        if (n.kind === "page") setPicked(n.id);
        else if (n.kind === "folder") { setPicked(n.id); toggle(n.path); }
      });
    if (mode === "3D") g.nodeColor(fill).nodeOpacity(0.95).linkOpacity(0.6).showNavInfo(false);
    else g.nodeCanvasObjectMode(() => "replace").nodeCanvasObject((n, ctx, k) => {
      const r = Math.sqrt(n.size) * 2;
      ctx.fillStyle = fill(n);
      ctx.beginPath(); ctx.arc(n.x, n.y, r, 0, 7); ctx.fill();
      if (n.kind === "page" && k < 1.6 && n.id !== style.current.picked) return;
      ctx.font = `${n.kind === "page" ? "" : "600 "}${12 / k}px system-ui`;
      ctx.textAlign = "center";
      ctx.fillStyle = style.current.dark ? "#cdd6f4" : "#4c4f69";
      const name = n.name.length > 32 ? `${n.name.slice(0, 30)}…` : n.name;
      ctx.fillText(n.kind === "folder" ? `${name} ${n.count}` : name, n.x, n.y + r + 12 / k);
    }).autoPauseRedraw(false);
    g.d3Force("charge").strength(-260);
    g.d3Force("link").distance((l) => (l.tree ? 55 : 120)).strength((l) => (l.tree ? 0.8 : 0.02));
    fg.current = g;
    const ro = new ResizeObserver(() => g.width(el.clientWidth).height(el.clientHeight));
    ro.observe(el);
    return () => { ro.disconnect(); g._destructor(); el.innerHTML = ""; fg.current = null; };
  }, [mode]);

  // a picked page past the per-folder limit is drawn as well
  const extra = useMemo(() => {
    if (!titles.has(picked)) return null;
    let dir = tree;
    for (const part of picked.split("/").slice(0, -1)) dir = dir.folders.get(part);
    return dir.pages.findIndex((p) => p.path === picked) >= PER_FOLDER ? picked : null;
  }, [tree, titles, picked]);

  useEffect(() => {
    const g = fg.current;
    if (!g) return;
    const data = view(tree, open, links, extra);
    // reuse node objects so opening a folder does not reshuffle the rest
    data.nodes = data.nodes.map((n) => {
      const parent = memo.current.get(n.path.slice(0, n.path.lastIndexOf("/") + 1));
      const old = memo.current.get(n.id) ?? (parent?.x === undefined ? {} : { x: parent.x + Math.random() * 20 - 10, y: parent.y + Math.random() * 20 - 10 });
      const next = Object.assign(old, n);
      memo.current.set(n.id, next);
      return next;
    });
    g.graphData(data).cooldownTicks(200);
    // the layout keeps moving for a few seconds: fit early, then once it settles
    const fit = () => g.zoomToFit(400, 60);
    const timers = [700, 2000, 4000].map((ms) => setTimeout(fit, ms));
    return () => timers.forEach(clearTimeout);
  }, [mode, tree, open, links, extra]);

  useEffect(() => {
    const g = fg.current;
    if (!g) return;
    g.backgroundColor(dark ? "#181825" : "#eff1f5");
    if (mode === "3D") g.refresh();
  }, [mode, dark, picked, q]);

  const isPage = picked !== null && titles.has(picked);
  const hits = q.trim() ? pages.filter((p) => p.title.toLowerCase().includes(q.trim().toLowerCase())).slice(0, 8) : [];
  const linkList = (label, list) => list.length > 0 && (
    <div>
      <p className="mt-3 text-xs font-semibold text-muted-foreground uppercase">{label}</p>
      {list.map((p) => <button key={p} className="block text-left text-sm text-primary" onClick={() => reveal(p)}>{titles.get(p) ?? p}</button>)}
    </div>
  );

  return (
    <div className="relative min-h-[70svh] flex-1 overflow-hidden">
      <div ref={box} className="absolute inset-0" />
      {failed && <p className="relative p-4">WebGL is unavailable here. Switch to 2D.</p>}
      <div className="absolute top-3 left-3 flex w-72 max-w-[calc(100%-1.5rem)] flex-col gap-2">
        <div className="flex gap-2">
          <Input aria-label="Find in graph" placeholder="Find a page" value={q} onChange={(e) => setQ(e.target.value)} className="bg-background" />
          {["2D", "3D"].map((m) => <Button key={m} data-mode={m} size="sm" variant={mode === m ? "default" : "outline"} onClick={() => setMode(m)}>{m}</Button>)}
          <Button size="sm" variant="outline" onClick={() => fg.current?.zoomToFit(400, 50)}>Fit</Button>
        </div>
        {hits.length > 0 && (
          <Card className="gap-1 p-2">
            {hits.map((p) => <button key={p.path} className="truncate text-left text-sm" title={p.path} onClick={() => { reveal(p.path); setQ(""); }}>{p.title}</button>)}
          </Card>
        )}
      </div>
      {isPage && (
        <Card className="absolute top-3 right-3 max-h-[calc(100%-1.5rem)] w-64 gap-0 overflow-auto p-4">
          <Button variant="ghost" size="icon" aria-label="Close" className="absolute top-1 right-1" onClick={() => setPicked(null)}><X /></Button>
          <p className="pr-6 text-sm font-medium">{titles.get(picked)}</p>
          <p className="text-xs break-all text-muted-foreground">{picked}</p>
          {linkList("Links to", links.filter((l) => endOf(l.source) === picked).map((l) => endOf(l.target)))}
          {linkList("Linked from", links.filter((l) => endOf(l.target) === picked).map((l) => endOf(l.source)))}
          <Button className="mt-4" onClick={() => onOpen(picked)}>Open page and history</Button>
        </Card>
      )}
      <p className="pointer-events-none absolute bottom-2 left-3 text-xs text-muted-foreground">Click a folder to open or close it. Orange lines are links between pages.</p>
    </div>
  );
}
