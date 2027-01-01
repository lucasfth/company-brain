// Headless demo test: serves web/dist-demo and clicks through the flows.
// Needs Playwright: npm i --no-save playwright && npx playwright install chromium
import { chromium } from "playwright";
import assert from "node:assert/strict";
import { createServer } from "node:http";
import { readFileSync } from "node:fs";

const html = readFileSync(new URL("../dist-demo/index.html", import.meta.url));
const server = createServer((req, res) => {
  res.setHeader("Content-Type", "text/html");
  res.end(html);
});
await new Promise((r) => server.listen(45140, r));

const browser = await chromium.launch({ executablePath: process.env.CB_TEST_CHROMIUM || undefined });
const page = await browser.newPage();
const log = (...a) => console.log(...a);
const errors = [];
page.on("pageerror", (e) => errors.push(String(e)));

await page.goto("http://localhost:45140/");
await page.waitForSelector("[data-demo-banner]");
const openProposals = () => page.getByText("Proposals", { exact: true }).click();
const sharedDrafts = page.getByRole("region", { name: "Shared drafts" });
await openProposals();
await page.getByText("Edits waiting for review", { exact: true }).waitFor();
assert.equal(await sharedDrafts.count(), 0, "Admin must not see an unreleased draft");
await page.selectOption("[data-demo-user]", "jonas");
await openProposals();
const draft = sharedDrafts.getByLabel("Exact proposed text");
await draft.waitFor();
const exact = await draft.textContent();
assert.match(exact, /name the next person on call/);
assert.equal(await sharedDrafts.getByRole("button", { name: "Publish draft" }).count(), 0);
assert.equal(await sharedDrafts.getByRole("button", { name: "Open my source note" }).count(), 1);
await sharedDrafts.getByRole("button", { name: "Send for destination review" }).click();
await sharedDrafts.getByText("Waiting for destination review", { exact: true }).waitFor();
await page.selectOption("[data-demo-user]", "mira");
await openProposals();
await sharedDrafts.getByText("Destination review · ready to publish").waitFor();
assert.equal(await draft.textContent(), exact);
assert.equal(await sharedDrafts.getByRole("button", { name: "Open my source note" }).count(), 0);
assert.equal(await sharedDrafts.getByText("personal/jonas/notes.md", { exact: false }).count(), 0);
await sharedDrafts.getByRole("button", { name: "Publish draft" }).click();
await sharedDrafts.getByText("Draft published.").waitFor();
await draft.waitFor({ state: "detached" });
log("promotion UI: hidden before release, owner-only release, exact draft published by destination reviewer");
log("banner:", (await page.textContent("[data-demo-banner]")).trim().slice(0, 80));
log("no sign-in step (Pocket ID button count, expect 0):", await page.locator("text=Sign in with Pocket ID").count());
log("app shown, sidebar visible:", await page.locator("[data-page]").first().isVisible());

const pageList = async () => (await page.locator("[data-page]").allTextContents());
for (const shut = page.locator("[data-folder][aria-expanded=false]"); await shut.count();) await shut.first().click();
const miraPages = await pageList();
log("mira sidebar pages:", miraPages.length);
await page.locator("[data-page='company/eng/on-call-handoff.md']").click();
const [publishedTitle, publishedBody] = exact.split("\n\n");
await page.locator("article").getByRole("heading", { name: publishedTitle.slice(2), exact: true }).waitFor();
await page.locator("article").getByText(publishedBody, { exact: true }).waitFor();

// open a page from the sidebar
await page.click("[data-page='company/handbook/onboarding.md']");
await page.waitForSelector("article");
log("page header:", (await page.textContent("article p")).trim());

// edit and save as mira (write)
await page.click("[data-act='edit']");
await page.fill("textarea[aria-label='Markdown']", "# Onboarding\n\nAsk for a laptop.\nInstall the VPN client on day one.\nSee also [[deploys]] and [[vpn]].\n");
await page.fill("input[aria-label='Reason']", "add VPN step");
await page.click("[data-act='save']");
await page.waitForSelector("text=Saved as rev 2", { timeout: 5000 });
log("save: Saved as rev 2");

// a relative link with ".." opens the normalised path
await page.click("[data-act='edit']");
await page.fill("textarea[aria-label='Markdown']", "[up](../eng/deploys.md)");
await page.click("article a[data-href]");
await page.waitForSelector("text=company/eng/deploys.md · rev", { timeout: 5000 });
log("relative link: opened company/eng/deploys.md");
await page.click("[data-page='company/handbook/onboarding.md']");
await page.waitForSelector("[data-rev='2']");

// history: two revisions; select rev 1, see diff, restore
log("history entries:", await page.locator("[data-rev]").count());
await page.click("[data-rev='1']");
await page.waitForSelector("[data-act='restore']");
log("diff card shown for rev 1 vs latest:", (await page.textContent("article")).includes("Changes from rev 1 to rev 2"));
await page.click("[data-act='restore']");
await page.waitForTimeout(1000);
log("after restore, article text head:", (await page.textContent("article")).slice(0, 200));
log("after restore, err card:", await page.locator("article >> text=does not exist").count());

// switch demo user to jonas
await page.selectOption("[data-demo-user]", "jonas");
await page.waitForTimeout(500);
for (const shut = page.locator("[data-folder][aria-expanded=false]"); await shut.count();) await shut.first().click();
const jonasPages = await pageList();
log("jonas sidebar pages:", jonasPages.length, JSON.stringify(jonasPages));
log("jonas hidden personal/mira pages:", jonasPages.filter((p) => p.includes("Ideas") || p.includes("Todo")).length === 0);

// propose on a company/eng page as jonas
await page.click("[data-page='company/eng/deploys.md']");
await page.waitForSelector("article");
log("jonas level on deploys:", (await page.textContent("article p")).includes("you can propose"));
log("edit button label:", await page.locator("[data-act='edit']").textContent());
await page.click("[data-act='edit']");
await page.fill("textarea[aria-label='Markdown']", "# Deploys\n\nDeploy from main only. Check /healthz after every release.\nAnnounce deploys in #eng.\n");
await page.click("[data-act='save']");
await page.waitForSelector("text=Sent for review", { timeout: 5000 });
log("propose: Sent for review");

// proposals view as jonas lists his own proposal
await page.click("[data-nav='proposals']");
await page.waitForSelector("text=Waiting for review");
log("jonas sees his proposal:", (await page.textContent("body")).includes("company/eng/deploys.md"));
log("jonas has no Accept button:", await page.locator("[data-act='accept']").count());

// switch back to mira and accept it
await page.selectOption("[data-demo-user]", "mira");
await page.waitForTimeout(500);
await page.click("[data-nav='proposals']");
await page.waitForSelector("[data-hit]");
log("mira sees jonas proposal:", (await page.textContent("body")).includes("company/eng/deploys.md"));
await page.click("[data-hit]");
await page.waitForSelector("[data-act='accept']");
await page.click("[data-act='accept']");
await page.waitForSelector("text=Accepted", { timeout: 5000 });
log("accept: Accepted");

// search differs between users: "certificate" is only in personal/mira/todo.md
await page.fill("#q", "certificate");
await page.waitForTimeout(500);
log("mira search 'certificate' hits:", await page.locator("[data-hit]").count());
await page.selectOption("[data-demo-user]", "jonas");
await page.waitForTimeout(500);
await page.fill("#q", "certificate");
await page.waitForTimeout(500);
log("jonas search 'certificate' hits (expect 0):", await page.locator("[data-hit]").count());
await page.fill("#q", "tailnet");
await page.waitForTimeout(500);
log("jonas search 'tailnet' hits (vpn page, expect >=1):", await page.locator("[data-hit]").count());

// graph as jonas: fewer nodes than mira, 2D/3D buttons present
await page.click("[data-nav='graph']");
await page.waitForTimeout(800);
log("graph mode buttons:", await page.locator("[data-mode]").count());
log("graph canvas drawn:", await page.locator("canvas").count() > 0);

// reload resets everything
await page.reload();
await page.waitForSelector("[data-demo-banner]");
log("after reload, default user:", await page.inputValue("[data-demo-user]"));
log("after reload, top folders:", await page.locator("[data-folder]").count());

// activity: the demo simulates a read or write every few seconds
await page.click("[data-nav='graph']");
for (const m of ["2D", "3D"]) {
  await page.click(`[data-mode='${m}']`);
  await page.waitForTimeout(8000);
  await page.screenshot({ path: `${process.env.SHOTS ?? "/tmp"}/activity-${m}.png` });
  log(`activity ${m} errors:`, errors.length);
}
log("simulated label:", await page.locator("text=simulated in this demo").count());
log("page errors:", errors.length ? errors : "none");
await browser.close();
server.close();
