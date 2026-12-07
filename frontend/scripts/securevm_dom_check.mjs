// Run after npm run build with CHROME_BIN set.
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { pathToFileURL } from "node:url";

function secureVMScenario(scenario) {
  const state = { config: { firstRunComplete: true }, services: [], deployments: [], runtime: { available: true } };
  const status = scenario === "copy-focus" ? {
    // Linux before the first install: the command to run, with Copy.
    platform: "linux", available: true, installed: false, noScreen: true, adminCommand: "sudo sh -c 'echo fixture'",
    network: "absent", fence: "unproven", fraction: -1, cost: { memoryGb: 6, cores: 2, diskGb: 100, downloadGb: 8 },
  } : scenario === "undo-plan-order" ? {
    // An installed Linux VM: Remove the Secure VM reads its plan.
    platform: "linux", available: true, installed: true, noScreen: true, adminCommand: "",
    network: "connected", fence: "held", fraction: -1, cost: { memoryGb: 6, cores: 2, diskGb: 100, downloadGb: 8 }, apps: [],
  } : {
    platform: "windows", available: true, installed: false, needsMedia: true, mediaEditable: true,
    network: "absent", fence: "unproven", fraction: -1, cost: { memoryGb: 6, cores: 2, diskGb: 100, downloadGb: 8 },
  };
  const media = [];
  // The plans the page asked for, each settled by hand.
  const plans = [];
  let installs = 0;
  let selectedISO = "C:\\first.iso";
  window.runtime = { EventsOnMultiple() {} };
  window.go = { main: { App: new Proxy({
    GetAppState: () => state,
    SecureVMStatus: () => ({ ...status }),
    SecureVMPickISO: () => selectedISO,
    SecureVMUndoPlan: () => new Promise((resolve, reject) => plans.push({ resolve, reject })),
    SecureVMUndo: () => ({ removed: [], kept: [], left: [] }),
    SecureVMSetMedia: (...args) => { media.push(args); status.needsMedia = false; },
    SecureVMInstall: () => {
      if (++installs === 1) {
        status.lastError = "Windows approval was cancelled";
        throw Error(status.lastError);
      }
      status.installed = true;
      status.mediaEditable = false;
      status.lastError = "";
    },
  }, { get: (app, name) => async (...args) => app[name]?.(...args) ?? null }) } };

  const q = (selector) => document.querySelector(selector);
  const action = (name) => q(`[data-securevm-action="${name}"]`);
  const key = () => q("[data-securevm-key]");
  const typeKey = (value) => {
    key().value = value;
    key().dispatchEvent(new Event("input", { bubbles: true }));
  };
  async function until(predicate, label, tries = 100) {
    for (let i = 0; i < tries; i++) {
      if (predicate()) return;
      await new Promise((resolve) => setTimeout(resolve, 10));
    }
    throw Error("Waiting for " + label);
  }

  async function exercise() {
    await until(() => q('[data-view="security"]'), "Security navigation");
    q('[data-view="security"]').click();
    if (scenario === "undo-plan-order") {
      // Ask (A), Keep it, ask again (B). B's plan shows; A's, which ends
      // later, must not replace it.
      const earners = () => Array.from(document.querySelectorAll("[data-securevm-undo-earners] li")).map((li) => li.textContent);
      const ticks = () => new Promise((resolve) => setTimeout(resolve, 400));
      await until(() => action("undo-ask"), "Remove the Secure VM");
      action("undo-ask").click();
      await until(() => plans.length === 1 && action("undo-cancel"), "the first question");
      action("undo-cancel").click();
      await until(() => !action("undo-cancel") && action("undo-ask"), "the question closed");
      action("undo-ask").click();
      await until(() => plans.length === 2 && action("undo-cancel"), "the second question");
      plans[1].resolve({ earners: ["New earner"], kept: [] });
      await until(() => earners().includes("New earner"), "the second plan");
      plans[0].resolve({ earners: ["Old earner"], kept: [] });
      await ticks();
      const shown = earners();
      // Ask (C), Keep it, then C fails: nothing draws, no toast. (Yes
      // stays off until a plan is read, so it cannot be confirmed first.)
      action("undo-cancel").click();
      await until(() => action("undo-ask") && !action("undo-cancel"), "the question closed again");
      const toasts = () => document.querySelectorAll("#toast-stack > *").length;
      const before = toasts();
      action("undo-ask").click();
      await until(() => plans.length === 3 && action("undo-cancel"), "the third question");
      action("undo-cancel").click();
      await until(() => !action("undo-cancel"), "the third question closed");
      plans[2].reject(new Error("stale plan"));
      await ticks();
      return [shown, !!action("undo-cancel"), toasts() - before];
    }
    if (scenario === "copy-focus") {
      // Focus the command's Copy, then let the page's own poll redraw the
      // slot: the new button must have the focus.
      const copy = () => q("[data-securevm-admin-command] button");
      await until(copy, "the administrator command's Copy");
      const previous = copy();
      previous.focus();
      await until(() => copy() && copy() !== previous, "a redraw of the slot", 800);
      return document.activeElement === copy();
    }
    await until(key, "Windows media controls");
    action("pick-iso").click();
    await until(() => q("[data-securevm-iso]")?.textContent === selectedISO, "first ISO");
    typeKey("first-fixture-key");

    if (scenario === "selection") {
      const previous = key();
      previous.focus();
      previous.setSelectionRange(2, 7, "backward");
      selectedISO = "C:\\refresh.iso";
      action("pick-iso").click();
      await until(() => key() !== previous && q("[data-securevm-iso]")?.textContent === selectedISO, "redrawn key");
      return [document.activeElement === key(), key().selectionStart, key().selectionEnd, key().selectionDirection];
    }

    action("install").click();
    await until(() => q("[data-securevm-last-error]"), "cancelled setup result");
    if (!key() || !action("pick-iso")) throw Error("Cancelled install hid the media controls");
    selectedISO = "C:\\replacement.iso";
    action("pick-iso").click();
    await until(() => q("[data-securevm-iso]")?.textContent === selectedISO, "replacement ISO");
    const edition = q("[data-securevm-edition]");
    edition.value = "home";
    edition.dispatchEvent(new Event("change", { bubbles: true }));
    typeKey("second-fixture-key");
    action("install").click();
    await until(() => q('[data-securevm="installed"]'), "successful retry");
    return media;
  }

  exercise().then(
    (result) => { q("#result").textContent = JSON.stringify(result); },
    (error) => { q("#result").textContent = JSON.stringify({ error: String(error) }); },
  );
}

assert.ok(process.env.CHROME_BIN, "Set CHROME_BIN to your Chromium executable.");
const index = readFileSync("dist/index.html", "utf8");
const [, asset] = index.match(/src="\/(assets\/[^"]+\.js)"/);
const bundle = readFileSync(join("dist", asset), "utf8");
const expected = {
  selection: [true, 2, 7, "backward"],
  "cancelled-install": [["C:\\first.iso", "pro", "first-fixture-key"], ["C:\\replacement.iso", "home", "second-fixture-key"]],
  "copy-focus": true,
  "undo-plan-order": [["New earner"], false, 0],
};
let failed = false;
for (const [scenario, wanted] of Object.entries(expected)) {
  const dir = mkdtempSync(join(tmpdir(), "cashpilot-securevm-"));
  try {
    const page = join(dir, "test.html");
    writeFileSync(page, `<!doctype html><div id="app"></div><pre id="result"></pre>
      <script>(${secureVMScenario})(${JSON.stringify(scenario)})</script>
      <script type="module">${bundle.replaceAll("</script", "<\\/script")}</script>`);
    const html = execFileSync(process.env.CHROME_BIN, [
      "--headless", "--disable-background-networking", "--no-first-run",
      "--user-data-dir=" + join(dir, "profile"), "--virtual-time-budget=10000",
      "--dump-dom", pathToFileURL(page).href,
    ], { encoding: "utf8", timeout: 120_000, maxBuffer: 8_000_000, stdio: ["ignore", "pipe", "ignore"] });
    const got = JSON.parse(html.match(/<pre id="result">(.*?)<\/pre>/s)?.[1] || "{}");
    assert.deepEqual(got, wanted);
    console.log(`secure VM DOM: ${scenario} passed`);
  } catch (error) {
    failed = true;
    console.error(`secure VM DOM: ${scenario} failed\n${error.message}`);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
}
if (failed) process.exit(1);
