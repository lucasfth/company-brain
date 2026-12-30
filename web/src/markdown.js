// Minimal safe Markdown renderer: escapes all HTML, then applies a small
// subset (headings, bold, italic, code, wiki links, relative .md links,
// bullet lists, blockquotes). No raw HTML from page content is ever injected.
const esc = (s) => s.replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));

// resolve maps a wiki slug to a readable path; the app sets it from /pages.
let resolve = () => null;
export const setLinkResolver = (fn) => { resolve = fn; };

const inline = (s) => {
  let h = esc(s);
  h = h.replace(/`([^`]+)`/g, "<code>$1</code>");
  h = h.replace(/\*\*([^*]+)\*\*/g, "<strong>$1</strong>");
  h = h.replace(/\*([^*]+)\*/g, "<em>$1</em>");
  // [[wiki]] links resolve against known paths via the resolver.
  h = h.replace(/\[\[([\w./-]+)\]\]/g, (_, slug) => {
    const target = resolve(slug);
    if (target) return `<a tabindex="0" data-w="${esc(target)}">${esc(target.split("/").pop())}</a>`;
    return esc(slug);
  });
  // relative .md links become data-href links the app can navigate.
  h = h.replace(/\[([^\]]+)\]\(([^)\s]+\.md)\)/g, (_, text, href) => `<a data-href="${esc(href)}">${esc(text)}</a>`);
  return h;
};

// render converts Markdown text to safe HTML using the registered resolver.
export function render(text) {
  const lines = String(text || "").split("\n");
  const out = [];
  let list = false;
  const closeList = () => { if (list) { out.push("</ul>"); list = false; } };
  for (const line of lines) {
    if (/^#{1,6} /.test(line)) {
      closeList();
      const n = line.match(/^#+/)[0].length;
      out.push(`<h${n}>${inline(line.replace(/^#+ +/, ""))}</h${n}>`);
    } else if (/^[-*] /.test(line)) {
      if (!list) { out.push("<ul>"); list = true; }
      out.push(`<li>${inline(line.replace(/^[-*] +/, ""))}</li>`);
    } else if (/^> /.test(line)) {
      closeList();
      out.push(`<blockquote>${inline(line.replace(/^> +/, ""))}</blockquote>`);
    } else if (line.trim() === "") {
      closeList();
    } else {
      closeList();
      out.push(`<p>${inline(line)}</p>`);
    }
  }
  closeList();
  return out.join("");
}
