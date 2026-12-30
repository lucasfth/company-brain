import { useEffect, useRef, useState } from "react";
import ForceGraph2D from "force-graph";
import ForceGraph3D from "3d-force-graph";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Input } from "@/components/ui/input";

const palette = ["#8839ef", "#1e66f5", "#179299", "#40a02b", "#df8e1d", "#e64553"];
const folderColor = (f) => {
  let h = 0;
  for (let i = 0; i < f.length; i++) h = (h * 31 + f.charCodeAt(i)) >>> 0;
  return palette[h % palette.length];
};
const folderOf = (p) => { const i = p.lastIndexOf("/"); return i === -1 ? "" : p.slice(0, i); };

export default function Graph({ graph, dark, onOpen }) {
  const box = useRef(null), fg = useRef(null);
  const [mode, setMode] = useState(() => (typeof document !== "undefined" && document.createElement("canvas").getContext("webgl2") ? "3D" : "2D"));
  const [off, setOff] = useState([]);
  const [collapsed, setCollapsed] = useState([]);
  const [picked, setPicked] = useState(null);
  const [q, setQ] = useState("");
  const [failed, setFailed] = useState(false);

  const nodes = graph?.nodes ?? [];
  const links = graph?.links ?? [];
  const folders = [...new Set(nodes.map((n) => folderOf(n.path)))].sort();
  const titleOf = (id) => nodes.find((n) => n.id === id)?.title ?? id;

  const fit = (g = fg.current) => {
    if (!g) return;
    g.zoomToFit(mode === "3D" ? 0 : 400, 30);
    if (mode === "3D") {
      const c = g.camera().position;
      g.cameraPosition({ x: c.x * 0.6, y: c.y * 0.6, z: c.z * 0.6 }, { x: 0, y: 0, z: 0 }, 500);
    }
  };

  useEffect(() => {
    const visible = nodes.filter((n) => !off.includes(folderOf(n.path)));
    const idOf = (n) => (collapsed.includes(folderOf(n.path)) ? folderOf(n.path) : n.path);
    const byId = new Map();
    for (const n of visible) {
      const id = idOf(n);
      const existing = byId.get(id);
      if (existing) existing.size += 2;
      else byId.set(id, { id, name: id === n.path ? n.title : `${folderOf(n.path)} (${visible.filter((x) => idOf(x) === id).length})`, f: folderOf(n.path), size: id === n.path ? 2 : 14 });
    }
    const visIds = new Set(visible.map(idOf));
    const edges = [];
    const seen = new Set();
    for (const l of links) {
      const s = typeof l.source === "object" ? l.source.path : l.source;
      const t = typeof l.target === "object" ? l.target.path : l.target;
      const key = `${s}|${t}`;
      if (visIds.has(s) && visIds.has(t) && idOf({ path: s }) !== idOf({ path: t }) && !seen.has(key)) {
        seen.add(key);
        edges.push({ source: idOf({ path: s }), target: idOf({ path: t }) });
      }
    }
    const el = box.current;
    el.innerHTML = "";
    const find = q.toLowerCase();
    const lit = (n) => !find || n.name.toLowerCase().includes(find);
    let g;
    try {
      g = mode === "3D" ? new ForceGraph3D(el, { controlType: "orbit" }) : new ForceGraph2D(el);
    } catch { setFailed(true); return; }
    setFailed(false);
    g.width(el.clientWidth).height(el.clientHeight).backgroundColor(dark ? "#181825" : "#e6e9ef")
      .nodeLabel("name").nodeVal("size").linkColor(() => (dark ? "#6c7086" : "#8c8fa1"))
      .onNodeClick((n) => {
        setPicked(n.id);
        if (mode === "2D") g.centerAt(n.x, n.y, 500);
        else { const r = 1 + 120 / Math.hypot(n.x || 1, n.y || 1, n.z || 1); g.cameraPosition({ x: n.x * r, y: n.y * r, z: n.z * r }, n, 700); }
      });
    if (mode === "3D") g.nodeColor((n) => (n.id === picked ? "#fe640b" : lit(n) ? folderColor(n.f) : "#777777")).nodeOpacity(0.95).linkOpacity(0.55).showNavInfo(false);
    else g.nodeCanvasObject((n, ctx, k) => {
      const r = Math.sqrt(n.size) * 2;
      ctx.globalAlpha = lit(n) ? 1 : 0.2;
      ctx.fillStyle = n.id === picked ? "#fe640b" : folderColor(n.f);
      ctx.beginPath(); ctx.arc(n.x, n.y, r, 0, 7); ctx.fill();
      ctx.font = `${11 / k}px system-ui`; ctx.textAlign = "center";
      ctx.fillStyle = dark ? "#cdd6f4" : "#4c4f69";
      ctx.fillText(n.name, n.x, n.y + r + 11 / k);
      ctx.globalAlpha = 1;
    }).autoPauseRedraw(false);
    g.graphData({ nodes: [...byId.values()], links: edges });
    let fitted = false;
    g.cooldownTicks(120).onEngineStop(() => { if (!fitted) { fitted = true; fit(g); } });
    fg.current = g;
    const ro = new ResizeObserver(() => g.width(el.clientWidth).height(el.clientHeight));
    ro.observe(el);
    return () => { ro.disconnect(); g._destructor(); el.innerHTML = ""; };
  }, [mode, dark, nodes, links, off.join(), collapsed.join(), picked]);

  useEffect(() => { if (mode === "3D" && fg.current) fg.current.refresh(); }, [q]);

  const toggle = (list, set, f) => set(list.includes(f) ? list.filter((x) => x !== f) : [...list, f]);
  const pageNode = picked && nodes.some((n) => n.path === picked) ? picked : null;
  const outgoing = pageNode ? links.filter((l) => (l.source === pageNode)).map((l) => l.target) : [];
  const incoming = pageNode ? links.filter((l) => l.target === pageNode).map((l) => l.source) : [];
  const linkList = (label, list) => (
    <div>
      <p className="mt-3 text-xs font-semibold text-muted-foreground uppercase">{label}</p>
      {list.map((p) => (
        <button key={p} className="block text-sm text-primary" onClick={() => setPicked(p)}>{titleOf(p)}</button>
      ))}
    </div>
  );

  return (
    <div className="grid min-h-0 flex-1 grid-cols-1 gap-3 p-3 lg:grid-cols-[220px_minmax(0,1fr)_260px]">
      <Card className="gap-2 p-3">
        <Input aria-label="Find in graph" placeholder="Find a node" value={q} onChange={(e) => setQ(e.target.value)} />
        <div className="flex gap-2">
          {["2D", "3D"].map((m) => (
            <Button key={m} data-mode={m} size="sm" variant={mode === m ? "default" : "outline"} className="flex-1" onClick={() => setMode(m)}>{m}</Button>
          ))}
          <Button size="sm" variant="outline" onClick={() => fit()}>Fit</Button>
        </div>
        {folders.map((f) => (
          <div key={f} className="flex items-center gap-2 text-sm">
            <input type="checkbox" aria-label={`Show ${f}`} checked={!off.includes(f)} onChange={() => toggle(off, setOff, f)} />
            <span className="size-2.5 shrink-0 rounded-full" style={{ background: folderColor(f) }} />
            <span className="truncate">{f}</span>
            <button data-collapse={f} className="ml-auto text-xs text-primary" onClick={() => toggle(collapsed, setCollapsed, f)}>
              {collapsed.includes(f) ? "expand" : "collapse"}
            </button>
          </div>
        ))}
      </Card>
      <div className="relative h-[60svh] overflow-hidden rounded-xl border lg:h-auto">
        <div ref={box} className="absolute inset-0" />
        {failed && <p className="relative p-4">WebGL is unavailable here. Switch to 2D.</p>}
        <p className="pointer-events-none absolute bottom-2 left-3 text-xs text-muted-foreground">
          {mode === "3D" ? "Drag to rotate · scroll or pinch to zoom" : "Drag to pan · scroll or pinch to zoom"}
        </p>
      </div>
      <Card className="gap-0 overflow-auto p-4">
        {pageNode ? (<>
          <p className="text-sm font-medium">{titleOf(pageNode)}</p>
          <p className="text-xs text-muted-foreground">{pageNode}</p>
          {linkList("Links to", outgoing)}
          {linkList("Linked from", incoming)}
          <Button className="mt-4" onClick={() => onOpen(pageNode)}>Open page and history</Button>
        </>) : <p className="text-sm text-muted-foreground">Click a node to select it.</p>}
      </Card>
    </div>
  );
}
