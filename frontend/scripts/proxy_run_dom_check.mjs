// Run after `npm run harness:build` and `npx vite build`, with CHROME_BIN set:
// npm run test:dom
// CHROME_BIN=/path/to/chrome node scripts/proxy_run_dom_check.mjs [dist]
//
// DI-24. The "Run a copy through this proxy" form on the Fleet page drew the
// proxy picker 130 px wide, so three proxies named 203.0.113.20:1080,
// 203.0.113.21:1080 and 203.0.113.22:8080 all read "203.0.113.2(" and nobody
// could tell which one a copy would use. This draws the real form with the
// app's built stylesheet in Chromium, at the width the Fleet card has on a
// desktop window, and checks that the chosen proxy's whole name fits.
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { pathToFileURL } from "node:url";
import { renderProxiesSection } from "../.harness-build/render/proxies.js";

const [dist = "dist"] = process.argv.slice(2);
assert.ok(process.env.CHROME_BIN, "Set CHROME_BIN to your Chromium executable.");

const cap = { enabled: false, capBytes: 0, thresholdPct: 90, resetDay: 0, usedBytes: 0, periodStart: "", cappedAt: "", capReason: "" };
const proxy = (id, host, port) => ({
  id, name: `${host}:${port}`, kind: "socks5", host, port, exitNode: "", loginServer: "", rotating: false,
  secrets: { username: true, password: true, auth_key: false },
  cap, lastExitIp: "", lastCountry: "", lastCheckedAt: "", lastTest: null, copies: [],
});
const html = renderProxiesSection({
  proxies: [proxy(1, "203.0.113.20", 1080), proxy(2, "203.0.113.21", 1080), proxy(3, "203.0.113.22", 8080)],
  candidates: [{ slug: "tau-box", name: "tau-box", refusal: "" }],
  tunnelImage: "drumsergio/cashpilot-tunnel:1.66.0", tunnelImageError: "",
}, null);

// Measures, for each proxy picker option, whether its text fits inside the
// select once the select's padding and arrow are taken off.
function measure() {
  const select = document.querySelector("[data-proxy-run-proxy]");
  const style = getComputedStyle(select);
  const context = document.createElement("canvas").getContext("2d");
  context.font = `${style.fontWeight} ${style.fontSize} ${style.fontFamily}`;
  // Chromium draws the arrow inside the select's padding box on the right.
  const arrow = 20;
  const room = select.clientWidth - parseFloat(style.paddingLeft) - parseFloat(style.paddingRight) - arrow;
  const options = [...select.options].map((option) => ({ text: option.text, width: Math.ceil(context.measureText(option.text).width) }));
  document.querySelector("#result").textContent = JSON.stringify({ room, options });
}

const css = readdirSync(join(dist, "assets")).filter((name) => name.endsWith(".css"))
  .map((name) => readFileSync(join(dist, "assets", name), "utf8")).join("\n");
const temp = mkdtempSync(join(tmpdir(), "cashpilot-proxy-run-"));
let failed = false;
try {
  const page = join(temp, "test.html");
  // 860 px is the Fleet card on a 1280 px window once the sidebar and the
  // page padding are taken off.
  writeFileSync(page, `<!doctype html><style>${css}</style>
    <div style="width: 860px">${html}</div><pre id="result"></pre>
    <script>(${measure})()</script>`);
  const dom = execFileSync(process.env.CHROME_BIN, [
    "--headless", "--disable-background-networking", "--no-first-run", "--window-size=1280,900",
    "--user-data-dir=" + join(temp, "profile"), "--virtual-time-budget=5000",
    "--dump-dom", pathToFileURL(page).href,
  ], { encoding: "utf8", timeout: 120_000, maxBuffer: 8_000_000, stdio: ["ignore", "pipe", "ignore"] });
  const result = JSON.parse(dom.match(/<pre id="result">(.*?)<\/pre>/s)?.[1] || "{}");
  assert.equal(result.options?.length, 3, `expected three proxies in the picker, got ${JSON.stringify(result)}`);
  for (const option of result.options) {
    if (option.width > result.room) {
      failed = true;
      console.error(`proxy run DOM: FAIL "${option.text}" needs ${option.width} px, the picker shows ${result.room} px`);
    }
  }
  if (!failed) console.log(`proxy run DOM: every proxy name fits (${result.room} px of room)`);
} finally {
  rmSync(temp, { recursive: true, force: true });
}
if (failed) process.exit(1);
