// Run after Vite builds the frontend with CHROME_BIN set:
// npm run test:dom
// CHROME_BIN=/path/to/chrome node scripts/crash_loop_dom_check.mjs [dist]
//
// The real app in Chromium, with the Wails bindings stubbed. The backend works a
// crash loop out on every GetAppState, from what the runtime says now; nothing
// pushes it to the window. So the window must read the state again by itself while
// it shows the dashboard, and only then. Each scenario changes what GetAppState
// answers after the dashboard is drawn, fires no event, and lets virtual time pass:
//
//   1. loop: a looping verdict replaces the green health pill with the loop badge.
//   2. recovered: a row Degraded ("restarting") or Down ("exited") that now runs is
//      drawn as running, with no attention row left for it.
//   3. hidden: a hidden window reads nothing for a minute, and reads at once when
//      it is shown again.
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { pathToFileURL } from "node:url";

const [dist = "dist"] = process.argv.slice(2);
assert.ok(process.env.CHROME_BIN, "Set CHROME_BIN to your Chromium executable.");

function crashLoopScenario(scenario) {
  const initialStatus = { "recovered degraded": "restarting", "recovered down": "exited" }[scenario] || "running";
  const state = {
    config: { mode: "lead", firstRunComplete: true, displayCurrency: "USD" },
    runtime: { kind: "existing-docker", available: true, reason: "running", message: "Docker's engine answered.", nativeAvailable: false },
    notifications: [], guides: [], earnings: [], workerTargets: [],
    services: [{ slug: "honeygain", name: "Honeygain", category: "bandwidth", docker: { image: "honeygain/client:1", env: [] } }],
    deployments: [{
      slug: "honeygain", name: "cashpilot-honeygain", image: "honeygain/client:1", status: initialStatus, runtime: "existing-docker",
      containerId: "c1", cpuPercent: 0, memoryMb: 0, customImage: "", instances: 1,
    }],
    health: { honeygain: { score: 100, uptimePercent: 100, samples: 9, restarts: 0, crashes: 0, stops: 0 } },
    producerStates: {},
  };
  // Hidden from the start in the hidden scenario: the first read still happens
  // (boot), and nothing periodic may follow it.
  let hidden = scenario === "hidden";
  Object.defineProperty(document, "hidden", { configurable: true, get: () => hidden });
  Object.defineProperty(document, "visibilityState", { configurable: true, get: () => (hidden ? "hidden" : "visible") });
  let reads = 0;
  window.runtime = { EventsOnMultiple() { return () => {}; } };
  window.go = { main: { App: new Proxy({
    GetAppState() { reads++; return structuredClone(state); },
  }, { get: (app, name) => async (...args) => app[name]?.(...args) ?? null }) } };

  const q = (selector) => document.querySelector(selector);
  const pill = () => q(".services-table .badge-health")?.textContent || "";
  const green = () => !!q(".services-table .badge-health.tone-ok");
  const statusCell = () => q(".services-table .breakdown-row td:nth-child(2) .badge")?.textContent || "";
  const attention = () => [...document.querySelectorAll(".attn-row")].map((row) => row.textContent.replace(/\s+/g, " ").trim()).join(" | ");
  const wait = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
  async function until(predicate, label, tries = 200) {
    for (let i = 0; i < tries; i++) {
      if (predicate()) return;
      await wait(10);
    }
    throw Error("Waiting for " + label);
  }

  async function exercise() {
    await until(() => q(".services-table"), "the dashboard's services table");
    await wait(500);
    if (scenario === "loop") {
      const before = [pill(), green()];
      state.producerStates = { honeygain: { slug: "honeygain", state: "failing", looping: true, reasons: ["It keeps restarting, so it never runs long enough to earn."] } };
      await wait(31_000);
      return [before, pill(), green()];
    }
    if (scenario.startsWith("recovered")) {
      const before = [statusCell(), attention()];
      state.deployments[0].status = "running";
      await wait(31_000);
      return [before, statusCell(), attention()];
    }
    // hidden
    const booted = reads;
    state.producerStates = { honeygain: { slug: "honeygain", state: "failing", looping: true, reasons: ["It keeps restarting."] } };
    await wait(65_000);
    const whileHidden = [reads - booted, pill()];
    hidden = false;
    document.dispatchEvent(new Event("visibilitychange"));
    await wait(1_000);
    return [whileHidden, reads - booted > 0, pill()];
  }

  exercise().then(
    (result) => { q("#result").textContent = JSON.stringify(result); },
    (error) => { q("#result").textContent = JSON.stringify({ error: String(error) }); },
  );
}

const index = readFileSync(join(dist, "index.html"), "utf8");
const [, asset] = index.match(/src="\/(assets\/[^"]+\.js)"/);
const bundle = readFileSync(join(dist, asset), "utf8");
const expected = {
  loop: [["100 · 100% up", true], "Restarting repeatedly", false],
  "recovered degraded": [["restarting", "Degraded Honeygain container is restarting (cashpilot-honeygain) Logs Start"], "running", ""],
  "recovered down": [["exited", "Down Honeygain container is exited (cashpilot-honeygain) Logs Start"], "running", ""],
  hidden: [[0, "100 · 100% up"], true, "Restarting repeatedly"],
};
let failed = false;
for (const [scenario, wanted] of Object.entries(expected)) {
  const dir = mkdtempSync(join(tmpdir(), "cashpilot-crashloop-"));
  try {
    const page = join(dir, "test.html");
    writeFileSync(page, `<!doctype html><div id="app"></div><pre id="result"></pre>
      <script>(${crashLoopScenario})(${JSON.stringify(scenario)})</script>
      <script type="module">${bundle.replaceAll("</script", "<\\/script")}</script>`);
    const html = execFileSync(process.env.CHROME_BIN, [
      "--headless", "--disable-background-networking", "--no-first-run",
      "--user-data-dir=" + join(dir, "profile"), "--virtual-time-budget=120000",
      "--dump-dom", pathToFileURL(page).href,
    ], { encoding: "utf8", timeout: 120_000, maxBuffer: 8_000_000, stdio: ["ignore", "pipe", "ignore"] });
    const got = JSON.parse(html.match(/<pre id="result">(.*?)<\/pre>/s)?.[1] || "{}");
    assert.deepEqual(got, wanted);
    console.log(`crash loop DOM: ${scenario} passed`);
  } catch (error) {
    failed = true;
    console.error(`crash loop DOM: ${scenario} failed\n${error.message}`);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
}
if (failed) process.exit(1);
