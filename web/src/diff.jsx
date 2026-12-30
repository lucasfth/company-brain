// Line-level LCS diff, kept from the preview. Inputs are plain strings.
export function diff(a, b) {
  a = String(a || "").split("\n");
  b = String(b || "").split("\n");
  const L = Array.from({ length: a.length + 1 }, () => Array(b.length + 1).fill(0));
  for (let i = a.length - 1; i >= 0; i--)
    for (let j = b.length - 1; j >= 0; j--)
      L[i][j] = a[i] === b[j] ? L[i + 1][j + 1] + 1 : Math.max(L[i + 1][j], L[i][j + 1]);
  const o = [];
  for (let i = 0, j = 0; i < a.length || j < b.length;) {
    if (i < a.length && j < b.length && a[i] === b[j]) { o.push([" ", a[i]]); i++; j++; }
    else if (j < b.length && (i === a.length || L[i][j + 1] >= L[i + 1][j])) o.push(["+", b[j++]]);
    else o.push(["-", a[i++]]);
  }
  return o;
}

export function DiffView({ a, b }) {
  return (
    <pre className="my-2 overflow-auto rounded-lg border bg-card p-2 text-sm whitespace-pre-wrap">
      {diff(a, b).map(([s, t], i) => (
        <div key={i} data-d={s} className={s === "+" ? "bg-green-500/20" : s === "-" ? "bg-red-500/20" : ""}>
          {s} {t}
        </div>
      ))}
    </pre>
  );
}
