// Run after npm run build with CHROME_BIN set:
// CHROME_BIN=/path/to/chrome node scripts/proxy_test_dom_check.mjs [dist]
//
// Run the real app in Chromium with stubbed Wails bindings, open Fleet and press
// Test on a proxy. The backend records each test's result on the proxy, pass or
// fail, and keeps the result of the test that started last (services.TestProxy).
// Fleet draws a proxy's card from that record only, as a reload does, and redraws
// through its one Fleet draw after every test. A failed test used to leave the card
// as it was until a reload.
//
// The Fleet draw drops a redraw that a newer one overtook, so an older snapshot
// never hides a newer result. A late result once the owner left Fleet draws nothing.
// A failed Run a copy shows its error next to the form with the button usable, and
// keeps the worker name being typed, the focus and both choices.
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { pathToFileURL } from "node:url";

const [dist = "dist"] = process.argv.slice(2);

function proxyScenario(scenario) {
  const state = {
    config: { firstRunComplete: true, displayCurrency: "USD" }, services: [], deployments: [], notifications: [],
    runtime: { available: true, nativeAvailable: false, message: "" },
  };
  const proxy = {
    id: 7, name: "203.0.113.20:1080", kind: "socks5", host: "203.0.113.20", port: 1080, exitNode: "", loginServer: "",
    rotating: false, secrets: { username: true, password: true },
    cap: { enabled: false, cappedAt: "", capReason: "" },
    lastExitIp: "", lastCountry: "", lastCheckedAt: "", lastTest: null, copies: [],
  };
  const failure = "The tunnel did not reach the internet through the proxy within 45 s, so nothing was started behind it.";
  const deployFailure = "The proxy 198.51.100.4:1080 refused the tunnel's login.";
  const other = { ...structuredClone(proxy), id: 8, name: "198.51.100.4:1080", host: "198.51.100.4" };
  // The backend's rule: a test's result is recorded unless a test that started
  // later already recorded its own.
  let started = 0;
  let recordedStart = 0;
  const record = (start, result) => {
    if (start < recordedStart) return;
    recordedStart = start;
    proxy.lastTest = result;
  };
  // Each test waits until the exercise finishes it: window.finish[n](ok).
  window.finish = {};
  const failed = (at) => ({ ok: false, at, error: failure });
  window.runtime = { EventsOnMultiple() { return () => {}; } };
  window.go = { main: { App: new Proxy({
    GetAppState: () => structuredClone(state),
    GetFleetState: () => ({ workers: 0, mobiles: 0, online: 0, services: 0, devices: [], uiUrl: "", localApiUrl: "",
      reach: {}, apiKey: "", apiListening: false, workerSnippet: "", mobileSnippet: "" }),
    GetProxiesState() {
      // What the backend holds when the read is answered: a held read answers with
      // the state of the moment it was asked, as a slow read does.
      const read = { proxies: [structuredClone(proxy), structuredClone(other)], tunnelImage: "", tunnelImageError: "",
        candidates: [{ slug: "honeygain", name: "Honeygain", refusal: "" }, { slug: "earnapp", name: "EarnApp", refusal: "" }] };
      if (!window.holdNextRead) return read;
      window.holdNextRead = false;
      return new Promise((resolve) => { window.releaseRead = () => resolve(read); });
    },
    DeployProxiedCopy() {
      return new Promise((_, reject) => { window.failDeploy = () => reject(deployFailure); });
    },
    TestProxy() {
      const start = ++started;
      const at = `2026-12-15T19:0${start}:00Z`;
      if (scenario === "passed") {
        record(start, { ok: true, at, error: "" });
        return { exitIp: "203.0.113.20", country: "", ms: 120 };
      }
      if (scenario === "failed") {
        record(start, failed(at));
        return Promise.reject(failure);
      }
      return new Promise((resolve, reject) => {
        window.finish[start] = (ok) => {
          if (ok) {
            record(start, { ok: true, at, error: "" });
            resolve({ exitIp: "203.0.113.20", country: "", ms: 90 });
          } else {
            record(start, failed(at));
            reject(failure);
          }
        };
      });
    },
  }, { get: (app, name) => async (...args) => app[name]?.(...args) ?? null }) } };

  const q = (selector) => document.querySelector(selector);
  async function until(predicate, label, tries = 200) {
    for (let i = 0; i < tries; i++) {
      if (predicate()) return;
      await new Promise((resolve) => setTimeout(resolve, 10));
    }
    throw Error("Waiting for " + label);
  }
  const settle = () => new Promise((resolve) => setTimeout(resolve, 300));
  const cardText = () => q('[data-proxy="7"]')?.textContent || "";
  const testButton = () => q('[data-proxy-test="7"]');
  const usable = () => !!testButton() && !testButton().disabled;

  async function openFleet() {
    await until(() => q('[data-view="fleet"]'), "Fleet navigation");
    q('[data-view="fleet"]').click();
    await until(() => testButton() && q("#fleet-name") && q("[data-proxy-run-proxy]"), "the Fleet page");
  }

  // [the card showed no result before Test, the card shows this test's result, Test is usable again]
  async function once() {
    await openFleet();
    const before = cardText().includes("Last test");
    testButton().click();
    await until(() => usable() && cardText().includes("Last test"), "the card to show the test's result", 300).catch(() => {});
    return [before, cardText().includes(scenario === "failed" ? `Last test failed 2026-12-15T19:01:00Z: ${failure}` : "Last test passed 2026-12-15T19:01:00Z."), usable()];
  }

  // [the owner is on another page, it was not redrawn, no proxy card appeared on it]
  async function lateAway() {
    await openFleet();
    testButton().click();
    q('[data-view="dashboard"]').click();
    await until(() => !q("[data-proxy-test]") && q("main"), "the dashboard");
    await settle();
    q("main").dataset.untouched = "1";
    window.finish[1](false);
    await settle();
    return [!q("#fleet-name"), q("main")?.dataset.untouched === "1", !q('[data-proxy="7"]')];
  }

  // A pass after a fail shows the pass. [the pass is shown, the failure is not, Test is usable]
  async function passAfterFail() {
    await openFleet();
    testButton().click();
    window.finish[1](false);
    await until(() => usable() && cardText().includes("Last test failed"), "the failure", 300);
    testButton().click();
    await until(() => window.finish[2], "the second test");
    window.finish[2](true);
    await until(() => usable() && cardText().includes("Last test passed"), "the second test's result", 300).catch(() => {});
    await settle();
    return [cardText().includes("Last test passed 2026-12-15T19:02:00Z."), !cardText().includes("Last test failed"), usable()];
  }

  // Two tests of one proxy overlap: a redraw while the first ran drew Test anew. The
  // newer fails first, the older passes later. [the newer result is shown, the older
  // pass is not, Test is usable]
  async function overlapping() {
    await openFleet();
    testButton().click();
    q("[data-proxy-new]").click(); // another action's redraw draws a fresh Test button
    await until(() => q("[data-proxy-editor]") && usable(), "the redraw while the test runs");
    testButton().click();
    await until(() => window.finish[2], "the second test");
    window.finish[2](false);
    await until(() => cardText().includes("Last test failed"), "the newer result", 300).catch(() => {});
    window.finish[1](true);
    await settle();
    await settle();
    return [cardText().includes(`Last test failed 2026-12-15T19:02:00Z: ${failure}`), !cardText().includes("Last test passed"), usable()];
  }

  // A Fleet redraw that read the proxies before the test ended answers after the
  // redraw that shows the result. [the failure stays on the card, Test is usable]
  async function reverseSnapshot() {
    await openFleet();
    testButton().click();
    window.holdNextRead = true;
    q("[data-proxy-new]").click(); // a redraw whose read is slow, asked before the result
    await until(() => window.releaseRead, "the slow redraw's read");
    window.finish[1](false);
    await until(() => cardText().includes("Last test failed"), "the failure", 300).catch(() => {});
    window.releaseRead();
    await settle();
    return [cardText().includes(`Last test failed 2026-12-15T19:01:00Z: ${failure}`), usable()];
  }

  // [the error is next to the form, the typed name is kept, the focus is still in it,
  //  both choices are kept, the page was not redrawn, Run a copy is usable again]
  async function deployFailed(redrawMeanwhile) {
    await openFleet();
    const name = q("#fleet-name");
    name.focus();
    name.value = "box-3";
    name.dispatchEvent(new Event("input", { bubbles: true }));
    q("[data-proxy-run-service]").value = "earnapp";
    q("[data-proxy-run-proxy]").value = "8";
    q(".stats-grid").dataset.untouched = "1";
    q("[data-proxy-run-deploy]").click();
    await until(() => window.failDeploy, "the deploy");
    if (redrawMeanwhile) {
      // Another action's Fleet redraw while the deploy runs draws Run a copy disabled.
      q("[data-proxy-new]").click();
      await until(() => q("[data-proxy-editor]"), "the redraw while the deploy runs");
      await until(() => q("[data-proxy-run-deploy]")?.disabled, "Run a copy drawn busy");
      window.failDeploy();
      await until(() => (q("[data-proxy-deploy-status]")?.textContent || "").includes(deployFailure), "the deploy's error", 300).catch(() => {});
      await settle();
      return [(q("[data-proxy-deploy-status]")?.textContent || "").includes(deployFailure), !!q("[data-proxy-run-deploy]") && !q("[data-proxy-run-deploy]").disabled];
    }
    window.failDeploy();
    await until(() => (q("[data-proxy-deploy-status]")?.textContent || "").includes(deployFailure), "the deploy's error", 300).catch(() => {});
    await settle();
    return [
      (q("[data-proxy-deploy-status]")?.textContent || "").includes(deployFailure),
      q("#fleet-name")?.value === "box-3",
      document.activeElement === q("#fleet-name"),
      q("[data-proxy-run-service]")?.value === "earnapp" && q("[data-proxy-run-proxy]")?.value === "8",
      q(".stats-grid")?.dataset.untouched === "1" && !!q("[data-proxy-run-deploy]") && !q("[data-proxy-run-deploy]").disabled,
    ];
  }

  const exercises = {
    passed: once, failed: once, "late-away": lateAway, "pass-after-fail": passAfterFail, overlapping,
    "reverse-snapshot": reverseSnapshot, "deploy-failed": () => deployFailed(false), "deploy-failed-after-redraw": () => deployFailed(true),
  };
  exercises[scenario]().then(
    (result) => { q("#result").textContent = JSON.stringify(result); },
    (error) => { q("#result").textContent = JSON.stringify({ error: String(error) }); },
  );
}

assert.ok(process.env.CHROME_BIN, "Set CHROME_BIN to your Chromium executable.");
const index = readFileSync(join(dist, "index.html"), "utf8");
const [, asset] = index.match(/src="\/(assets\/[^"]+\.js)"/);
const bundle = readFileSync(join(dist, asset), "utf8");
const expected = {
  passed: [false, true, true],
  failed: [false, true, true],
  "late-away": [true, true, true],
  "pass-after-fail": [true, true, true],
  overlapping: [true, true, true],
  "reverse-snapshot": [true, true],
  "deploy-failed": [true, true, true, true, true],
  "deploy-failed-after-redraw": [true, true],
};
let failed = false;
for (const [scenario, wanted] of Object.entries(expected)) {
  const dir = mkdtempSync(join(tmpdir(), "cashpilot-proxy-test-"));
  try {
    const page = join(dir, "test.html");
    writeFileSync(page, `<!doctype html><div id="app"></div><pre id="result"></pre>
      <script>(${proxyScenario})(${JSON.stringify(scenario)})</script>
      <script type="module">${bundle.replaceAll("</script", "<\\/script")}</script>`);
    const html = execFileSync(process.env.CHROME_BIN, [
      "--headless", "--disable-background-networking", "--no-first-run",
      "--user-data-dir=" + join(dir, "profile"), "--virtual-time-budget=20000",
      "--dump-dom", pathToFileURL(page).href,
    ], { encoding: "utf8", timeout: 120_000, maxBuffer: 8_000_000, stdio: ["ignore", "pipe", "ignore"] });
    const got = JSON.parse(html.match(/<pre id="result">(.*?)<\/pre>/s)?.[1] || "{}");
    assert.deepEqual(got, wanted);
    console.log(`proxy test DOM: ${scenario} passed`);
  } catch (error) {
    failed = true;
    console.error(`proxy test DOM: ${scenario} failed\n${error.message}`);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
}
if (failed) process.exit(1);
