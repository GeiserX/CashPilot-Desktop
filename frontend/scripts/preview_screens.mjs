// Draw every screen of the built app with invented data, in headless Chrome:
//
//   npx vite build
//   CHROME_BIN=/path/to/chrome node scripts/preview_screens.mjs [out] [view...]
//
// PREVIEW_WINDOW=1280,2400 draws a taller window, to see a long page whole.
//
// For each view it writes three files:
//   <view>.png         a screenshot
//   <view>.html        the #app element once the view has settled
//   <view>.calls.json  every Go binding the screen called, and every backend
//                      event it subscribed to, in order
//
// Nothing here talks to Go: window.go is a fake that answers every binding
// from the invented state below, so the screens draw on any machine, and
// nothing real (box names, addresses, earnings) can end up in a picture. The
// user agent is pinned to macOS, so the window controls are the same on every
// host.
//
// Its main use is a refactor of main.ts: draw before and after the change and
// diff the .html and .calls.json files. The capture fails, rather than saving
// the wrong page, when the view never opens, when its marker is missing, or
// when a binding call is still pending at the end. What it cannot see is a
// listener that is wired but never clicked: markup and calls show what a screen
// draws and asks for, not what its buttons do. The DOM checks (npm run
// test:dom) and a review of the move cover that.
import assert from "node:assert/strict";
import { execFile } from "node:child_process";
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { createServer } from "node:http";
import { tmpdir } from "node:os";
import { extname, isAbsolute, join, normalize, relative, resolve } from "node:path";
import { promisify } from "node:util";

// What proves each view is on screen: a selector that only it draws.
const MARKERS = {
  onboarding: ".gate-steps",
  dashboard: '[data-view="dashboard"][aria-current="page"]',
  catalog: '[data-view="catalog"][aria-current="page"]',
  wizard: '[data-view="wizard"][aria-current="page"]',
  import: "#import-input",
  fleet: '[data-view="fleet"][aria-current="page"]',
  activity: "#activity-toggle",
  settings: "#image-updates-mode",
  runtime: '.topbar-runtime.active',
  security: '[data-view="security"][aria-current="page"]',
};
const VIEWS = Object.keys(MARKERS);
const MAC_AGENT = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko)";
const [outArg = "preview", ...picked] = process.argv.slice(2);
const views = picked.length ? picked : VIEWS;
for (const view of views) assert.ok(VIEWS.includes(view), `Unknown view ${view}; choose from ${VIEWS.join(", ")}`);
assert.ok(process.env.CHROME_BIN, "Set CHROME_BIN to your Chromium executable.");
const dist = resolve(process.env.DIST || "dist");
const out = resolve(outArg);
mkdirSync(out, { recursive: true });

// Runs in the page, before the app's entry script. Everything it needs is inside it.
function fixture(view, marker) {
  // One fixed moment, so "5 minutes ago" and chart days draw the same each run.
  const NOW = Date.UTC(2026, 10, 20, 10, 30, 0);
  const RealDate = Date;
  globalThis.Date = class extends RealDate {
    constructor(...args) { super(...(args.length ? args : [NOW])); }
    static now() { return NOW; }
  };
  const iso = (minutesAgo) => new RealDate(NOW - minutesAgo * 60_000).toISOString();

  const env = (key, label, extra = {}) => ({ key, label, required: true, secret: false, description: "", default: "", ...extra });
  const service = (slug, name, category, signupUrl, code, image, extra = {}) => ({
    name, slug, category, status: "active", website: signupUrl, supportUrl: "",
    description: `${name} pays for a share of this computer's spare capacity.`,
    shortDescription: `Share spare ${category === "storage" ? "disk" : "bandwidth"} with ${name}.`,
    referral: { signupUrl, code, program: true, bonus: { referrer: "10%", referee: "$5" } },
    docker: {
      image, imageByArch: null, platforms: ["linux/amd64", "linux/arm64"], ports: null, volumes: null,
      criticalVolumes: null, command: "", networkMode: "", capAdd: null, devices: null, healthSignals: null,
      advertisedAddressEnv: "", privileged: false, stopTimeout: 0, setup: "", notes: "",
      env: [env("EMAIL", "Account email"), env("PASSWORD", "Account password", { secret: true })],
    },
    requirements: {
      residentialIp: true, vpsIp: false, devicesPerAccount: 10, devicesPerIp: 1, containerProhibited: false,
      minBandwidth: "", gpu: false, minStorage: "", note: "", noteColumn: "",
    },
    payment: { methods: ["PayPal"], cryptoToken: "", minimumPayout: "$20", currency: "USD", frequency: "on request" },
    earnings: { monthlyLow: 1, monthlyHigh: 6, currency: "USD", per: "device", notes: "" },
    cashout: { method: "PayPal", dashboardUrl: signupUrl, minAmount: 20, currency: "USD", notes: "" },
    platforms: ["linux", "macos", "windows"],
    collector: { type: "api", notes: "", credentialHint: "", perNodeEarnings: false },
    payout: { model: "account", chain: "", addressEnv: "", addressSource: "", notes: "" },
    disclosure: { sells: "Bandwidth", thirdPartyTraffic: "yes", dataCollected: "", ispRisk: "low", accountRules: "" },
    deviceLink: null, resurrectionChecked: "", manualOnly: false,
    ...extra,
  });
  // Public catalog entries, with their catalog referral links.
  const services = [
    service("honeygain", "Honeygain", "bandwidth", "https://dashboard.honeygain.com/ref/SERGIB4014", "SERGIB4014", "honeygain/honeygain:1.0"),
    service("earnapp", "EarnApp", "bandwidth", "https://earnapp.com/i/TSMD9wSm", "TSMD9wSm", "drumsergio/cashpilot-earnapp:1.0"),
    service("mysterium", "MystNodes", "bandwidth", "https://mystnodes.co/?referral_code=do7v7YOoBBpbOstKQovX2pUvZYKia4ZhH3QIdNtE", "do7v7YOoBBpbOstKQovX2pUvZYKia4ZhH3QIdNtE", "mysteriumnetwork/myst:1.0"),
    service("storj", "Storj", "storage", "https://storj.dev/node/get-started/setup", "", "storjlabs/storagenode:1.0"),
    service("bitping", "Bitping", "bandwidth", "https://app.bitping.com", "", "bitping/bitpingd:1.0"),
  ];
  const deployment = (slug, status, cpu, mem) => ({
    slug, containerId: `${slug}0123456789ab`, name: `cashpilot-${slug}`, image: services.find((s) => s.slug === slug).docker.image,
    status, runtime: "docker", cpuPercent: cpu, memoryMb: mem, customImage: "", instances: 1,
  });
  const cashout = (percent) => ({ minAmount: 20, currency: "USD", percent, eligible: percent >= 100, comparable: true, method: "PayPal", dashboardUrl: "", notes: "" });
  const earning = (platform, name, balance, percent, error = "") => ({ platform, name, balance, currency: "USD", balanceDisplay: balance, convertible: true, error, cashout: cashout(percent) });
  const daily = Array.from({ length: 30 }, (_, i) => ({ day: new RealDate(NOW - (29 - i) * 86_400_000).toISOString().slice(0, 10), amount: 0.4 + ((i * 7) % 5) / 10 }));
  const runtime = { available: true, nativeAvailable: false, nativeServices: null, kind: "docker", reason: "", message: "", version: "27.3.1", context: "default", tools: { docker: "27.3.1" } };
  const onboarding = view === "onboarding";

  const state = {
    config: {
      firstRunComplete: !onboarding, displayCurrency: "USD", runtimeProvider: "docker", autoUpdate: true, hostnamePrefix: "cashpilot",
      collectIntervalMinutes: 60, timezone: "UTC", fleetApiKey: "", fleetBindAddress: "127.0.0.1", fleetPort: 8090, mode: onboarding ? "" : "lead",
    },
    runtime,
    services,
    deployments: [deployment("honeygain", "running", 1.2, 48), deployment("earnapp", "running", 0.8, 61), deployment("mysterium", "running", 3.4, 120), deployment("storj", "exited", 0, 0)],
    outdatedServices: [],
    health: { honeygain: { score: 98, uptimePercent: 99.6, samples: 720, restarts: 0, crashes: 0, stops: 1 } },
    producerStates: { honeygain: { slug: "honeygain", state: "earning", reasons: null } },
    earnings: [
      { platform: "honeygain", balance: 12.4, currency: "USD", createdAt: iso(30) },
      { platform: "earnapp", balance: 7.85, currency: "USD", createdAt: iso(30) },
      { platform: "mysterium", balance: 3.1, currency: "USD", createdAt: iso(30) },
    ],
    guides: [],
    notifications: [],
    currencies: ["USD", "EUR", "GBP"],
    summary: {
      displayCurrency: "USD", total: 23.35, totalKnown: true, today: 0.62, month: 14.2, todayChange: 4.1, monthChange: -2.3,
      breakdown: [earning("honeygain", "Honeygain", 12.4, 62), earning("earnapp", "EarnApp", 7.85, 79), earning("mysterium", "MystNodes", 3.1, 31), earning("storj", "Storj", 0, 0, "no reading yet")],
      points: [], daily, ratesStale: false, ratesUpdated: iso(45), paidOut: 40, earnedAllTime: 63.35, unpricedPayouts: 0,
    },
    serviceDetails: null, fleet: null, pairing: null, serverCommands: null, hostname: "example-pc",
    collectorFields: null, scaling: { honeygain: { max: 1, reason: "" } }, copies: null, addedDevices: null, retryingDevices: null,
    stateBackups: [], drift: null, isolation: null, route: null, reminders: null, stalls: [], stallsServer: "", workerTargets: [],
  };

  const settingsState = {
    environment: [
      { key: "HOSTNAME_PREFIX", label: "Hostname prefix", value: "cashpilot", source: "config", secret: false, readOnly: false, help: "" },
      { key: "HONEYGAIN_EMAIL", label: "Honeygain email", value: "someone@example.com", source: "keychain", secret: false, readOnly: false, help: "" },
    ],
    collectors: [
      { slug: "honeygain", name: "Honeygain", configured: true, collector: "api" },
      { slug: "earnapp", name: "EarnApp", configured: false, collector: "api" },
    ],
    config: state.config,
    ipChecks: {
      mode: "local",
      lists: ["dc", "dc_asn", "vpn", "vpn_asn", "tor", "drop", "drop_asn", "ipsum"].map((id) => ({ id, source: "dc_list", present: true, rows: 1200, ageSeconds: 3600 })),
      networks: { present: true, ageSeconds: 86_400, rows: 500_000 },
    },
  };
  // IP checks scores, on documentation addresses and invented networks.
  const ipFlags = (extra = {}) => ({ hosting: false, vpn: false, proxy: null, tor: false, abuse: false, ...extra });
  const ipScore = (ip, verdict, score, ipType, reasons, asn, flags = {}) => ({
    ip, verdict, score, ipType, flags: ipFlags(flags), reasons, mode: "local", state: "local_only",
    asn: asn ? { number: asn[0], name: asn[1], country: asn[2] } : null,
  });
  const homeLine = ipScore("203.0.113.7", "fair", 63, "residential", ["residential_asn"], [64500, "EXAMPLE-BROADBAND", "DE"]);
  const rented = ipScore("198.51.100.24", "poor", 27, "hosting", ["hosting_list"], [64501, "Example Cloud Hosting", "NL"], { hosting: true });
  const friend = ipScore("203.0.113.45", "fair", 63, "residential", ["residential_asn"], [64502, "EXAMPLE-FIBRE", "ES"]);
  const torExit = ipScore("192.0.2.66", "poor", 23, "hosting", ["tor_exit"], null, { tor: true });
  const noCap = { enabled: false, capBytes: 0, thresholdPct: 90, resetDay: 0, usedBytes: 0, periodStart: "", cappedAt: "", capReason: "" };
  const proxy = (id, name, kind, host, port, exitNode, exitIp, country, score, copies) => ({
    id, name, kind, host, port, exitNode, loginServer: "", rotating: false, secrets: { username: kind === "socks5", password: kind === "socks5", auth_key: kind === "tailscale" },
    cap: noCap, lastExitIp: exitIp, lastCountry: country, lastCheckedAt: iso(20), lastTest: { ok: true, at: iso(20), error: "" }, lastExitScore: score, copies,
  });
  const copy = (slug, name, exitIp, country, score) => ({ slug, name, status: "running", tunnelStatus: "running", exitIp, exitCountry: country, exitScore: score, stoppedByCap: false, tripped: false, reduced: [] });
  const proxiesState = {
    proxies: [
      proxy(1, "Rented SOCKS5", "socks5", "proxy.example.net", 1080, "", "198.51.100.24", "NL", rented, [copy("honeygain", "Honeygain", "198.51.100.24", "NL", rented)]),
      proxy(2, "Friend's line", "tailscale", "", 0, "friend-router", "203.0.113.45", "ES", friend, [copy("earnapp", "EarnApp", "203.0.113.45", "ES", friend)]),
      proxy(3, "Free proxy", "http", "free.example.org", 8080, "", "192.0.2.66", "", torExit, []),
    ],
    candidates: [], tunnelImage: "example/tunnel:1.0", tunnelImageError: "",
  };
  const fleetState = {
    workers: 3, mobiles: 1, online: 3, services: 5,
    devices: [
      // This computer, first, as GetFleetState sends it.
      { id: 0, name: "example-pc", kind: "desktop", endpoint: "local", os: "darwin", arch: "arm64", status: "online", services: ["honeygain", "earnapp", "mysterium", "storj"], lastSeen: iso(0), createdAt: "" },
      { id: 1, name: "garage-pi", kind: "worker", endpoint: "http://192.0.2.20:8081", os: "linux", arch: "arm64", status: "online", services: ["honeygain", "earnapp"], lastSeen: iso(2), createdAt: iso(60 * 24 * 30) },
      { id: 2, name: "attic-nuc", kind: "worker", endpoint: "http://192.0.2.21:8081", os: "linux", arch: "amd64", status: "online", services: ["storj"], lastSeen: iso(1), createdAt: iso(60 * 24 * 12) },
      { id: 3, name: "old-phone", kind: "mobile", endpoint: "", os: "android", arch: "arm64", status: "offline", services: [], lastSeen: iso(60 * 26), createdAt: iso(60 * 24 * 40) },
    ],
    uiUrl: "http://127.0.0.1:8090", localApiUrl: "http://127.0.0.1:8090/api",
    reach: { open: false, hubOff: false, thisPcOnly: true, notListening: false, listen: "127.0.0.1:8090", restartPending: false },
    apiKey: "example-fleet-key", apiListening: true, workerSnippet: "docker run -d example/worker", mobileSnippet: "example-mobile-snippet", workerCommands: null,
    thisLine: homeLine,
  };
  const activityView = {
    enabled: true, days: 1, rawHours: 48, lastWindow: NOW / 1000,
    round: { at: NOW / 1000, workerStatus: "ok", leftoverProbes: [] },
    networks: { present: true, ageSeconds: 3600, rows: 1200 }, networksEnabled: true,
    containers: [{
      container: "cashpilot-honeygain", status: "ok", reason: "", members: [], networkMode: "bridge", listenPorts: [],
      lastWindow: NOW / 1000, estMax: 12, remotesTotal: 40, truncated: false, opensLast: 30, attemptFailsLast: 1,
      series: Array.from({ length: 24 }, (_, i) => ({ t: NOW / 1000 - (23 - i) * 3600, opens: 10 + (i % 6), attemptFails: i % 3 ? 0 : 1, estMax: 8 + (i % 4) })),
      topPorts: [{ value: "443", sightings: 120 }], topAsn: [{ value: "AS64500", sightings: 80 }], topCc: [{ value: "DE", sightings: 60 }],
      classes: { web: 90 }, dirs: { out: 100 }, alerts: 0,
    }],
    alerts: [],
  };
  const answers = {
    GetAppState: () => structuredClone(state),
    GetLanguageState: () => ({ preference: "", active: "en", system: "en", languages: [{ code: "en", name: "English" }, { code: "es", name: "Español" }] }),
    SetupResume: () => null,
    UnfinishedRestores: () => [],
    // A full reading, as host_check.go sends it on macOS: no checklist.
    HostCheck: () => ({ facts: {}, runtime: structuredClone(runtime), runtimeNotice: null, steps: null, setupFinished: false }),
    GetSettingsState: () => structuredClone(settingsState),
    GetFleetState: () => structuredClone(fleetState),
    GetProxiesState: () => structuredClone(proxiesState),
    GetActivity: () => structuredClone(activityView),
    GetModeState: () => ({ mode: "lead", name: "example-pc", pairing: null, hubOn: true, hubDevices: ["garage-pi", "attic-nuc"] }),
    GetImageUpdates: () => ({ settings: { mode: "notify" }, rows: [] }),
    BackgroundHelperStatus: () => ({ installed: true, running: true, label: "com.example.helper" }),
    ListCustomServices: () => [],
    GetUsage: (days) => ({ days: days ?? 7, step: 3600, hours: [], containers: [], container: "", cpuPercent: [], memoryMb: [], rxRate: [], txRate: [], rxBytes: [], txBytes: [], trafficPartial: [], cpuPartial: [], memoryPartial: [] }),
    GetCredentials: () => ({ values: {}, savedSecrets: {} }),
    ListPayouts: () => [],
    SecureVMStatus: () => ({
      platform: "darwin", available: true, unavailable: "", installed: false, updateNeeded: false, unfinished: false, network: "absent", fence: "unproven",
      reason: "", changes: null, provedAt: "", proving: false, blocked: null, blockedSince: "", busy: "", step: "", fraction: 0, lastError: "", startError: "",
      guestLimit: false, freeDisk: 200e9, lowDisk: false, cost: { memoryGb: 4, cores: 2, diskGb: 40, downloadGb: 1.2 }, proof: null, apps: [],
    }),
    PreflightService: () => ({ findings: [], ok: true }),
  };
  // Every binding call and event subscription, for the .calls.json diff. A
  // binding with no answer above resolves to null, as an unset Go pointer does,
  // and is still recorded, so a call the app should not make shows up.
  const calls = [];
  let pending = 0;
  window.runtime = {
    EventsOnMultiple(name) { calls.push(`event ${name}`); return () => {}; },
    EventsOff() {}, BrowserOpenURL() {}, Quit() {}, WindowMinimise() {}, WindowToggleMaximise() {},
  };
  window.go = { main: { App: new Proxy({}, { get: (_app, name) => async (...args) => {
    calls.push(`${String(name)}(${args.length})${answers[name] ? "" : " -> null"}`);
    pending++;
    try {
      return answers[name] ? await answers[name](...args) : null;
    } finally {
      setTimeout(() => pending--, 0);
    }
  } }) } };

  // Open the view the way a person would: click through to it. Import has no
  // tab; its button is on the Settings page.
  const clicks = { onboarding: [], dashboard: [], import: ["settings", "import"] }[view] ?? [view];
  const finish = (result) => {
    const meta = document.createElement("meta");
    meta.id = "preview-result";
    const app = document.querySelector("#app");
    const html = app ? app.outerHTML : "";
    const bytes = new TextEncoder().encode(JSON.stringify({ ...result, calls, html }));
    let binary = "";
    for (let i = 0; i < bytes.length; i += 8192) binary += String.fromCharCode(...bytes.subarray(i, i + 8192));
    meta.content = btoa(binary);
    document.head.appendChild(meta);
  };
  let quiet = 0;
  let ticks = 0;
  const settle = () => {
    // Settled: the marker is on screen and no binding call has been pending for
    // 20 ticks in a row.
    ticks++;
    quiet = pending === 0 ? quiet + 1 : 0;
    if (quiet >= 20 && document.querySelector(marker)) return finish({ ok: true });
    if (ticks > 400) return finish({ ok: false, why: pending ? `${pending} binding call(s) still pending` : `marker ${marker} never appeared` });
    setTimeout(settle, 10);
  };
  const next = () => {
    const target = clicks.shift();
    if (!target) return settle();
    let tries = 0;
    const open = () => {
      const button = document.querySelector(`[data-view="${target}"]`);
      if (button && pending === 0) { button.click(); setTimeout(next, 50); }
      else if (++tries > 200) finish({ ok: false, why: `no [data-view="${target}"] button to open the view` });
      else setTimeout(open, 20);
    };
    open();
  };
  setTimeout(next, 50);
}

// Serve the built app as Wails does, from /, so its fonts and chunks load. The
// page gets the fixture before the app's entry script.
const index = readFileSync(join(dist, "index.html"), "utf8");
const TYPES = { ".js": "text/javascript", ".css": "text/css", ".woff2": "font/woff2", ".woff": "font/woff", ".svg": "image/svg+xml", ".png": "image/png" };
const server = createServer((request, response) => {
  const url = new URL(request.url, "http://localhost");
  if (url.pathname === "/" || url.pathname === "/index.html") {
    const view = url.searchParams.get("view");
    const page = index.replace("<script", `<script>(${fixture})(${JSON.stringify(view)}, ${JSON.stringify(MARKERS[view])})</script><script`);
    response.writeHead(200, { "content-type": "text/html" }).end(page);
    return;
  }
  const file = normalize(join(dist, decodeURIComponent(url.pathname)));
  const inside = relative(dist, file);
  if (inside.startsWith("..") || isAbsolute(inside)) return response.writeHead(403).end();
  // Read first: a missing file (Chrome asks for /favicon.ico) is a 404, never a
  // second writeHead after the 200, which newer Node versions throw on.
  let body;
  try {
    body = readFileSync(file);
  } catch {
    response.writeHead(404).end();
    return;
  }
  response.writeHead(200, { "content-type": TYPES[extname(file)] || "application/octet-stream" }).end(body);
});
await new Promise((done) => server.listen(0, "127.0.0.1", done));
const base = `http://127.0.0.1:${server.address().port}/`;
const temp = mkdtempSync(join(tmpdir(), "cashpilot-preview-"));
const failures = [];
try {
  for (const view of views) {
    const chrome = (...flags) => promisify(execFile)(process.env.CHROME_BIN, [
      "--headless", "--disable-background-networking", "--no-first-run", "--hide-scrollbars",
      "--force-device-scale-factor=1", `--window-size=${process.env.PREVIEW_WINDOW || "1280,900"}`, `--user-agent=${MAC_AGENT}`,
      `--user-data-dir=${join(temp, "profile")}`, "--virtual-time-budget=10000",
      ...flags, `${base}?view=${view}`,
    ], { encoding: "utf8", maxBuffer: 64 * 1024 * 1024 });
    const { stdout } = await chrome("--dump-dom");
    const meta = stdout.match(/<meta id="preview-result" content="([^"]*)">/);
    const result = meta ? JSON.parse(Buffer.from(meta[1], "base64").toString("utf8")) : { ok: false, why: "the page never finished (no result)" };
    if (!result.ok) {
      failures.push(`${view}: ${result.why}`);
      continue;
    }
    await chrome(`--screenshot=${join(out, `${view}.png`)}`);
    writeFileSync(join(out, `${view}.html`), result.html);
    writeFileSync(join(out, `${view}.calls.json`), JSON.stringify(result.calls, null, 1) + "\n");
    console.log(`${view}: ${join(out, `${view}.png`)}`);
  }
} finally {
  server.close();
  rmSync(temp, { recursive: true, force: true });
}
assert.deepEqual(failures, [], `Some views did not draw:\n${failures.join("\n")}`);
