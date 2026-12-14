// The provider links of an open setup card follow every change of the backend's
// in-use read, live, in the real app in headless Chrome:
//
//   deploy:       a local deploy (EarnApp) swaps the signup for the account links
//                 and shows the device step with its account link;
//   removal:      the service goes; the deploy note and its device step go with
//                 it, and the signup comes back;
//   save:         saving an account (MystNodes) swaps the links; the typed values stay;
//   worker-only:  a deploy to a worker (Honeygain) swaps them too;
//   unknown:      a read that could not decide shows no provider link at all;
//   balance:      a read that finds a balance puts the service in use.
//
// The catalog URLs come from services/*.yml, character for character. Then each
// mutation breaks one part of the redraw in the built bundle, and each must turn
// its transition red.
//
//   CHROME_BIN=/path/to/chrome node scripts/referral_live_dom_check.mjs
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { mkdtempSync, readFileSync, readdirSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";

assert.ok(process.env.CHROME_BIN, "Set CHROME_BIN to your Chromium executable.");
const FRONTEND = fileURLToPath(new URL("..", import.meta.url));
const SERVICES = fileURLToPath(new URL("../../services/bandwidth", import.meta.url));

/** One top-level block's scalar, as written in the service file. */
function field(text, block, key) {
  const body = text.split(/\n(?=[a-z_]+:)/).find((part) => part.startsWith(`${block}:`)) || "";
  const line = body.split("\n").find((row) => row.startsWith(`  ${key}:`));
  return line ? line.slice(line.indexOf(":") + 1).trim().replace(/^"(.*)"$/, "$1") : "";
}

function provider(slug, env) {
  const text = readFileSync(join(SERVICES, `${slug}.yml`), "utf8");
  const reward = field(text, "daily_reward", "url");
  const device = field(text, "device_link", "url");
  return {
    slug, name: slug, category: "bandwidth", status: "active", website: field(text, "", "website") || `https://${slug}.example`,
    description: "", shortDescription: "",
    referral: { signupUrl: field(text, "referral", "signup_url"), code: field(text, "referral", "code"), codeEntry: "", program: null, bonus: { referrer: "", referee: "" }, account: null },
    cashout: { method: "redirect", dashboardUrl: field(text, "cashout", "dashboard_url"), minAmount: 0, currency: "USD", notes: "" },
    dailyReward: reward ? { exists: true, what: "A daily prize", window: "day", claim: "dashboard", url: reward, site: new URL(reward).hostname.split(".").slice(-2).join(".") } : undefined,
    deviceLink: device ? { idEnv: field(text, "device_link", "id_env"), url: device, steps: "Open the link." } : undefined,
    docker: { image: `fixture/${slug}:1`, env, ports: [], volumes: [] },
    requirements: { residentialIp: true },
    manualOnly: false,
  };
}

const services = [
  provider("earnapp", [{ key: "EARNAPP_UUID", label: "Device id", required: true }]),
  provider("mysterium", [{ key: "MYST_EMAIL", label: "Account email", required: true }]),
  provider("honeygain", [{ key: "HONEYGAIN_EMAIL", label: "Email", required: true }]),
];
for (const service of services) assert.ok(service.referral.signupUrl && service.referral.code && service.cashout.dashboardUrl, `${service.slug}: catalog values read`);
assert.ok(services[0].deviceLink, "earnapp: device link read");

function livePage(services) {
  const state = {
    config: { firstRunComplete: true },
    services,
    deployments: [],
    runtime: { available: true },
    currencies: ["USD"],
    scaling: {},
    workerTargets: [{ id: 23, name: "garage", online: true, services: [] }],
    inUse: [], inUseUnknown: [], inUseAllUnknown: false,
  };
  const events = {};
  const typed = {};
  window.confirm = () => true;
  window.runtime = { EventsOnMultiple(name, fn) { events[name] = fn; } };
  window.go = { main: { App: new Proxy({
    async GetAppState() { return structuredClone(state); },
    async GetCredentials() { return { values: {}, savedSecrets: {} }; },
    async DeployAdminStep() { return { needed: false }; },
    async SaveCredentials(slug, values) {
      typed[slug] = values;
      if (slug === "mysterium" && values.MYST_EMAIL) state.inUse = [...state.inUse, slug];
    },
    async DeployService(slug, values) {
      typed[slug] = values;
      state.deployments = [...state.deployments, { slug, image: `fixture/${slug}:1`, status: "running", instances: 1 }];
      state.inUse = [...state.inUse, slug];
      return state.deployments.at(-1);
    },
    async DeployToWorker(slug) {
      state.workerTargets[0].services = [slug];
      state.inUse = [...state.inUse, slug];
      return { worker: "garage", containerId: "fixture" };
    },
  }, { get: (app, name) => async (...args) => app[name]?.(...args) ?? null }) } };

  const q = (selector, from = document) => from.querySelector(selector);
  const pause = () => new Promise((resolve) => setTimeout(resolve, 10));
  async function until(predicate, description) {
    for (let i = 0; i < 150; i++) {
      if (predicate()) return true;
      await pause();
    }
    throw Error("Waiting for " + description);
  }
  const card = (slug) => q(`[data-form-slug="${slug}"]`);
  const service = (slug) => services.find((item) => item.slug === slug);
  /** Every address a person can open or read on the card: link targets, text and tooltips. */
  const seen = (slug) => {
    const node = card(slug);
    if (!node) return "";
    const attrs = [...node.querySelectorAll("*")].flatMap((el) => ["data-url", "href", "title", "aria-label", "value"].map((name) => el.getAttribute(name) || ""));
    return [node.textContent, ...attrs, ...[...node.querySelectorAll("input")].map((input) => input.value)].join("\n");
  };
  const has = (slug, url) => seen(slug).includes(url);
  const signup = (slug) => has(slug, service(slug).referral.signupUrl);
  const dashboard = (slug) => [...card(slug).querySelectorAll("[data-url]")].some((el) => el.dataset.url === service(slug).cashout.dashboardUrl);
  const reward = (slug) => [...card(slug).querySelectorAll("[data-daily-reward] [data-url]")].length > 0;
  const status = (slug) => q(`[data-deploy-panel="${slug}"] [data-deploy-notice]`)?.dataset.deployNotice;
  async function open(slug) {
    q('[data-view="catalog"]').click();
    await until(() => q(`[data-service="${slug}"]`), `catalog row ${slug}`);
    q(`[data-service="${slug}"]`).click();
    await until(() => card(slug) && q('[data-wizard-action="deploy"]', card(slug)), `setup card ${slug}`);
    await pause();
  }
  const backendChanged = async () => { events["deployment:changed"]?.(); await pause(); await pause(); };

  async function exercise() {
    await until(() => q('[data-view="catalog"]'), "dashboard");
    const out = {};

    // Deploy on this computer: the signup goes, the account links and the device step come.
    const uuid = "sdk-node-" + "a".repeat(32);
    await open("earnapp");
    out.beforeDeploySignup = signup("earnapp") && !dashboard("earnapp");
    q('[data-wizard-env="EARNAPP_UUID"]', card("earnapp")).value = uuid;
    q('[data-wizard-action="deploy"]', card("earnapp")).click();
    const deviceUrl = service("earnapp").deviceLink.url.replace("${EARNAPP_UUID}", uuid);
    await until(() => status("earnapp") === "ok" && q('[data-deploy-panel="earnapp"]').textContent.includes(deviceUrl), "deploy note with the device step").catch(() => {});
    out.deployDeviceStep = q('[data-deploy-panel="earnapp"]')?.textContent.includes(deviceUrl) || false;
    out.deployNoSignup = !signup("earnapp");
    out.deployDashboard = dashboard("earnapp");
    out.deployKeepsInput = q('[data-wizard-env="EARNAPP_UUID"]', card("earnapp")).value === uuid;

    // The next read cannot decide: the note stays, its device step and every link go.
    state.inUseUnknown = ["earnapp"];
    state.inUse = state.inUse.filter((slug) => slug !== "earnapp");
    await backendChanged();
    out.unknownDropsDeviceStep = status("earnapp") === "ok" && !has("earnapp", "https://earnapp.com/r/") && !signup("earnapp") && !dashboard("earnapp");
    // In use again: the device step is back, from the current state.
    state.inUseUnknown = [];
    state.inUse = [...state.inUse, "earnapp"];
    await backendChanged();
    out.inUseAgainDeviceStep = q('[data-deploy-panel="earnapp"]')?.textContent.includes(deviceUrl) || false;

    // Removed while the card is open: the note, its device step and the account links go.
    state.deployments = state.deployments.filter((item) => item.slug !== "earnapp");
    state.inUse = state.inUse.filter((slug) => slug !== "earnapp");
    await backendChanged();
    out.removalDropsDeviceStep = !has("earnapp", deviceUrl) && !has("earnapp", "https://earnapp.com/r/");
    out.removalDropsNote = status("earnapp") !== "ok";
    out.removalSignupBack = signup("earnapp") && !dashboard("earnapp");
    out.removalKeepsInput = q('[data-wizard-env="EARNAPP_UUID"]', card("earnapp")).value === uuid;

    // A read with a balance puts it in use (the backend's decision) while the card is open.
    state.inUse = [...state.inUse, "earnapp"];
    state.summary = { breakdown: [{ platform: "earnapp", balance: 1.5, currency: "USD" }] };
    await backendChanged();
    out.balanceSwapsLinks = !signup("earnapp") && dashboard("earnapp");
    out.balanceNoStaleDeviceStep = !has("earnapp", deviceUrl);

    // Save an account: the links swap and the typed value stays.
    await open("mysterium");
    out.beforeSaveSignup = signup("mysterium") && !dashboard("mysterium");
    q('[data-wizard-env="MYST_EMAIL"]', card("mysterium")).value = "me@example.com";
    q('[data-wizard-env="MYST_EMAIL"]', card("mysterium")).dataset.edited = "true";
    q('[data-wizard-action="save"]', card("mysterium")).click();
    await until(() => q('[data-output-slug="mysterium"]')?.textContent.startsWith("Credentials saved."), "save note");
    await until(() => !signup("mysterium"), "links after save").catch(() => {});
    out.saveNoSignup = !signup("mysterium");
    out.saveDashboard = dashboard("mysterium");
    out.saveKeepsInput = q('[data-wizard-env="MYST_EMAIL"]', card("mysterium")).value === "me@example.com";

    // A deploy to a worker only.
    await open("honeygain");
    out.beforeWorkerSignup = signup("honeygain") && !dashboard("honeygain") && !reward("honeygain");
    q('[data-wizard-env="HONEYGAIN_EMAIL"]', card("honeygain")).value = "me@example.com";
    const where = q("[data-wizard-where]", card("honeygain"));
    where.value = "23";
    where.dispatchEvent(new Event("change", { bubbles: true }));
    q('[data-wizard-action="deploy"]', card("honeygain")).click();
    await until(() => status("honeygain") === "ok", "worker deploy note");
    await until(() => !signup("honeygain"), "links after the worker deploy").catch(() => {});
    out.workerNoSignup = !signup("honeygain");
    out.workerDashboard = dashboard("honeygain") && reward("honeygain");

    // The next read cannot decide: no provider link at all.
    state.inUse = state.inUse.filter((slug) => slug !== "honeygain");
    state.inUseUnknown = ["honeygain"];
    await backendChanged();
    const hg = service("honeygain");
    out.unknownNoLinks = ![hg.referral.signupUrl, hg.cashout.dashboardUrl, hg.dailyReward.url].some((url) => [...card("honeygain").querySelectorAll("[data-url]")].some((el) => el.dataset.url === url) || has("honeygain", url));
    return out;
  }
  window.addEventListener("load", async () => {
    try {
      document.querySelector("#result").textContent = JSON.stringify(await exercise());
    } catch (error) {
      document.querySelector("#result").textContent = JSON.stringify({ error: String(error) });
    }
  });
}

function run(bundle, temp, name) {
  const page = join(temp, `${name}.html`);
  writeFileSync(page, `<!doctype html><div id="app"></div><pre id="result"></pre>
    <script>(${livePage})(${JSON.stringify(services)})</script>
    <script type="module">${bundle.replaceAll("</script", "<\\/script")}</script>`);
  const html = execFileSync(process.env.CHROME_BIN, [
    "--headless", "--disable-background-networking", "--no-first-run",
    "--user-data-dir=" + join(temp, `profile-${name}`), "--virtual-time-budget=20000",
    "--dump-dom", pathToFileURL(page).href,
  ], { encoding: "utf8", timeout: 120_000, maxBuffer: 8_000_000, stdio: ["ignore", "pipe", "ignore"] });
  return JSON.parse(html.match(/<pre id="result">(.*?)<\/pre>/s)?.[1] || "{}");
}

const temp = mkdtempSync(join(tmpdir(), "cashpilot-referral-live-"));
try {
  // Not minified, so the mutations below can name the code they break.
  const dist = join(temp, "dist");
  execFileSync("npx", ["vite", "build", "--minify", "false", "--outDir", dist, "--emptyOutDir"], { cwd: FRONTEND, stdio: ["ignore", "ignore", "inherit"] });
  const asset = readdirSync(join(dist, "assets")).find((name) => name.endsWith(".js"));
  const bundle = readFileSync(join(dist, "assets", asset), "utf8");

  const good = run(bundle, temp, "real");
  const keys = Object.keys(good);
  assert.ok(!good.error, `the live page ran: ${good.error}`);
  const red = keys.filter((key) => good[key] !== true);
  assert.deepEqual(red, [], `every transition holds on the real app: ${JSON.stringify(good)}`);
  console.log(`referral live DOM: ${keys.length} transitions passed`);

  // Each break must turn the transition it breaks red.
  const MUTATIONS = {
    "no redraw after a save or deploy": ["function redrawWizardLinks(slug) {", "function redrawWizardLinks(slug) {\n  return;", ["saveNoSignup", "workerNoSignup"]],
    "no read after a save": [/(credentialsSaved"\);\s*try \{\s*)await loadAppState(?:\$\d+)?\(\);/, "$1await Promise.resolve();", ["saveNoSignup", "saveDashboard"]],
    "the note outlives a removal": ["if (link?.seenInUse && inUse === false) {", "if (false) {", ["removalDropsNote"]],
    // As it was: drawn right after a deploy, always as in use.
    "the device step ignores the state": [/if \(!link \|\| !id \|\| inUse !== true\) return "";([\s\S]*?accountLink\(service, link\.url, )inUse\)/, 'if (!link || !id) return "";$1true)', ["unknownDropsDeviceStep"]],
    "no redraw on a backend change": ["if (linksChanged) {", "if (false) {", ["removalSignupBack", "balanceSwapsLinks", "unknownNoLinks"]],
    "unknown reads as not in use": ["if (snap.inUseAllUnknown || (snap.inUseUnknown || []).includes(slug)) return null;", "", ["unknownNoLinks"]],
  };
  let failed = 0;
  for (const [name, [old, replacement, expect]] of Object.entries(MUTATIONS)) {
    const count = typeof old === "string" ? bundle.split(old).length - 1 : (bundle.match(new RegExp(old.source, "g")) || []).length;
    if (count !== 1) {
      console.error(`FAIL  control "${name}" still applies`);
      failed++;
      continue;
    }
    const broken = run(bundle.replace(old, replacement), temp, name.replaceAll(" ", "-"));
    const turned = expect.filter((key) => broken[key] === false);
    if (turned.length === 0) {
      console.error(`FAIL  control "${name}" turns ${expect.join(" or ")} red\n      ${JSON.stringify(broken)}`);
      failed++;
    }
  }
  if (failed) process.exit(1);
  console.log(`referral live DOM: ${Object.keys(MUTATIONS).length} controls turn red`);
} finally {
  rmSync(temp, { recursive: true, force: true });
}
