// The Fleet page: the workers and phones that report here, how they reach this
// computer, and the proxies.
import { AddFleetDevice, AddProxyList, CheckProxyList, CommandWorkerCopy, DeleteProxy, DeployProxiedCopy, GetFleetState, GetProxiesState, RemoveFleetDevice, RemoveProxiedCopy, ResetProxyUsage, SaveProxy, StartProxiedCopy, StopProxiedCopy, TestProxy } from "../../wailsjs/go/main/App";
import { readAcks } from "../app/dom";
import { loadAppState, render } from "../app/hooks";
import { maybeResetScroll, pageFoot, pageHead, root, topbar, wireChrome, wireShellNav, withChrome } from "../app/shell";
import { activeView, drewDocker, state } from "../app/store";
import { showErrorToast, showInfoToast } from "../app/toast";
import { flashCopied } from "../render/copy";
import { deployNotice, type DeployStatus, runDeployWithStatus } from "../render/deploy_consent";
import { renderFleetConnect } from "../render/fleet_reach";
import { type FleetSnippet, renderFleetSnippets } from "../render/fleet_snippets";
import { escapeHtml } from "../render/format";
import { ht, t } from "../render/i18n";
import { renderThisLine, thisLineHolder } from "../render/ipquality";
import { minerRows, minersToDraw, minerTick, renderMiners, tickGate, watchesMiners } from "../render/miners";
import { fleetRedrawIsCurrent, keepsLiveProxyEditor, openProxyPasting, proxyListAddDone, proxyListAddInput, proxyListAddStarted, proxyListCheckDone, proxyListEdited, type ProxyListInput, proxyListFileRefusal, proxyListValuesFrom, type ProxyPasting, proxyPastingForRedraw, proxyValuesFrom, renderProxiesSection, renderProxyCard } from "../render/proxies";
import { dockerBlocked } from "../render/runtime_state";
import { copyCommandQuestion, workerCopiesSection } from "../render/workercopies";
import type { AppState, FleetState, MinerSnapshot, ProxiesState, ProxyView } from "../wails";

let proxyDeployStatus: DeployStatus | undefined;

// The proxy open in the Fleet page's editor ("new" for the add form), and the last
// proxies state, kept so the editor can find the proxy it edits.
let proxyEditing: ProxyView | "new" | null = null;

let proxiesState: ProxiesState | null = null;

// The open Add many proxies box, its last Check the list and what that check was sent,
// or null when it is closed. The pasted text lives in the box's form, which a redraw
// carries over, and in the check it was sent with.
let proxyPasting: ProxyPasting | null = null;
// Raised on every change to the paste box (an edit, a picked file, the box opened or
// closed), so a file read that a later change overtook is dropped.
let pasteRevision = 0;
// Numbers each Add of a pasted list, so the one that ends changes only its own box.
let pasteAddRuns = 0;

function metricCard(label: string, value: string, caption: string) {
  return `
    <div class="stat-card">
      <div class="stat-label">${escapeHtml(label)}</div>
      <div class="stat-value">${escapeHtml(value)}</div>
      <div class="stat-note">${escapeHtml(caption)}</div>
    </div>
  `;
}

// Counts Fleet redraws, so one that finishes after a newer one never writes the page.
let fleetRequest = 0;

export async function renderFleet() {
  const request = ++fleetRequest;
  let fleet: FleetState;
  try {
    fleet = await GetFleetState();
  } catch (error) {
    showErrorToast({scope: "fleet", error: String(error)});
    return;
  }
  // Kept local until this redraw is known to be current: a stale one must not replace
  // the state wireProxies opens editors from.
  let proxies: ProxiesState | null;
  try {
    proxies = await GetProxiesState();
  } catch (error) {
    proxies = null;
    showErrorToast({scope: "proxies", error: String(error)});
  }
  if (!state || !fleetRedrawIsCurrent(request, fleetRequest, activeView)) return;
  proxiesState = proxies;
  drewDocker(state.runtime);
  // The open proxy editor's typed values live only in the DOM; see keepsLiveProxyEditor.
  const liveEditor = document.querySelector<HTMLFormElement>("[data-proxy-editor]");
  const livePaste = document.querySelector<HTMLFormElement>("[data-proxy-list-form]");
  proxyPasting = proxyPastingForRedraw(proxyPasting, livePaste !== null);
  const shownMiners = minersToDraw(fleetMinersLast, fleet);
  root.innerHTML = withChrome(`
    <div class="app-layout">
      <div class="main-content">
        ${topbar("fleet", state)}
        <main class="page-content">
          ${pageHead(t("main.fleet.title"))}
          <section class="stats-grid">
            ${metricCard(t("main.fleet.workers"), `${fleet.workers}`, t("main.fleet.workersCaption"))}
            ${metricCard(t("main.fleet.mobiles"), `${fleet.mobiles}`, t("main.fleet.mobilesCaption"))}
            ${metricCard(t("main.fleet.online"), `${fleet.online}`, t("main.fleet.onlineCaption"))}
            ${metricCard(t("main.fleet.services"), `${fleet.services}`, t("main.fleet.servicesCaption"))}
          </section>

          <section class="card">
            <div class="card-header">
              <span class="card-title">${ht("main.fleet.add.title")}</span>
            </div>
            ${renderFleetConnect(fleet, renderFleetSnippets(fleet))}
            <div class="fleet-form">
              <input id="fleet-name" placeholder="${ht("main.fleet.add.name")}" />
              <select id="fleet-kind">
                <option value="worker">${ht("main.fleet.add.worker")}</option>
                <option value="mobile">${ht("main.fleet.add.mobile")}</option>
              </select>
              <input id="fleet-endpoint" placeholder="${ht("main.fleet.add.endpoint")}" />
              <input id="fleet-services" placeholder="${ht("main.fleet.add.services")}" />
              <button class="primary compact-btn" id="add-fleet-device">${ht("main.fleet.add.register")}</button>
            </div>
          </section>

          <section class="card">
            <div class="card-header">
              <span class="card-title">${ht("main.fleet.devices")}</span>
            </div>
            <div class="fleet-list">
              ${fleet.devices.map((device) => renderFleetDevice(device, shownMiners?.[String(device.id)], device.id === 0 ? thisLineHolder(fleet.thisLine) : "") + (device.kind === "worker" ? workerCopiesSection(device.id, fleet.workerCommands?.[String(device.id)]) : "")).join("")}
            </div>
          </section>

          ${proxiesState ? renderProxiesSection(proxiesState, proxyEditing, proxyDeployStatus, state.runtime, proxyPasting) : ""}
        </main>
        ${pageFoot()}
      </div>
    </div>
  `);
  wireChrome();
  wireShellNav();
  maybeResetScroll();
  document.querySelector("#add-fleet-device")?.addEventListener("click", () => void addFleetDevice());
  document.querySelectorAll<HTMLButtonElement>("[data-remove-device]").forEach((button) => {
    button.addEventListener("click", () => void removeFleetDevice(Number(button.dataset.removeDevice || 0)));
  });
  document.querySelectorAll<HTMLButtonElement>("[data-worker-copy]").forEach((button) => {
    button.addEventListener("click", () => void commandWorkerCopy(button, fleet));
  });
  wireProxies();
  const freshEditor = document.querySelector<HTMLFormElement>("[data-proxy-editor]");
  if (liveEditor && freshEditor && keepsLiveProxyEditor(liveEditor.dataset.proxyEditor, freshEditor.dataset.proxyEditor)) {
    freshEditor.replaceWith(liveEditor);
  }
  keepLivePaste(livePaste, document);
  if (watchesMiners(fleet)) keepFleetMinersFresh(fleet);
  // The page shows the snippets with the key masked; the real ones stay in memory.
  const snippets: Record<FleetSnippet, string> = {worker: fleet.workerSnippet, mobile: fleet.mobileSnippet};
  document.querySelectorAll<HTMLButtonElement>("[data-fleet-copy]").forEach((button) => {
    button.addEventListener("click", async () => {
      try {
        await navigator.clipboard.writeText(snippets[button.dataset.fleetCopy as FleetSnippet] || "");
        flashCopied(button);
      } catch (error) {
        showErrorToast({scope: "clipboard", error: String(error)});
      }
    });
  });
}

// While Fleet is open, a miner's "read N s ago" and its stale mark age, and a new
// reading arrives without a redraw: read the fleet again every 15 s and redraw only
// the miner rows, so the forms on the page keep what the user typed. A failed read
// draws the last one again, so it still turns stale.
let fleetMinersTimer: number | undefined;
let fleetMinersLast: FleetState | null = null;
const fleetMinersGate = tickGate();
function keepFleetMinersFresh(drawn: FleetState) {
  fleetMinersGate.drew();
  fleetMinersLast = minerTick(fleetMinersLast, drawn);
  if (fleetMinersTimer !== undefined) return;
  fleetMinersTimer = window.setInterval(async () => {
    if (activeView !== "fleet" || !document.querySelector("[data-fleet-miners]")) {
      window.clearInterval(fleetMinersTimer);
      fleetMinersTimer = undefined;
      return;
    }
    const token = fleetMinersGate.start();
    if (token === null) return;
    let next: FleetState | null = null;
    try {
      next = await GetFleetState();
    } catch {
      // drawn again from the last reading below
    }
    if (!fleetMinersGate.finish(token) || activeView !== "fleet") return;
    const fleet = minerTick(fleetMinersLast, next);
    if (!fleet) return;
    fleetMinersLast = fleet;
    const holders = [...document.querySelectorAll<HTMLElement>("[data-fleet-miners]")];
    const rows = minerRows(fleet, holders.map((holder) => holder.dataset.fleetMiners || ""));
    for (const holder of holders) holder.innerHTML = rows[holder.dataset.fleetMiners || ""] ?? "";
    // This computer's line too: it can arrive after the page opened (the first
    // list download), and its rating can change. Only from a read that worked.
    const line = document.querySelector<HTMLElement>("[data-this-line-holder]");
    if (next && line) line.innerHTML = renderThisLine(next.thisLine);
  }, 15_000);
}

// line is "This computer's line" (render/ipquality.ts), drawn on this computer's own card.
function renderFleetDevice(device: FleetState["devices"][number], miners?: MinerSnapshot | null, line = "") {
  return `
    <article class="fleet-device ${device.kind}">
      <div class="split">
        <div>
          <strong><span class="runtime-dot ${device.status === "online" ? "ok" : "warn"}"></span> ${escapeHtml(device.name)}</strong>
          <p class="muted compact-copy">${escapeHtml(device.endpoint || t("main.fleet.device.noEndpoint"))} · ${escapeHtml(device.os || t("main.fleet.device.unknownOs"))} ${escapeHtml(device.arch || "")} · ${escapeHtml(device.lastSeen || t("main.fleet.device.neverSeen"))}</p>
          ${line}
        </div>
        <div class="device-actions">
          <span class="badge">${escapeHtml(deviceKindLabel(device.kind))}</span>
          ${device.id > 0 ? `<button class="danger compact-btn" data-remove-device="${device.id}">${ht("main.fleet.device.remove")}</button>` : ""}
        </div>
      </div>
      <div class="badge-row">${(device.services || []).map((service) => `<span class="badge success">${escapeHtml(service)}</span>`).join("") || `<span class="badge">${ht("main.fleet.device.noServices")}</span>`}</div>
      <div data-fleet-miners="${device.id}">${renderMiners(miners, device.status === "online")}</div>
    </article>
  `;
}

// A device's kind on its badge. A kind this file does not know is shown as sent.
function deviceKindLabel(kind: string) {
  switch (kind) {
    case "worker":
      return t("main.fleet.device.kindWorker");
    case "mobile":
      return t("main.fleet.device.kindMobile");
    default:
      return kind;
  }
}

// A Docker change on Fleet touches only the Proxies section. Redraw that section
// alone, so the Add Worker form, the Run a copy choices and an open proxy editor
// keep what the user typed.
export function redrawFleetProxies(current: AppState) {
  drewDocker(current.runtime);
  const panel = document.querySelector<HTMLElement>(".proxies-panel");
  if (!panel || !proxiesState) return;
  const liveEditor = panel.querySelector<HTMLFormElement>("[data-proxy-editor]");
  const livePaste = panel.querySelector<HTMLFormElement>("[data-proxy-list-form]");
  proxyPasting = proxyPastingForRedraw(proxyPasting, livePaste !== null);
  const chosen = [...panel.querySelectorAll<HTMLSelectElement>("[data-proxy-run] select")].map((select) => select.value);
  const holder = document.createElement("div");
  holder.innerHTML = renderProxiesSection(proxiesState, proxyEditing, proxyDeployStatus, current.runtime, proxyPasting);
  const fresh = holder.querySelector<HTMLElement>(".proxies-panel");
  if (!fresh) return;
  fresh.querySelectorAll<HTMLSelectElement>("[data-proxy-run] select").forEach((select, index) => {
    const value = chosen[index];
    if (value !== undefined && [...select.options].some((option) => option.value === value && !option.disabled)) select.value = value;
  });
  panel.replaceWith(fresh);
  wireShellNav(fresh);
  wireProxies();
  const freshEditor = fresh.querySelector<HTMLFormElement>("[data-proxy-editor]");
  if (liveEditor && freshEditor && keepsLiveProxyEditor(liveEditor.dataset.proxyEditor, freshEditor.dataset.proxyEditor)) {
    freshEditor.replaceWith(liveEditor);
  }
  keepLivePaste(livePaste, fresh);
}

// The paste box's typed list and settings live only in its form, so a redraw while it
// is open keeps the live form (and the listeners wirePaste gave it) in place of the
// fresh, empty one.
function keepLivePaste(live: HTMLFormElement | null, scope: ParentNode) {
  const fresh = scope.querySelector<HTMLFormElement>("[data-proxy-list-form]");
  if (!live || !fresh) return;
  // Check the list disabled its button while it ran; the redraw that shows its table
  // brings the form back ready for the next check.
  live.querySelectorAll<HTMLButtonElement>("button").forEach((button) => { button.disabled = false; });
  fresh.replaceWith(live);
}

// The paste box's text and settings, as the backend reads them.
function pasteValues(): ProxyListInput {
  const form = document.querySelector<HTMLFormElement>("[data-proxy-list-form]");
  const fields: Record<string, string> = {};
  form?.querySelectorAll<HTMLInputElement | HTMLSelectElement | HTMLTextAreaElement>("[data-proxy-list-field]").forEach((el) => {
    fields[el.dataset.proxyListField || ""] = el instanceof HTMLInputElement && el.type === "checkbox" ? String(el.checked) : el.value;
  });
  return { text: fields.text ?? "", values: proxyListValuesFrom(fields) };
}

// A change to the list or its settings drops the last check, so Add only ever adds a
// list the owner checked as it stands; a picked file fills the list, read here and
// never uploaded.
function wirePaste() {
  const form = document.querySelector<HTMLFormElement>("[data-proxy-list-form]");
  if (!form) return;
  const stale = () => {
    pasteRevision += 1;
    proxyPasting = proxyListEdited(proxyPasting);
    const preview = document.querySelector<HTMLElement>("[data-proxy-list-preview]");
    if (preview) preview.innerHTML = "";
  };
  form.addEventListener("input", stale);
  form.addEventListener("change", async (event) => {
    stale();
    const input = event.target;
    if (!(input instanceof HTMLInputElement) || !input.matches("[data-proxy-list-file]")) return;
    const file = input.files?.[0];
    input.value = "";
    if (!file) return;
    const refusal = proxyListFileRefusal(file.size);
    if (refusal) {
      showErrorToast({scope: "proxies", error: refusal});
      return;
    }
    const text = form.querySelector<HTMLTextAreaElement>('[data-proxy-list-field="text"]');
    if (!text) return;
    const revision = pasteRevision;
    const read = await file.text();
    // An edit, another file or a closed box since the pick: the read is dropped.
    if (revision !== pasteRevision || !text.isConnected) return;
    text.value = read;
    // Setting the value fires no input event; the check before the read is stale too.
    stale();
  });
}

// The Proxies section's buttons, in scope: the whole page, or one card drawn again
// (refreshProxyCard). Every action that works re-renders the Fleet page, which reads
// the proxies again, so what is shown is always what the backend now holds. A handler
// that returns false changed nothing and said why itself: nothing is redrawn.
type ProxyAction = (button: HTMLButtonElement) => Promise<void | boolean> | void | boolean;

function wireProxies(scope: ParentNode = document) {
  const on = (selector: string, handler: ProxyAction) => {
    scope.querySelectorAll<HTMLButtonElement>(selector).forEach((button) => {
      button.addEventListener("click", () => void runProxyAction(button, handler));
    });
  };
  const proxyById = (id: number) => proxiesState?.proxies.find((p) => p.id === id) || null;
  on("[data-proxy-new]", () => { proxyEditing = "new"; });
  on("[data-proxy-edit]", (b) => { proxyEditing = proxyById(Number(b.dataset.proxyEdit)); });
  on("[data-proxy-cancel]", () => { proxyEditing = null; });
  if (scope === document) wirePaste();
  on("[data-proxy-list-open]", () => { pasteRevision += 1; proxyPasting = openProxyPasting(); });
  on("[data-proxy-list-cancel]", () => { pasteRevision += 1; proxyPasting = null; });
  // Check adds nothing; the redraw shows its table under the live form. A result for
  // a list the owner changed while it ran is dropped.
  on("[data-proxy-list-check]", async () => {
    const sent = pasteValues();
    const result = await CheckProxyList(sent.text, sent.values);
    proxyPasting = proxyListCheckDone(proxyPasting, sent, pasteValues(), result);
  });
  // Add sends the list and settings that were checked, never the form read again, and
  // runs once: a second click while it runs adds nothing.
  on("[data-proxy-list-add]", async () => {
    const input = proxyListAddInput(proxyPasting);
    if (!input || !proxyPasting) return;
    const run = ++pasteAddRuns;
    proxyPasting = proxyListAddStarted(proxyPasting, run);
    let added = false;
    try {
      const result = await AddProxyList(input.text, input.values);
      added = true;
      showInfoToast({scope: "proxies", message: t("proxies.import.added", {n: result.counts.added})});
    } finally {
      // Closes the box only if it still holds the list just added; a failed Add
      // leaves the checked list in place, ready to try again.
      proxyPasting = proxyListAddDone(proxyPasting, run, input, added);
      if (!added) {
        // A redraw while Add ran drew its button disabled; that one is the one shown.
        const shown = document.querySelector<HTMLButtonElement>("[data-proxy-list-add]");
        if (shown) shown.disabled = proxyListAddInput(proxyPasting) === null || !proxyPasting?.result?.counts.ok;
      }
    }
  });
  on("[data-proxy-save]", async () => {
    const form = document.querySelector<HTMLFormElement>("[data-proxy-editor]");
    if (!form) return;
    const fields: Record<string, string> = {};
    form.querySelectorAll<HTMLInputElement | HTMLSelectElement>("[data-proxy-field]").forEach((el) => {
      const name = el.dataset.proxyField || "";
      fields[name] = el instanceof HTMLInputElement && el.type === "checkbox" ? String(el.checked) : el.value;
    });
    await SaveProxy(Number(form.dataset.proxyEditor || 0), proxyValuesFrom(fields));
    proxyEditing = null;
  });
  on("[data-proxy-test]", async (b) => {
    const result = await TestProxy(Number(b.dataset.proxyTest));
    showInfoToast({scope: "proxy test", message: result.country
      ? t("main.proxy.testResultCountry", {ip: result.exitIp ?? "", country: result.country, ms: result.ms ?? ""})
      : t("main.proxy.testResult", {ip: result.exitIp ?? "", ms: result.ms ?? ""})});
  });
  on("[data-proxy-delete]", async (b) => {
    if (!confirm(t("main.proxy.deleteConfirm"))) return;
    await DeleteProxy(Number(b.dataset.proxyDelete));
  });
  on("[data-proxy-reset]", async (b) => {
    const started = await ResetProxyUsage(Number(b.dataset.proxyReset));
    showInfoToast({scope: "proxy", message: started.length ? t("main.proxy.periodStartedWith", {started: started.join(", ")}) : t("main.proxy.periodStarted")});
  });
  on("[data-proxy-copy-stop]", (b) => StopProxiedCopy(b.dataset.slug || "", Number(b.dataset.proxyCopyStop)));
  on("[data-proxy-copy-start]", (b) => StartProxiedCopy(b.dataset.slug || "", Number(b.dataset.proxyCopyStart)));
  on("[data-proxy-copy-remove]", async (b) => {
    if (!confirm(t("main.proxy.removeCopyConfirm"))) return;
    await RemoveProxiedCopy(b.dataset.slug || "", Number(b.dataset.proxyCopyRemove));
  });
  on("[data-proxy-run-deploy]", async () => {
    if (proxyDeployStatus?.kind === "busy") return;
    const slug = valueOf("[data-proxy-run-service]");
    const id = Number(valueOf("[data-proxy-run-proxy]"));
    const say = (kind: DeployStatus["kind"], text: string) => {
      proxyDeployStatus = { kind, text };
      const slot = document.querySelector<HTMLElement>("[data-proxy-deploy-status]");
      if (slot) slot.innerHTML = deployNotice(kind, text);
    };
    if (!slug || !id) {
      say("cancelled", t("main.proxy.chooseFirst"));
      return;
    }
    const service = proxiesState?.candidates.find((item) => item.slug === slug)?.name || slug;
    const proxy = proxyById(id)?.name || t("main.proxy.selected");
    // A failed deploy is said next to the form (say); a redraw would wipe the worker
    // name being typed, the focus and both choices for nothing.
    const answer = await runDeployWithStatus(t("main.proxy.deploying", {service, proxy}), say, async () => {
      const result = await DeployProxiedCopy(slug, id, readAcks("data-proxy-ack-for", slug));
      return {
        kind: "ok",
        text: `${result.exitIp ? t("main.proxy.running", {service, proxy, ip: result.exitIp}) : t("main.proxy.runningNoIp", {service, proxy})}${result.warning ? ` ${result.warning}` : ""}`,
      };
    });
    return answer.kind === "ok";
  });
}

// Numbers, per proxy, each action on its card and each read of the card after a
// failure. A read that a newer one, a newer action on that card or a Fleet redraw
// (fleetRequest) overtook is stale and draws nothing: an older failure must never
// replace a newer result.
const proxyCardRuns = new Map<number, number>();

function nextProxyCardRun(id: number): number {
  const run = (proxyCardRuns.get(id) ?? 0) + 1;
  proxyCardRuns.set(id, run);
  return run;
}

async function runProxyAction(button: HTMLButtonElement, handler: ProxyAction) {
  const card = button.closest<HTMLElement>("[data-proxy]");
  const id = card ? Number(card.dataset.proxy) : 0;
  if (card) nextProxyCardRun(id);
  button.disabled = true;
  try {
    if (await handler(button) === false) {
      button.disabled = false;
      return;
    }
    render();
  } catch (error) {
    showErrorToast({scope: "proxies", error: String(error)});
    button.disabled = false;
    // A failed action can still change what the backend holds: a failed Test
    // records its result on the proxy, and that result belongs on the card now,
    // not after a reload. Only that card is drawn again.
    if (card) await refreshProxyCard(id);
  }
}

// refreshProxyCard reads the proxies again and draws one proxy's card from them, in
// place. A test can take a minute to fail; meanwhile the owner may type in the Add
// Worker form, pick a Run a copy choice or leave Fleet. Nothing but this card is
// drawn, so all of that stays, and nothing at all is drawn once Fleet is closed. The
// focus on one of the card's controls moves to the same control on the new card.
async function refreshProxyCard(id: number) {
  const run = nextProxyCardRun(id);
  const redraw = fleetRequest;
  let read: ProxiesState;
  try {
    read = await GetProxiesState();
  } catch {
    return; // the toast said why the action failed; the card stays as it was
  }
  if (proxyCardRuns.get(id) !== run || fleetRequest !== redraw) return;
  const fresh = read.proxies?.find((proxy) => proxy.id === id);
  const card = document.querySelector<HTMLElement>(`.proxies-panel [data-proxy="${id}"]`);
  if (activeView !== "fleet" || !state || !proxiesState || !fresh || !card) return;
  proxiesState = { ...proxiesState, proxies: proxiesState.proxies.map((proxy) => proxy.id === id ? fresh : proxy) };
  const holder = document.createElement("div");
  holder.innerHTML = renderProxyCard(fresh, dockerBlocked(state.runtime));
  const drawn = holder.querySelector<HTMLElement>("[data-proxy]");
  if (!drawn) return;
  const focused = document.activeElement instanceof HTMLElement && card.contains(document.activeElement) ? controlSelector(document.activeElement) : "";
  card.replaceWith(drawn);
  wireShellNav(drawn);
  wireProxies(drawn);
  if (focused) drawn.querySelector<HTMLElement>(focused)?.focus();
}

// controlSelector names a card control by its tag and data attributes, which say
// what it does and to what (data-proxy-edit="7", data-proxy-copy-stop with its
// data-slug), so the same control is found on a card drawn again.
function controlSelector(control: HTMLElement): string {
  const data = [...control.attributes].filter((attr) => attr.name.startsWith("data-"));
  if (!data.length) return "";
  return control.tagName.toLowerCase() + data.map((attr) => `[${attr.name}="${CSS.escape(attr.value)}"]`).join("");
}

async function addFleetDevice() {
  const values = {
    name: valueOf("#fleet-name"),
    kind: valueOf("#fleet-kind"),
    endpoint: valueOf("#fleet-endpoint"),
    services: valueOf("#fleet-services"),
  };
  try {
    await AddFleetDevice(values);
    render();
  } catch (error) {
    showErrorToast({scope: "fleet", error: String(error)});
  }
}

// One command to one copy on a worker (render/workercopies.ts). Only Remove asks first.
async function commandWorkerCopy(button: HTMLButtonElement, fleet: FleetState) {
  const workerId = Number(button.dataset.workerId || 0);
  const slug = button.dataset.slug || "";
  const command = button.dataset.workerCopy || "";
  const instance = Number(button.dataset.instance || 1);
  const worker = fleet.devices.find((device) => device.id === workerId);
  const question = copyCommandQuestion(command, slug, instance, worker?.name || t("main.worker.this"), fleet.workerCommands?.[String(workerId)]?.copies || []);
  if (question && !confirm(question)) return;
  button.disabled = true;
  try {
    showInfoToast({scope: "worker", message: await CommandWorkerCopy(workerId, slug, command, instance)});
    // A removal can take the service out of use: read the state again, so its
    // provider links follow (a failed read leaves them unknown, loadAppState).
    if (command === "remove") await loadAppState().catch(() => {});
    render();
  } catch (error) {
    showErrorToast({scope: "worker", error: String(error)});
    button.disabled = false;
  }
}

async function removeFleetDevice(id: number) {
  if (!confirm(t("main.fleet.removeConfirm"))) return;
  try {
    await RemoveFleetDevice(id);
    // The worker's copies go with it, and with them maybe a service's use.
    await loadAppState().catch(() => {});
    render();
  } catch (error) {
    showErrorToast({scope: "fleet", error: String(error)});
  }
}

function valueOf(selector: string) {
  return document.querySelector<HTMLInputElement | HTMLSelectElement>(selector)?.value || "";
}
