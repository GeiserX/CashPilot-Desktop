// Run after Vite builds the frontend with CHROME_BIN set:
// npm run test:dom
// CHROME_BIN=/path/to/chrome node scripts/onboarding_scroll_dom_check.mjs [dist]
//
// The real app in Chromium, with the Wails bindings stubbed, walks first run to
// the sign-up step, scrolls down the provider list, and leaves with Continue or
// Skip. The runtime step must open at the top of the page, not where the
// provider list was scrolled to. Then it scrolls the runtime step and opens the
// dashboard, which must also open at the top.
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { mkdtempSync, readFileSync, readdirSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { pathToFileURL } from "node:url";

const [dist = "dist"] = process.argv.slice(2);
assert.ok(process.env.CHROME_BIN, "Set CHROME_BIN to your Chromium executable.");

function checkOnboardingScroll(leaveBy) {
  const service = (n) => ({
    slug: "svc" + n, name: "Service " + n, category: "bandwidth", status: "active",
    signupUrl: "https://example.com/signup/" + n, website: "https://example.com/" + n,
    requiresAccount: true, docker: { image: "fixture/svc" + n + ":1", env: [] },
  });
  const state = {
    config: { mode: "", firstRunComplete: false },
    runtime: { kind: "existing-docker", available: true, reason: "running", message: "Docker's engine answered.", nativeAvailable: false, nativeServices: [] },
    notifications: [],
    guides: [],
    services: Array.from({ length: 40 }, (_, i) => service(i + 1)),
    deployments: [],
    workerTargets: [],
  };
  window.runtime = { EventsOnMultiple() {}, BrowserOpenURL() {} };
  // Headless --dump-dom never paints, so animation frames never run. The app
  // resets the scroll in the next frame; run frames as timers here.
  window.requestAnimationFrame = (fn) => setTimeout(() => fn(performance.now()), 0);
  window.go = { main: { App: new Proxy({
    async GetAppState() { return structuredClone(state); },
    async StartAsLead() { state.config.mode = "lead"; },
    async CompleteOnboarding() { state.config.firstRunComplete = true; },
    async HostCheck() { return { facts: { supported: false }, runtime: state.runtime, runtimeNotice: null, steps: [] }; },
  }, { get: (app, name) => async (...args) => app[name]?.(...args) ?? null }) } };

  const q = (selector) => document.querySelector(selector);
  const pause = () => new Promise((resolve) => setTimeout(resolve, 10));
  async function until(predicate, description) {
    for (let i = 0; i < 200; i++) {
      if (predicate()) return;
      await pause();
    }
    throw Error("Waiting for " + description);
  }

  async function run() {
    await until(() => q("#get-started"), "welcome");
    q("#get-started").click();
    await until(() => q('[data-mode-choice="lead"]'), "mode step");
    q('[data-mode-choice="lead"]').click();
    await until(() => q("#providers-continue"), "providers step");
    // Room below the list, so the page can scroll however long the step is.
    document.body.style.paddingBottom = "4000px";
    window.scrollTo(0, 1500);
    await pause();
    const scrolled = window.scrollY > 0;
    q(leaveBy === "skip" ? "#providers-skip" : "#providers-continue").click();
    await until(() => q("#runtime-card-slot"), "runtime step");
    for (let i = 0; i < 10; i++) await pause();
    const runtimeStep = !!q("#runtime-card-slot");
    const atTop = window.scrollY === 0;
    await until(() => q("#continue-btn:not([disabled])"), "open dashboard button");
    window.scrollTo(0, 1500);
    await pause();
    const runtimeScrolled = window.scrollY > 0;
    q("#continue-btn").click();
    await until(() => !q("#runtime-card-slot"), "dashboard");
    for (let i = 0; i < 10; i++) await pause();
    return { scrolled, runtimeStep, atTop, runtimeScrolled, dashboardAtTop: window.scrollY === 0 };
  }

  document.addEventListener("DOMContentLoaded", async () => {
    try {
      document.querySelector("#result").textContent = JSON.stringify(await run());
    } catch (error) {
      document.querySelector("#result").textContent = JSON.stringify({ error: String(error) });
    }
  });
}

const expected = { scrolled: true, runtimeStep: true, atTop: true, runtimeScrolled: true, dashboardAtTop: true };

const index = readFileSync(join(dist, "index.html"), "utf8");
const [, asset] = index.match(/src="\/(assets\/[^"]+\.js)"/);
const bundle = readFileSync(join(dist, asset), "utf8");
const css = readdirSync(join(dist, "assets")).filter((name) => name.endsWith(".css"))
  .map((name) => readFileSync(join(dist, "assets", name), "utf8")).join("\n");
let failed = false;
for (const leaveBy of ["continue", "skip"]) {
  const temp = mkdtempSync(join(tmpdir(), "cashpilot-onboarding-scroll-"));
  try {
    const page = join(temp, "test.html");
    writeFileSync(page, `<!doctype html><style>${css}</style><div id="app"></div><pre id="result"></pre>
      <script>(${checkOnboardingScroll})(${JSON.stringify(leaveBy)})</script>
      <script type="module">${bundle.replaceAll("</script", "<\\/script")}</script>`);
    const html = execFileSync(process.env.CHROME_BIN, [
      "--headless", "--disable-background-networking", "--no-first-run",
      "--user-data-dir=" + join(temp, "profile"), "--virtual-time-budget=20000",
      "--dump-dom", pathToFileURL(page).href,
    ], { encoding: "utf8", timeout: 120_000, maxBuffer: 8_000_000, stdio: ["ignore", "pipe", "ignore"] });
    const result = JSON.parse(html.match(/<pre id="result">(.*?)<\/pre>/s)?.[1] || "{}");
    try {
      assert.deepEqual(result, expected);
      console.log(`onboarding scroll DOM: ${leaveBy} passed`);
    } catch (error) {
      failed = true;
      console.error(`onboarding scroll DOM: ${leaveBy} failed\n${error.message}`);
    }
  } finally {
    rmSync(temp, { recursive: true, force: true });
  }
}
if (failed) process.exit(1);
