// Run after Vite builds the frontend with CHROME_BIN set:
// npm run test:dom
// CHROME_BIN=/path/to/chrome node scripts/field_help_dom_check.mjs [dist]
//
// A field's guidance is text under its input (render/fields.ts fieldGuidance), so
// it stays on screen while the user types. Draw the real wizard in Chromium at the
// app's default and minimum window sizes (window_fit.go), type into the field, and
// measure: the guidance is still shown, keeps its links' words with no address,
// stays inside its card, does not overflow, and overlaps neither the input nor the
// secret hint under it. A catalog link in it never becomes an element.
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { pathToFileURL } from "node:url";

const [dist = "dist"] = process.argv.slice(2);
assert.ok(process.env.CHROME_BIN, "Set CHROME_BIN to your Chromium executable.");

function scenario() {
  const description = "Your Repocket API key — sign in to Repocket, open Bandwidth sharing, and copy the API key shown under Use this API key with Docker (this is NOT your account password). The key is on <a href=\"https://app.repocket.com/dashboard/bandwidth\" onclick=\"window.clicked=1\">the dashboard</a>; sign up with <a href=\"https://link.repocket.com/r/b1zMxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx\">this link</a> <a href=\"javascript:window.clicked=2\">x</a> <script>window.clicked=3<\/script>"; // <\/ keeps the inline <script> it is drawn into open
  const state = {
    config: { firstRunComplete: true, displayCurrency: "USD" }, deployments: [], notifications: [],
    runtime: { available: true, nativeAvailable: false, message: "" },
    services: [{ slug: "repocket", name: "Repocket", category: "bandwidth", status: "active",
      website: "https://repocket.com", referral: { signupUrl: "https://link.repocket.com/r/b1zMxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx", code: "b1zMxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx" }, cashout: { dashboardUrl: "https://app.repocket.com/dashboard/wallet" },
      docker: { image: "repocket/repocket:1.2.0", env: [
        { key: "RP_API_KEY", label: "API Key (UUIDv4, not your password)", required: true, secret: true, description },
      ] } }],
  };
  window.runtime = { EventsOnMultiple() { return () => {}; } };
  window.go = { main: { App: new Proxy({
    GetAppState: () => structuredClone(state),
    GetCredentials: () => ({ values: {}, savedSecrets: {} }),
  }, { get: (app, name) => async (...args) => app[name]?.(...args) ?? null }) } };

  const q = (selector) => document.querySelector(selector);
  // Whether text names host or a subdomain of it as a word, wherever it sits.
  const namesHost = (text, host) => String(text).toLowerCase().split(/[^a-z0-9.-]+/)
    .some((word) => word === host || word.endsWith("." + host));
  async function until(predicate, label, tries = 200) {
    for (let i = 0; i < tries; i++) {
      if (predicate()) return;
      await new Promise((resolve) => setTimeout(resolve, 10));
    }
    throw Error("Waiting for " + label);
  }
  async function exercise() {
    await until(() => q('[data-view="catalog"]'), "the catalog navigation");
    q('[data-view="catalog"]').click();
    await until(() => q("[data-service]"), "a catalog row");
    q("[data-service]").click();
    await until(() => q('[data-wizard-env="RP_API_KEY"]'), "the API key input");
    const input = q('[data-wizard-env="RP_API_KEY"]');
    input.focus();
    input.value = "0b1c2d3e-4f50-4a6b-8c7d-9e0f1a2b3c4d";
    input.dispatchEvent(new Event("input", { bubbles: true }));
    await new Promise((resolve) => setTimeout(resolve, 300));
    const field = q('[data-wizard-env="RP_API_KEY"]');
    const label = field.closest("label");
    const help = label.querySelector(".field-help");
    const secret = label.querySelector("small.muted");
    const card = field.closest(".wizard-setup-card");
    const box = (el) => el.getBoundingClientRect();
    const [i, h, s, c] = [box(field), box(help), box(secret), box(card)];
    return {
      typed: field.value.length > 0,
      placeholderEmpty: field.placeholder === "",
      shown: getComputedStyle(help).display !== "none" && getComputedStyle(help).visibility !== "hidden" && h.height > 0 && h.width > 0,
      // Field help shows in every state, in use too, so no address of the provider
      // shows in it: each link keeps its words only. The referral signup is the signup
      // strip's job, before use only.
      noAddress: help.textContent.includes("sign up with this link") && help.textContent.includes("on the dashboard;")
        && !namesHost(help.textContent, "repocket.com"),
      namesHostControl: namesHost("https://evil.example/?link.repocket.com", "repocket.com"),
      belowInput: h.top >= i.bottom - 0.5,
      aboveSecretHint: h.bottom <= s.top + 0.5,
      insideCard: h.left >= c.left - 0.5 && h.right <= c.right + 0.5,
      noOverflow: help.scrollWidth <= help.clientWidth + 1,
      pageFits: document.documentElement.scrollWidth <= window.innerWidth,
      noLinkOrScript: card.querySelectorAll("a, script").length === 0 && !window.clicked,
      viewport: [window.innerWidth, window.innerHeight],
      help: { width: Math.round(h.width), height: Math.round(h.height) },
    };
  }
  exercise().then(
    (result) => { q("#result").textContent = JSON.stringify(result); },
    (error) => { q("#result").textContent = JSON.stringify({ error: String(error) }); },
  );
}

const index = readFileSync(join(dist, "index.html"), "utf8");
const [, asset] = index.match(/src="\/(assets\/[^"]+\.js)"/);
const bundle = readFileSync(join(dist, asset), "utf8");
const cssAsset = index.match(/href="\/(assets\/[^"]+\.css)"/)?.[1];
const css = cssAsset ? readFileSync(join(dist, cssAsset), "utf8") : "";
// window_fit.go: windowWidth x windowHeight, windowMinWidth x windowMinHeight.
const sizes = [[1200, 800], [900, 640]];
let failed = false;
for (const [width, height] of sizes) {
  const dir = mkdtempSync(join(tmpdir(), "cashpilot-fieldhelp-"));
  try {
    const page = join(dir, "test.html");
    writeFileSync(page, `<!doctype html><style>${css}</style><div id="app"></div><pre id="result"></pre>
      <script>(${scenario})()</script>
      <script type="module">${bundle.replaceAll("</script", "<\\/script")}</script>`);
    const html = execFileSync(process.env.CHROME_BIN, [
      "--headless", "--disable-background-networking", "--no-first-run", "--hide-scrollbars",
      `--window-size=${width},${height}`,
      "--user-data-dir=" + join(dir, "profile"), "--virtual-time-budget=20000",
      "--dump-dom", pathToFileURL(page).href,
    ], { encoding: "utf8", timeout: 120_000, maxBuffer: 8_000_000, stdio: ["ignore", "pipe", "ignore"] });
    const got = JSON.parse(html.match(/<pre id="result">(.*?)<\/pre>/s)?.[1] || "{}");
    const { viewport, help, ...flags } = got;
    assert.deepEqual(flags, {
      typed: true, placeholderEmpty: true, shown: true, noAddress: true, belowInput: true,
      aboveSecretHint: true, insideCard: true, noOverflow: true, pageFits: true, noLinkOrScript: true,
      namesHostControl: true,
    });
    console.log(`field help DOM: ${width}x${height} passed (viewport ${viewport.join("x")}, help ${help.width}x${help.height})`);
  } catch (error) {
    failed = true;
    console.error(`field help DOM: ${width}x${height} failed\n${error.message}`);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
}
if (failed) process.exit(1);
