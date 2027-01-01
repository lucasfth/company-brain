// Client for the /api/web/ contract (docs/web-api.md). Same-origin, cookie
// session. Every mutation sends the CSRF token from /me.
const BASE = "/api/web";

export class ApiError extends Error {
  constructor(status, message) {
    super(message);
    this.status = status;
  }
}

let csrfToken = null;

// setCsrf stores the token returned by /me for later POSTs.
export function setCsrf(token) {
  csrfToken = token;
}

async function request(method, path, body) {
  const headers = { "Content-Type": "application/json" };
  if (method !== "GET") headers["X-CSRF-Token"] = csrfToken ?? "";
  const res = await fetch(BASE + path, {
    method,
    headers,
    credentials: "same-origin",
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  if (res.status === 401) throw new ApiError(401, "Sign in required");
  let data = null;
  try {
    data = await res.json();
  } catch {
    /* empty body */
  }
  if (!res.ok) {
    const msg = (data && data.error) || `Request failed (${res.status})`;
    const err = new ApiError(res.status, msg);
    if (res.status === 409 && data && data.current_rev !== undefined) err.currentRev = data.current_rev;
    throw err;
  }
  return data;
}

export const getMe = () => request("GET", "/me");
export const getPages = () => request("GET", "/pages");
export const getPage = (path, rev) => request("GET", `/page?path=${encodeURIComponent(path)}${rev ? `&rev=${rev}` : ""}`);
export const getHistory = (path) => request("GET", `/history?path=${encodeURIComponent(path)}`);
export const search = (q, folder) => request("GET", `/search?q=${encodeURIComponent(q)}${folder ? `&folder=${encodeURIComponent(folder)}` : ""}`);
export const getGraph = () => request("GET", "/graph");
export const getActivity = (after) => request("GET", `/activity?after=${after}`);
export const simulatedActivity = false;
export const writePage = (path, content, expectedRev, reason) => request("POST", "/page", { path, content, expected_rev: expectedRev, reason });
export const getProposals = () => request("GET", "/proposals");
export const decideProposal = (id, accept, note) => request("POST", "/proposals/decide", { id, accept, note });
export const releaseProposal = (id) => request("POST", "/proposals/decide", { id, release: true });
export const logout = () => fetch("/auth/logout", { method: "POST", credentials: "same-origin" });
