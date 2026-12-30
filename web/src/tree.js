// Folder tree built from the readable pages. Folder paths have no trailing slash.
export function buildTree(pages) {
  const root = { path: "", name: "", folders: new Map(), pages: [], count: 0 };
  for (const p of pages) {
    const parts = p.path.split("/");
    let dir = root;
    dir.count++;
    for (let i = 0; i < parts.length - 1; i++) {
      let next = dir.folders.get(parts[i]);
      if (!next) {
        next = { path: parts.slice(0, i + 1).join("/"), name: parts[i], folders: new Map(), pages: [], count: 0 };
        dir.folders.set(parts[i], next);
      }
      dir = next;
      dir.count++;
    }
    dir.pages.push(p);
  }
  return root;
}

export const subfolders = (dir) => [...dir.folders.values()].sort((a, b) => a.name.localeCompare(b.name));
export const ancestors = (path) => path.split("/").slice(0, -1).map((_, i, a) => a.slice(0, i + 1).join("/"));
