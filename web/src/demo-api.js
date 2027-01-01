// In-browser mock of the /api/web contract (docs/web-api.md) for the static
// demo build. State lives in memory only; a reload resets it. Two sample
// users have different permissions so hidden pages visibly differ.
//
// This module replaces src/api.js at build time (npm run build:demo) and is
// never part of the real build.

export class ApiError extends Error {
  constructor(status, message) {
    super(message);
    this.status = status;
    if (status === 409) this.currentRev = message.currentRev;
  }
}

let csrfToken = null;
export function setCsrf(token) { csrfToken = token; }

// --- sample company (invented; no real names, companies, domains or hosts) ---

const now = () => new Date().toISOString();
const iso = (daysAgo) => new Date(Date.now() - daysAgo * 86400000).toISOString();

// docs: path -> versions (oldest first). content is markdown.
const docs = new Map();
const addDoc = (path, author, content, daysAgo) => {
  docs.set(path, [{ rev: 1, author, content, reason: "first draft", approved_by: "", valid_from: iso(daysAgo), valid_to: null }]);
};

addDoc("company/handbook/welcome.md", "mira", "# Welcome\n\nStart here. Read [[onboarding]] next.\n", 30);
addDoc("company/handbook/onboarding.md", "mira", "# Onboarding\n\nAsk for a laptop.\nSee also [[deploys]] and [[vpn]].\n", 30);
addDoc("company/eng/deploys.md", "mira", "# Deploys\n\nDeploy from main only. Check /healthz after every release.\nSee also [[rollback]] and [[incidents]].\n", 28);
addDoc("company/eng/rollback.md", "mira", "# Rollback\n\nRedeploy the previous image.\nSee also [[incidents]] and [[backups]].\n", 28);
addDoc("company/eng/incidents.md", "mira", "# Incidents\n\nWrite what happened, then why.\n", 26);
addDoc("company/eng/backups.md", "mira", "# Backups\n\nNightly database dumps. Test restores monthly.\n", 26);
addDoc("company/eng/secrets.md", "mira", "# Secrets\n\nSecrets live in the vault, never in the repo.\n", 20);
addDoc("company/it/vpn.md", "mira", "# VPN\n\nUse the tailnet for internal services.\n", 24);
addDoc("company/it/laptops.md", "mira", "# Laptops\n\nDisk encryption is required.\n", 24);
addDoc("company/handbook/expenses.md", "jonas", "# Expenses\n\nSend receipts within 30 days.\n", 22);
addDoc("company/handbook/holidays.md", "jonas", "# Holidays\n\nBook time off two weeks ahead.\n", 22);
addDoc("personal/mira/ideas.md", "mira", "# Ideas\n\nTry a 3D graph. See [[search-design]].\n", 10);
addDoc("personal/mira/todo.md", "mira", "# Todo\n\nRenew the certificate.\n", 10);
addDoc("personal/jonas/notes.md", "jonas", "# Notes\n\nTalk about on-call load.\n", 9);
// a second version so history, diff and restore have something to show
docs.get("company/eng/deploys.md").push({ rev: 2, author: "mira", content: "# Deploys\n\nDeploy from main only. Check /healthz after every release.\nAnnounce deploys in #eng.\nSee also [[rollback]] and [[incidents]].\n", reason: "add deploy announcements", approved_by: "mira", valid_from: iso(5), valid_to: null });

// proposals: id -> {path, proposer, base_rev, reason, content, status}
const proposals = new Map();
let nextProposalId = 2;
const sharedDraft = {
  id: 1, owner: "jonas", source: "personal/jonas/notes.md", sourceRev: 1,
  path: "company/eng/on-call-handoff.md", content: "# On-call handoff\n\nLink the latest incident notes and name the next person on call.",
  state: "private", created_at: now(),
};

// --- permissions ---
// mira is an admin (read+write everywhere). jonas can read company/, propose
// on company/eng/, and write his own personal folder. Everything else is
// hidden for jonas: pages, search hits and graph nodes all differ.
const users = {
  mira: { name: "mira", admin: true, csrf: "csrf-mira" },
  jonas: { name: "jonas", admin: false, csrf: "csrf-jonas" },
};
let currentUser = "mira";

const levelFor = (user, path) => {
  if (user === "mira") return "write";
  if (path.startsWith("personal/jonas/")) return "write";
  if (path.startsWith("personal/")) return null; // other people's folders hidden
  if (path.startsWith("company/eng/")) return "propose";
  if (path.startsWith("company/")) return "read";
  return null;
};

// the set of pages a user can read
const readable = (user) => [...docs.keys()].filter((p) => levelFor(user, p)).sort();

// --- helpers ---

const fail = (status, message, extra) => {
  const e = new ApiError(status, message);
  if (extra) Object.assign(e, extra);
  throw e;
};

const requireCsrf = () => {
  if (csrfToken !== users[currentUser].csrf) fail(403, "bad csrf token");
};

const titleOf = (content) => {
  const m = content.match(/^#\s+(.+)$/m);
  return m ? m[1].trim() : "Untitled";
};

// linksIn mirrors the server: [[wiki]] and relative .md links resolved
// against the source page's folder; missing targets omitted.
const linksIn = (fromPath, content, user) => {
  const dir = fromPath.slice(0, fromPath.lastIndexOf("/") + 1);
  const out = [];
  const push = (target, wiki) => {
    let t = target.trim();
    if (!t) return;
    if (!t.startsWith("/")) t = dir + t;
    if (!t.endsWith(".md")) t += ".md";
    t = t.replace(/\/+/g, "/");
    if (!docs.has(t) && wiki && !target.includes("/")) {
      // a bare [[name]] matches the only readable page of that name
      const name = t.slice(t.lastIndexOf("/") + 1);
      const same = [...docs.keys()].filter((p) => p.slice(p.lastIndexOf("/") + 1) === name && levelFor(user, p));
      if (same.length === 1) t = same[0];
    }
    if (docs.has(t)) out.push(t);
  };
  for (const line of content.split("\n")) {
    for (const m of line.matchAll(/\[\[([\w./|-]+)\]\]/g)) push(m[1].split("|")[0], true);
    for (const m of line.matchAll(/\]\(([^)\s]+\.md)(?:#[^)]*)?\)/g)) {
      if (!m[1].startsWith("/")) push(m[1]);
    }
  }
  return out;
};

// keyword search over readable documents, newest-first ranking by hits
const searchDocs = (q, folder) => {
  const needle = q.toLowerCase();
  const hits = [];
  for (const path of readable(currentUser)) {
    if (folder && !path.startsWith(folder.endsWith("/") ? folder : folder + "/")) continue;
    const versions = docs.get(path);
    const latest = versions[versions.length - 1];
    const text = latest.content;
    const i = text.toLowerCase().indexOf(needle);
    if (i < 0) continue;
    const start = Math.max(0, i - 30);
    hits.push({
      path, vault: "", title: titleOf(text), rev: latest.rev,
      updated_at: latest.valid_from, archived: false,
      score: 1, snippet: text.slice(start, start + 110),
    });
  }
  return hits.sort((a, b) => b.updated_at.localeCompare(a.updated_at)).slice(0, 10);
};

// --- the contract ---

export function getMe() {
  const u = users[currentUser];
  return Promise.resolve({ name: u.name, admin: u.admin, csrf: u.csrf });
}

export function getPages() {
  return Promise.resolve({
    pages: readable(currentUser).map((path) => {
      const versions = docs.get(path);
      const latest = versions[versions.length - 1];
      return { path, title: titleOf(latest.content), rev: latest.rev, updated_at: latest.valid_from, can: levelFor(currentUser, path) ?? "read" };
    }),
  });
}

export function getPage(path, rev) {
  const versions = docs.get(path);
  if (!versions || !levelFor(currentUser, path)) return Promise.reject(new ApiError(404, "not found"));
  const v = rev ? versions.find((x) => x.rev === Number(rev)) : versions[versions.length - 1];
  if (!v) return Promise.reject(new ApiError(404, "not found"));
  return Promise.resolve({
    path, vault: "", title: titleOf(v.content), rev: v.rev, current_rev: versions[versions.length - 1].rev,
    sha256: "", valid_from: v.valid_from, valid_to: v.valid_to ?? undefined, archived: false,
    content: v.content, can: levelFor(currentUser, path) ?? "read",
  });
}

export function getHistory(path) {
  const versions = docs.get(path);
  if (!versions || !levelFor(currentUser, path)) return Promise.reject(new ApiError(404, "not found"));
  return Promise.resolve({
    revisions: [...versions].reverse().map((v) => ({
      rev: v.rev, sha256: "", author: v.author, approved_by: v.approved_by || undefined,
      reason: v.reason || undefined, valid_from: v.valid_from, valid_to: v.valid_to ?? undefined,
    })),
  });
}

export function search(q, folder) {
  return Promise.resolve({ hits: searchDocs(q, folder) });
}

export function getGraph() {
  const paths = readable(currentUser);
  const nodes = paths.map((path) => {
    const versions = docs.get(path);
    const latest = versions[versions.length - 1];
    return { path, title: titleOf(latest.content), tags: [] };
  });
  const links = [];
  const seen = new Set();
  for (const path of paths) {
    const versions = docs.get(path);
    for (const target of linksIn(path, versions[versions.length - 1].content, currentUser)) {
      const key = path + "\u0000" + target;
      if (!seen.has(key)) { seen.add(key); links.push({ source: path, target }); }
    }
  }
  return Promise.resolve({ nodes, links });
}

// The demo has no other users, so reads and writes are made up (and labelled so).
export const simulatedActivity = true;
let tick = 0;
export function getActivity(after) {
  const paths = readable(currentUser);
  const events = after < 0 ? [] : [{ id: tick + 1, kind: ++tick % 3 ? "read" : "write", path: paths[(tick * 7) % paths.length] }];
  return Promise.resolve({ events, cursor: tick });
}

export function writePage(path, content, expectedRev, reason) {
  requireCsrf();
  const level = levelFor(currentUser, path);
  if (!level) return Promise.reject(new ApiError(404, "not found"));
  let versions = docs.get(path);
  if (!versions) {
    if (Number(expectedRev) !== 0) return Promise.reject(new ApiError(409, "current rev is 0", { currentRev: 0 }));
    versions = [];
    docs.set(path, versions);
  }
  const current = versions[versions.length - 1];
  // expected_rev may be omitted (undefined) to skip the check, or 0 for a
  // new document; any other mismatch is a conflict carrying current_rev.
  if (expectedRev !== null && expectedRev !== undefined && Number(expectedRev) !== current.rev) {
    return Promise.reject(new ApiError(409, `conflict: current rev is ${current.rev}`, { currentRev: current.rev }));
  }
  if (level === "propose") {
    const id = nextProposalId++;
    proposals.set(id, { id, path, proposer: users[currentUser].name, base_rev: current.rev, reason: reason || "", content, status: "open", created_at: now() });
    return Promise.resolve({ status: "proposed", path, proposal_id: id });
  }
  const rev = current.rev + 1;
  versions.push({ rev, author: users[currentUser].name, content, reason: reason || "", approved_by: users[currentUser].name, valid_from: now(), valid_to: null });
  return Promise.resolve({ status: "written", path, rev });
}

export function getProposals() {
  const out = [];
  const p = sharedDraft;
  if (docs.get(p.source)?.at(-1)?.rev === p.sourceRev && ["private", "released"].includes(p.state)) {
    const owner = currentUser === p.owner;
    if (owner || (p.state === "released" && levelFor(currentUser, p.path) === "write")) {
      out.push({ id: p.id, path: p.path, content: p.content, proposer: "Dreamer", created_at: p.created_at,
        stage: owner ? "source_review" : "destination_review", source_path: owner ? p.source : undefined, can_release: owner && p.state === "private",
        can_decide: !owner, can_withdraw: owner });
    }
  }
  for (const p of proposals.values()) {
    if (p.status !== "open") continue;
    const level = levelFor(currentUser, p.path);
    if (!level) continue; // hidden page hides its proposals
    if (p.proposer !== users[currentUser].name && level !== "write") continue;
    out.push({
      id: p.id, path: p.path, vault: "", base_rev: p.base_rev, proposer: p.proposer,
      reason: p.reason || undefined, status: p.status, created_at: p.created_at, content: p.content,
      can_decide: level === "write", can_withdraw: p.proposer === users[currentUser].name,
    });
  }
  return Promise.resolve({ proposals: out });
}

export async function releaseProposal(id) {
  requireCsrf();
  const p = sharedDraft;
  if (id !== p.id || currentUser !== p.owner || p.state !== "private") fail(404, "not found");
  if (docs.get(p.source)?.at(-1)?.rev !== p.sourceRev) fail(409, "source changed");
  p.state = "released";
  return { status: "released" };
}

export async function decideProposal(id, accept, note) {
  requireCsrf();
  if (id === sharedDraft.id) {
    const p = sharedDraft;
    const owner = currentUser === p.owner;
    if (!((owner && ["private", "released"].includes(p.state)) || (!owner && p.state === "released" && levelFor(currentUser, p.path) === "write"))) fail(404, "not found");
    if (owner && accept) fail(403, "denied");
    if (accept && (docs.has(p.path) || docs.get(p.source)?.at(-1)?.rev !== p.sourceRev)) fail(409, "draft is stale");
    p.state = accept ? "accepted" : owner ? "withdrawn" : "rejected";
    if (accept) {
      addDoc(p.path, "Dreamer", p.content, 0);
      Object.assign(docs.get(p.path)[0], { approved_by: users[currentUser].name, reason: "approved shared draft" });
    }
    return { status: p.state, path: p.path };
  }
  const p = proposals.get(id);
  if (!p) return Promise.reject(new ApiError(404, "not found"));
  const level = levelFor(currentUser, p.path);
  if (accept && level !== "write") return Promise.reject(new ApiError(403, "denied"));
  p.status = accept ? "accepted" : "rejected";
  if (accept) {
    const versions = docs.get(p.path);
    const rev = versions[versions.length - 1].rev + 1;
    versions.push({ rev, author: p.proposer, content: p.content, reason: p.reason || "accepted proposal", approved_by: users[currentUser].name, valid_from: now(), valid_to: null });
    return Promise.resolve({ status: "written", path: p.path, rev, proposal_id: p.id });
  }
  return Promise.resolve({ status: "proposed", path: p.path, proposal_id: p.id });
}

export function logout() {
  return Promise.resolve();
}

// --- demo-only helpers (used by the demo banner and user switcher) ---

export const demoUsers = Object.keys(users);
export function setDemoUser(name) {
  if (users[name]) currentUser = name;
}
export function getDemoUser() {
  return currentUser;
}
export function resetDemo() {
  location.reload();
}
