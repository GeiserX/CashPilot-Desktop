// Run after npm run build with CHROME_BIN set:
// CHROME_BIN=/path/to/chrome node scripts/release_notice_dom_check.mjs [dist]
//
// The real app in Chromium, with the Wails bindings stubbed, on Settings:
//
//   1. dismiss: closing the release note removes only the note. The form on the
//      page stays the same element, with what the user typed, and the backend
//      hears the dismissal once.
//   2. arrives: a release check that finishes while Settings is open shows the
//      note without redrawing the form. A second event for the same release
//      leaves it alone, and its × still dismisses it once.
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { pathToFileURL } from "node:url";

const [dist = "dist"] = process.argv.slice(2);

function releaseNoticeScenario(scenario) {
  const notice = { version: "2.4.0", url: "https://github.com/GeiserX/CashPilot-Desktop/releases/tag/v2.4.0" };
  const state = {
    config: { firstRunComplete: true, displayCurrency: "USD" }, services: [], deployments: [], notifications: [],
    runtime: { available: true, nativeAvailable: false, message: "" },
    releaseNotice: scenario === "dismiss" ? { ...notice } : null,
  };
  const dismissed = [];
  const listeners = {};
  window.runtime = {
    EventsOnMultiple(name, callback) { (listeners[name] ||= []).push(callback); return () => {}; },
  };
  window.go = { main: { App: new Proxy({
    GetAppState: () => JSON.parse(JSON.stringify(state)),
    GetSettingsState: () => ({
      environment: [{ key: "CASHPILOT_TIMEZONE", label: "Timezone", value: "UTC", source: "config", help: "" }],
      collectors: [],
    }),
    DismissReleaseNotice: (version) => { dismissed.push(version); state.releaseNotice = null; },
  }, { get: (app, name) => async (...args) => app[name]?.(...args) ?? null }) } };

  const q = (selector) => document.querySelector(selector);
  const field = () => q('[data-setting="timezone"], [data-setting]');
  const ticks = () => new Promise((resolve) => setTimeout(resolve, 400));
  const fire = async (name) => {
    for (const callback of listeners[name] || []) callback();
    await ticks();
  };
  async function until(predicate, label, tries = 100) {
    for (let i = 0; i < tries; i++) {
      if (predicate()) return;
      await new Promise((resolve) => setTimeout(resolve, 10));
    }
    throw Error("Waiting for " + label);
  }

  async function exercise() {
    await until(() => q('[data-view="settings"]'), "Settings navigation");
    q('[data-view="settings"]').click();
    await until(field, "a settings field");
    const typed = field();
    typed.value = "Europe/Madrid";
    typed.dispatchEvent(new Event("input", { bubbles: true }));
    if (scenario === "dismiss") {
      await until(() => q("[data-release-dismiss]"), "the release note");
      q("[data-release-dismiss]").click();
      await ticks();
      return [!q(".release-notice"), field() === typed, field()?.value, dismissed];
    }
    // arrives
    state.releaseNotice = { ...notice };
    await fire("release:changed");
    const shown = !!q(".release-notice [data-release-dismiss]");
    const first = q(".release-notice");
    await fire("release:changed");
    const kept = !!first && q(".release-notice") === first && document.querySelectorAll(".release-notice").length === 1;
    q("[data-release-dismiss]")?.click();
    await ticks();
    return [shown, kept, field() === typed, field()?.value, !q(".release-notice"), dismissed];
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
const expected = {
  dismiss: [true, true, "Europe/Madrid", ["2.4.0"]],
  arrives: [true, true, true, "Europe/Madrid", true, ["2.4.0"]],
};
let failed = false;
for (const [scenario, wanted] of Object.entries(expected)) {
  const dir = mkdtempSync(join(tmpdir(), "cashpilot-release-"));
  try {
    const page = join(dir, "test.html");
    writeFileSync(page, `<!doctype html><div id="app"></div><pre id="result"></pre>
      <script>(${releaseNoticeScenario})(${JSON.stringify(scenario)})</script>
      <script type="module">${bundle.replaceAll("</script", "<\\/script")}</script>`);
    const html = execFileSync(process.env.CHROME_BIN, [
      "--headless", "--disable-background-networking", "--no-first-run",
      "--user-data-dir=" + join(dir, "profile"), "--virtual-time-budget=20000",
      "--dump-dom", pathToFileURL(page).href,
    ], { encoding: "utf8", timeout: 120_000, maxBuffer: 8_000_000, stdio: ["ignore", "pipe", "ignore"] });
    const got = JSON.parse(html.match(/<pre id="result">(.*?)<\/pre>/s)?.[1] || "{}");
    assert.deepEqual(got, wanted);
    console.log(`release notice DOM: ${scenario} passed`);
  } catch (error) {
    failed = true;
    console.error(`release notice DOM: ${scenario} failed\n${error.message}`);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
}
if (failed) process.exit(1);
