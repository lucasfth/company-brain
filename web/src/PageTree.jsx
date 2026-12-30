import { useEffect, useState } from "react";
import { ChevronRight, FileText, Folder } from "lucide-react";
import { ancestors, subfolders } from "./tree";

const PAGE_LIMIT = 100;
const row = "flex w-full items-center gap-1.5 rounded-md py-1 pr-2 text-left text-sm hover:bg-sidebar-accent";

export default function Tree({ root, current, onOpen }) {
  const [open, setOpen] = useState(() => new Set(["company", "personal"]));
  const [all, setAll] = useState(() => new Set());

  useEffect(() => {
    if (current) setOpen((s) => new Set([...s, ...ancestors(current)]));
  }, [current]);

  const toggle = (path) => setOpen((s) => {
    const next = new Set(s);
    if (!next.delete(path)) next.add(path);
    return next;
  });

  const level = (dir, depth) => {
    const pad = { paddingLeft: 8 + depth * 12 };
    const pages = [...dir.pages].sort((a, b) => a.title.localeCompare(b.title));
    // the open page stays listed even past the limit
    const shown = all.has(dir.path) ? pages : pages.filter((p, i) => i < PAGE_LIMIT || p.path === current);
    return (
      <>
        {subfolders(dir).map((f) => (
          <div key={f.path}>
            <button className={row} style={pad} data-folder={f.path} aria-expanded={open.has(f.path)} title={f.path} onClick={() => toggle(f.path)}>
              <ChevronRight className={`size-3.5 shrink-0 ${open.has(f.path) ? "rotate-90" : ""}`} />
              <Folder className="size-3.5 shrink-0 text-muted-foreground" />
              <span className="truncate">{f.name}</span>
              <span className="ml-auto text-xs text-muted-foreground tabular-nums">{f.count}</span>
            </button>
            {open.has(f.path) && level(f, depth + 1)}
          </div>
        ))}
        {shown.map((p) => (
          <button key={p.path} className={`${row} ${current === p.path ? "bg-sidebar-accent font-medium" : ""}`} style={{ paddingLeft: pad.paddingLeft + 20 }} data-page={p.path} title={p.title} onClick={() => onOpen(p.path)}>
            <FileText className="size-3.5 shrink-0 text-muted-foreground" />
            <span className="truncate">{p.title}</span>
          </button>
        ))}
        {pages.length > shown.length && (
          <button className={`${row} text-primary`} style={{ paddingLeft: pad.paddingLeft + 20 }} onClick={() => setAll((s) => new Set([...s, dir.path]))}>
            Show {pages.length - shown.length} more
          </button>
        )}
      </>
    );
  };

  return <div className="px-2 pb-4">{level(root, 0)}</div>;
}
