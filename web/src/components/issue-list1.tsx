// Adapted from shadcnblocks Issue List 1 (free block)
import { Button } from "@/components/ui/button";

export function IssueList1({ heading, items, filters, filter, onFilter, onOpen }) {
  return (
    <div className="flex min-w-0 flex-col">
      <header className="flex h-12 items-center gap-3 border-b px-4">
        <h1 className="truncate text-sm font-medium">{heading}</h1>
        <span className="rounded-md bg-muted px-1.5 py-0.5 text-xs text-muted-foreground">{items.length}</span>
      </header>
      {filters.length > 0 && (
        <div className="flex gap-2 overflow-x-auto border-b px-4 py-2">
          {filters.map((f) => (
            <Button key={f} size="sm" variant={filter === f ? "default" : "outline"} className="h-7" onClick={() => onFilter(f)}>
              {f}
            </Button>
          ))}
        </div>
      )}
      <ul className="divide-y">
        {items.map((i) => (
          <li key={i.path}>
            <button data-hit={i.path} onClick={() => onOpen(i.path)} className="grid w-full gap-1 px-4 py-3 text-left hover:bg-muted">
              <span className="text-sm font-medium">{i.title}</span>
              <span className="text-xs text-muted-foreground">{i.path}</span>
              {i.snippet && <span className="truncate text-sm">{i.snippet}</span>}
            </button>
          </li>
        ))}
      </ul>
    </div>
  );
}
