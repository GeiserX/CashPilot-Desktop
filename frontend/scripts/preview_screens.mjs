// Draw every screen of the built app with invented data, in headless Chrome:
//
//   npx vite build
//   CHROME_BIN=/path/to/chrome node scripts/preview_screens.mjs [out] [view...]
//
// For each view it writes <view>.png (a screenshot) and <view>.html (the #app
// markup after the view has drawn). Nothing here talks to Go: window.go is a
// fake that answers every binding from the invented state below, so the
// screens can be drawn on any machine, and nothing real (box names, addresses,
// earnings) can end up in a picture.
//
// Its main use is a refactor of main.ts: take the .html files before and after
// the change and diff them. A move that changes no behaviour draws the same
// markup, byte for byte, on every screen.
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { pathToFileURL } from "node:url";

const VIEWS = ["onboarding", "dashboard", "catalog", "wizard", "import", "fleet", "activity", "settings", "runtime", "security"];
const [outArg = "preview", ...picked] = process.argv.slice(2);
const views = picked.length ? picked : VIEWS;
for (const view of views) assert.ok(VIEWS.includes(view), `Unknown view ${view}; choose from ${VIEWS.join(", ")}`);
assert.ok(process.env.CHROME_BIN, "Set CHROME_BIN to your Chromium executable.");
const dist = process.env.DIST || "dist";
const out = resolve(outArg);
mkdirSync(out, { recursive: true });

// Runs in the page, before the app's bundle. Everything it needs is inside it.
function fixture(view) {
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
  };
  const fleetState = {
    workers: 2, mobiles: 1, online: 2, services: 5,
    devices: [
      { id: 1, name: "garage-pi", kind: "worker", endpoint: "http://192.0.2.20:8081", os: "linux", arch: "arm64", status: "online", services: ["honeygain", "earnapp"], lastSeen: iso(2), createdAt: iso(60 * 24 * 30) },
      { id: 2, name: "attic-nuc", kind: "worker", endpoint: "http://192.0.2.21:8081", os: "linux", arch: "amd64", status: "online", services: ["storj"], lastSeen: iso(1), createdAt: iso(60 * 24 * 12) },
      { id: 3, name: "old-phone", kind: "mobile", endpoint: "", os: "android", arch: "arm64", status: "offline", services: [], lastSeen: iso(60 * 26), createdAt: iso(60 * 24 * 40) },
    ],
    uiUrl: "http://127.0.0.1:8090", localApiUrl: "http://127.0.0.1:8090/api",
    reach: { open: false, hubOff: false, thisPcOnly: true, notListening: false, listen: "127.0.0.1:8090", restartPending: false },
    apiKey: "example-fleet-key", apiListening: true, workerSnippet: "docker run -d example/worker", mobileSnippet: "example-mobile-snippet", workerCommands: null,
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
    HostCheck: () => ({ facts: {}, steps: [], ready: true }),
    GetSettingsState: () => structuredClone(settingsState),
    GetFleetState: () => structuredClone(fleetState),
    GetProxiesState: () => ({ proxies: [], candidates: [], tunnelImage: "example/tunnel:1.0", tunnelImageError: "" }),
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
  window.runtime = { EventsOnMultiple() { return () => {}; }, EventsOff() {}, BrowserOpenURL() {}, Quit() {}, WindowMinimise() {}, WindowToggleMaximise() {} };
  window.go = { main: { App: new Proxy({}, { get: (_app, name) => async (...args) => answers[name] ? answers[name](...args) : null }) } };

  // Open the view the way a person would: click through to it. Import has no
  // tab; its button is on the Settings page.
  const clicks = { onboarding: [], dashboard: [], import: ["settings", "import"] }[view] ?? [view];
  const next = () => {
    const target = clicks.shift();
    if (!target) return;
    const open = () => {
      const button = document.querySelector(`[data-view="${target}"]`);
      if (button) { button.click(); setTimeout(next, 50); } else setTimeout(open, 20);
    };
    open();
  };
  setTimeout(next, 50);
}

const index = readFileSync(join(dist, "index.html"), "utf8");
const [, script] = index.match(/src="\/(assets\/[^"]+\.js)"/);
const [, style] = index.match(/href="\/(assets\/[^"]+\.css)"/);
const bundle = readFileSync(join(dist, script), "utf8");
const css = readFileSync(join(dist, style), "utf8");
const temp = mkdtempSync(join(tmpdir(), "cashpilot-preview-"));
try {
  for (const view of views) {
    const page = join(temp, `${view}.html`);
    writeFileSync(page, `<!doctype html><html lang="en"><head><meta charset="utf-8"><style>${css}</style></head>
      <body><div id="app"></div>
      <script>(${fixture})(${JSON.stringify(view)})</script>
      <script type="module">${bundle.replaceAll("</script", "<\\/script")}</script></body></html>`);
    const chrome = (...flags) => execFileSync(process.env.CHROME_BIN, [
      "--headless", "--disable-background-networking", "--no-first-run", "--hide-scrollbars",
      "--force-device-scale-factor=1", "--window-size=1280,900", "--force-dark-mode",
      `--user-data-dir=${join(temp, "profile")}`, "--virtual-time-budget=5000",
      ...flags, pathToFileURL(page).href,
    ], { encoding: "utf8", maxBuffer: 64 * 1024 * 1024, stdio: ["ignore", "pipe", "ignore"] });
    chrome(`--screenshot=${join(out, `${view}.png`)}`);
    const dom = chrome("--dump-dom");
    const app = dom.match(/<div id="app"[^>]*>([\s\S]*)<\/div>\s*<script>/);
    assert.ok(app, `${view}: no #app in the page`);
    writeFileSync(join(out, `${view}.html`), app[1]);
    console.log(`${view}: ${join(out, `${view}.png`)}`);
  }
} finally {
  rmSync(temp, { recursive: true, force: true });
}
