// Run after npm run build with CHROME_BIN set:
// CHROME_BIN=/path/to/chrome node scripts/proxy_test_dom_check.mjs [dist]
//
// Run the real app in Chromium with stubbed Wails bindings, open Fleet and press
// Test on a proxy. The backend records the test's result on the proxy whether it
// passed or failed, so the card must show that result once the button is done,
// without a reload. A failed test used to leave the card as it was: the result
// appeared only after the page was reloaded.
//
// A test can take a minute to fail. Its result redraws that proxy's card and nothing
// else: what the owner typed meanwhile (the Add Worker form, the Run a copy choice)
// and where the focus is stay as they are, and once the owner has left Fleet the
// late failure draws nothing at all.
//
// The card's read after a failure can arrive late too. A newer test, or a Fleet
// redraw, makes it stale: it then draws nothing, so an old failure never replaces a
// newer result. When it does draw, the focus stays on the same control of the card.
// A failed Run a copy draws nothing but its error next to the form: the typed worker
// name, the focus and both choices stay.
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
  const other = { ...structuredClone(proxy), id: 8, name: "198.51.100.4:1080", host: "198.51.100.4" };
  const deployFailure = "The proxy 198.51.100.4:1080 refused the tunnel's login.";
  let tests = 0;
  window.runtime = { EventsOnMultiple() { return () => {}; } };
  window.go = { main: { App: new Proxy({
    GetAppState: () => structuredClone(state),
    GetFleetState: () => ({ workers: 0, mobiles: 0, online: 0, services: 0, devices: [], uiUrl: "", localApiUrl: "",
      reach: {}, apiKey: "", apiListening: false, workerSnippet: "", mobileSnippet: "" }),
    GetProxiesState() {
      // A copy of what the backend holds now, whenever the read is answered.
      const read = { proxies: [structuredClone(proxy), structuredClone(other)], tunnelImage: "", tunnelImageError: "",
        candidates: [{ slug: "honeygain", name: "Honeygain", refusal: "" }, { slug: "earnapp", name: "EarnApp", refusal: "" }] };
      if (!window.holdNextRead) return read;
      window.holdNextRead = false;
      return new Promise((resolve) => { window.releaseRead = () => resolve(read); });
    },
    DeployProxiedCopy() {
      return Promise.reject(deployFailure);
    },
    TestProxy() {
      tests += 1;
      if (scenario === "stale-read") {
        // The first test fails, the second passes.
        if (tests === 1) {
          proxy.lastTest = { ok: false, at: "2026-12-15T19:05:13Z", error: failure };
          return Promise.reject(failure);
        }
        proxy.lastTest = { ok: true, at: "2026-12-15T19:06:00Z", error: "" };
        return { exitIp: "203.0.113.20", country: "", ms: 90 };
      }
      if (scenario === "failed") {
        proxy.lastTest = { ok: false, at: "2026-12-15T19:05:13Z", error: failure };
        return Promise.reject(failure);
      }
      if (scenario === "late-typing" || scenario === "late-away" || scenario === "focus") {
        // Fails when the exercise says so, after the owner did something else.
        return new Promise((_, reject) => {
          window.failTest = () => {
            proxy.lastTest = { ok: false, at: "2026-12-15T19:05:13Z", error: failure };
            reject(failure);
          };
        });
      }
      proxy.lastTest = { ok: true, at: "2026-12-15T19:05:13Z", error: "" };
      proxy.lastExitIp = "203.0.113.20";
      return { exitIp: "203.0.113.20", country: "", ms: 120 };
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

  async function exercise() {
    await until(() => q('[data-view="fleet"]'), "Fleet navigation");
    if (scenario === "late-typing") return lateTyping();
    if (scenario === "late-away") return lateAway();
    if (scenario === "stale-read") return staleRead();
    if (scenario === "focus") return keepsFocus();
    if (scenario === "deploy-failed") return deployFailed();
    q('[data-view="fleet"]').click();
    await until(() => q("[data-proxy-test]"), "the proxy's Test button");
    const before = q('[data-proxy="7"]').textContent.includes("Last test");
    q("[data-proxy-test]").click();
    await until(() => q("[data-proxy-test]") && !q("[data-proxy-test]").disabled && q('[data-proxy="7"]').textContent.includes("Last test"),
      "the card to show the test's result", 300).catch(() => {});
    const card = q('[data-proxy="7"]')?.textContent || "";
    return [before, card.includes(scenario === "failed" ? `Last test failed 2026-12-15T19:05:13Z: ${failure}` : "Last test passed 2026-12-15T19:05:13Z."),
      !!q("[data-proxy-test]") && !q("[data-proxy-test]").disabled];
  }

  // [the card shows the failure, the typed name is kept, the focus is still in it,
  //  the Run a copy choices are kept, the rest of the page was not redrawn]
  async function lateTyping() {
    q('[data-view="fleet"]').click();
    await until(() => q("[data-proxy-test]") && q("#fleet-name") && q("[data-proxy-run-proxy]"), "the Fleet page");
    q('[data-proxy-test="7"]').click();
    const name = q("#fleet-name");
    name.focus();
    name.value = "box-3";
    name.dispatchEvent(new Event("input", { bubbles: true }));
    q("[data-proxy-run-service]").value = "earnapp";
    q("[data-proxy-run-proxy]").value = "8";
    q(".stats-grid").dataset.untouched = "1";
    window.failTest();
    await until(() => (q('[data-proxy="7"]')?.textContent || "").includes("Last test failed"), "the card to show the failure", 300).catch(() => {});
    await settle();
    return [
      (q('[data-proxy="7"]')?.textContent || "").includes(`Last test failed 2026-12-15T19:05:13Z: ${failure}`),
      q("#fleet-name")?.value === "box-3",
      document.activeElement === q("#fleet-name"),
      q("[data-proxy-run-service]")?.value === "earnapp" && q("[data-proxy-run-proxy]")?.value === "8",
      q(".stats-grid")?.dataset.untouched === "1" && !!q('[data-proxy-test="7"]') && !q('[data-proxy-test="7"]').disabled,
    ];
  }

  // [the owner is on another page, it was not redrawn, no proxy card appeared on it]
  async function lateAway() {
    q('[data-view="fleet"]').click();
    await until(() => q("[data-proxy-test]"), "the proxy's Test button");
    q('[data-proxy-test="7"]').click();
    q('[data-view="dashboard"]').click();
    await until(() => !q("[data-proxy-test]") && q("main"), "the dashboard");
    await settle();
    q("main").dataset.untouched = "1";
    window.failTest();
    await settle();
    return [!q("#fleet-name"), q("main")?.dataset.untouched === "1", !q('[data-proxy="7"]')];
  }

  const cardText = () => q('[data-proxy="7"]')?.textContent || "";

  // [the card shows the newer test's result, the older failure is not on it, Test is usable]
  async function staleRead() {
    q('[data-view="fleet"]').click();
    await until(() => q('[data-proxy-test="7"]'), "the proxy's Test button");
    window.holdNextRead = true;
    q('[data-proxy-test="7"]').click();
    await until(() => window.releaseRead, "the card's read after the failure");
    await until(() => q('[data-proxy-test="7"]') && !q('[data-proxy-test="7"]').disabled, "Test to be usable again");
    q('[data-proxy-test="7"]').click();
    await until(() => cardText().includes("Last test passed"), "the second test's result", 300).catch(() => {});
    window.releaseRead();
    await settle();
    return [
      cardText().includes("Last test passed 2026-12-15T19:06:00Z."),
      !cardText().includes("Last test failed"),
      !!q('[data-proxy-test="7"]') && !q('[data-proxy-test="7"]').disabled,
    ];
  }

  // [the card shows the failure, the focus is still on the card's Edit]
  async function keepsFocus() {
    q('[data-view="fleet"]').click();
    await until(() => q('[data-proxy-test="7"]'), "the proxy's Test button");
    q('[data-proxy-test="7"]').click();
    q('[data-proxy-edit="7"]').focus();
    window.failTest();
    await until(() => cardText().includes("Last test failed"), "the card to show the failure", 300).catch(() => {});
    await settle();
    return [cardText().includes(`Last test failed 2026-12-15T19:05:13Z: ${failure}`), document.activeElement?.matches('[data-proxy-edit="7"]') === true];
  }

  // [the error is next to the form, the typed name is kept, the focus is still in it,
  //  both choices are kept, the page was not redrawn and Run a copy is usable again]
  async function deployFailed() {
    q('[data-view="fleet"]').click();
    await until(() => q("[data-proxy-run-deploy]") && q("#fleet-name"), "the Fleet page");
    const name = q("#fleet-name");
    name.focus();
    name.value = "box-3";
    name.dispatchEvent(new Event("input", { bubbles: true }));
    q("[data-proxy-run-service]").value = "earnapp";
    q("[data-proxy-run-proxy]").value = "8";
    q(".stats-grid").dataset.untouched = "1";
    q("[data-proxy-run-deploy]").click();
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

  exercise().then(
    (result) => { q("#result").textContent = JSON.stringify(result); },
    (error) => { q("#result").textContent = JSON.stringify({ error: String(error) }); },
  );
}

assert.ok(process.env.CHROME_BIN, "Set CHROME_BIN to your Chromium executable.");
const index = readFileSync(join(dist, "index.html"), "utf8");
const [, asset] = index.match(/src="\/(assets\/[^"]+\.js)"/);
const bundle = readFileSync(join(dist, asset), "utf8");
// [the card showed a result before Test, the card shows this test's result, Test is usable again]
const expected = {
  passed: [false, true, true],
  failed: [false, true, true],
  "late-typing": [true, true, true, true, true],
  "late-away": [true, true, true],
  "stale-read": [true, true, true],
  focus: [true, true],
  "deploy-failed": [true, true, true, true, true],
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
