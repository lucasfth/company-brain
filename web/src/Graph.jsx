import { useEffect, useRef, useState } from "react";
import ForceGraph2D from "force-graph";
import ForceGraph3D from "3d-force-graph";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { docs, folder, links, md, readable, title } from "./data";

const palette = ["#8839ef", "#1e66f5", "#179299", "#40a02b", "#df8e1d", "#e64553"];
const colorOf = (f) => palette[["company/eng", "company/it", "company/handbook", "personal/alice", "personal/bob"].indexOf(f)] ?? palette[5];

export default function Graph({ user, dark, onOpen }) {
  const box = useRef(null), fg = useRef(null), sel = useRef(null), find = useRef("");
  const [mode, setMode] = useState(() => (document.createElement("canvas").getContext("webgl2") ? "3D" : "2D"));
  const [off, setOff] = useState([]);
  const [collapsed, setCollapsed] = useState([]);
  const [picked, setPicked] = useState(null);
  const [q, setQ] = useState("");
  const [failed, setFailed] = useState(false);
  const paths = readable(user);
  const folders = [...new Set(paths.map(folder))];
  sel.current = picked; find.current = q.toLowerCase();

  const fit = (g = fg.current) => { if (!g) return; g.zoomToFit(mode === "3D" ? 0 : 400, 30); if (mode === "3D") { const c = g.camera().position; g.cameraPosition({ x: c.x * 0.6, y: c.y * 0.6, z: c.z * 0.6 }, { x: 0, y: 0, z: 0 }, 500); } };

  useEffect(() => {
    const visible = paths.filter((p) => !off.includes(folder(p)));
    const id = (p) => (collapsed.includes(folder(p)) ? folder(p) : p);
    const nodes = [...new Map(visible.map((p) => [id(p), { id: id(p), name: id(p) === p ? title(p) : `${folder(p)} (${visible.filter((x) => folder(x) === folder(p)).length})`, f: folder(p), size: id(p) === p ? 2 + links(user, p).length : 14 }])).values()];
    const edges = [...new Set(visible.flatMap((p) => links(user, p).filter((t) => visible.includes(t) && id(p) !== id(t)).map((t) => `${id(p)}|${id(t)}`)))].map((e) => { const [source, target] = e.split("|"); return { source, target }; });
    const el = box.current;
    el.innerHTML = "";
    const lit = (n) => !find.current || n.name.toLowerCase().includes(find.current);
    let g;
    try {
      g = mode === "3D" ? new ForceGraph3D(el, { controlType: "orbit" }) : new ForceGraph2D(el);
    } catch { setFailed(true); return; }
    setFailed(false);
    g.width(el.clientWidth).height(el.clientHeight).backgroundColor(dark ? "#181825" : "#e6e9ef")
      .nodeLabel("name").nodeVal("size").linkColor(() => (dark ? "#6c7086" : "#8c8fa1"))
      .onNodeClick((n) => { setPicked(n.id); if (mode === "2D") { g.centerAt(n.x, n.y, 500); } else { const r = 1 + 120 / Math.hypot(n.x || 1, n.y || 1, n.z || 1); g.cameraPosition({ x: n.x * r, y: n.y * r, z: n.z * r }, n, 700); } });
    if (mode === "3D") g.nodeColor((n) => (n.id === sel.current ? "#fe640b" : lit(n) ? colorOf(n.f) : "#777777")).nodeOpacity(0.95).linkOpacity(0.55).showNavInfo(false);
    else g.nodeCanvasObject((n, ctx, k) => {
      const r = Math.sqrt(n.size) * 2;
      ctx.globalAlpha = lit(n) ? 1 : 0.2; ctx.fillStyle = n.id === sel.current ? "#fe640b" : colorOf(n.f);
      ctx.beginPath(); ctx.arc(n.x, n.y, r, 0, 7); ctx.fill();
      ctx.font = `${11 / k}px system-ui`; ctx.textAlign = "center"; ctx.fillStyle = dark ? "#cdd6f4" : "#4c4f69"; ctx.fillText(n.name, n.x, n.y + r + 11 / k); ctx.globalAlpha = 1;
    }).autoPauseRedraw(false);
    g.graphData({ nodes, links: edges });
    let fitted = false;
    g.cooldownTicks(120).onEngineStop(() => { if (!fitted) { fitted = true; fit(g); } });
    fg.current = g; window.__graph = g;
    const ro = new ResizeObserver(() => g.width(el.clientWidth).height(el.clientHeight));
    ro.observe(el);
    return () => { ro.disconnect(); g._destructor(); el.innerHTML = ""; };
  }, [mode, user, dark, off.join(), collapsed.join()]);

  useEffect(() => { if (mode === "3D" && fg.current) fg.current.refresh(); }, [q, picked]);

  const toggle = (list, set, f) => set(list.includes(f) ? list.filter((x) => x !== f) : [...list, f]);
  const page = picked && paths.includes(picked) ? picked : null;
  const incoming = page ? paths.filter((p) => links(user, p).includes(page)) : [];
  const linkList = (label, list) => (<div><p className="mt-3 text-xs font-semibold text-muted-foreground uppercase">{label}</p>{list.map((p) => <button key={p} className="block text-sm text-primary" onClick={() => setPicked(p)}>{title(p)}</button>)}</div>);

  return (
    <div className="grid min-h-0 flex-1 grid-cols-1 gap-3 p-3 lg:grid-cols-[220px_minmax(0,1fr)_260px]">
      <Card className="gap-2 p-3">
        <Input aria-label="Find in graph" placeholder="Find a node" value={q} onChange={(e) => setQ(e.target.value)} />
        <div className="flex gap-2">
          {["2D", "3D"].map((m) => <Button key={m} data-mode={m} size="sm" variant={mode === m ? "default" : "outline"} className="flex-1" onClick={() => setMode(m)}>{m}</Button>)}
          <Button size="sm" variant="outline" onClick={() => fit()}>Fit</Button>
        </div>
        {folders.map((f) => (
          <div key={f} className="flex items-center gap-2 text-sm">
            <input type="checkbox" aria-label={`Show ${f}`} checked={!off.includes(f)} onChange={() => toggle(off, setOff, f)} />
            <span className="size-2.5 shrink-0 rounded-full" style={{ background: colorOf(f) }} />
            <span className="truncate">{f}</span>
            <button data-collapse={f} className="ml-auto text-xs text-primary" onClick={() => toggle(collapsed, setCollapsed, f)}>{collapsed.includes(f) ? "expand" : "collapse"}</button>
          </div>
        ))}
      </Card>
      <div className="relative h-[60svh] overflow-hidden rounded-xl border lg:h-auto">
        <div ref={box} className="absolute inset-0" />
        {failed && <p className="relative p-4">3D needs WebGL, which is unavailable here. Switch to 2D.</p>}
        <p className="pointer-events-none absolute bottom-2 left-3 text-xs text-muted-foreground">{mode === "3D" ? "Drag to rotate · scroll or pinch to zoom" : "Drag to pan · scroll or pinch to zoom"}</p>
      </div>
      <Card className="gap-0 overflow-auto p-4">
        {page ? (<>
          <div className="md text-sm" dangerouslySetInnerHTML={{ __html: md(user, docs[page].at(-1).text.split("\n## ")[0]) }} />
          {linkList("Links to", links(user, page))}
          {linkList("Linked from", incoming)}
          <Button className="mt-4" onClick={() => onOpen(page)}>Open page and history</Button>
        </>) : <p className="text-sm text-muted-foreground">Click a node to preview it.</p>}
      </Card>
    </div>
  );
}
