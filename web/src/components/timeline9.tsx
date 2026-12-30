// Adapted from shadcnblocks Timeline 9 (free block)
import { Separator } from "@/components/ui/separator";

export function Timeline9({ entries, selected, onSelect }) {
  return (
    <div className="relative">
      <Separator orientation="vertical" className="absolute top-4 left-2" />
      {entries.map((e) => (
        <button
          key={e.rev}
          data-rev={e.rev}
          onClick={() => onSelect(e.rev)}
          className={`relative mb-2 block w-full rounded-lg py-2 pr-2 pl-8 text-left hover:bg-accent ${selected === e.rev ? "bg-accent" : ""}`}
        >
          <span className={`absolute top-3.5 left-0 size-4 rounded-full ${selected === e.rev ? "bg-primary" : "bg-muted-foreground"}`} />
          <span className="block text-sm font-semibold">rev {e.rev}{e.author ? ` · ${e.author}` : ""}</span>
          <span className="block text-xs text-muted-foreground">
            {e.reason}
            {e.approved_by ? ` · approved by ${e.approved_by}` : ""}
          </span>
        </button>
      ))}
    </div>
  );
}
