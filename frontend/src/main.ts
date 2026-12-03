import "./style.css";
import {
  BrowserOpenURL,
  EventsOn,
} from "../wailsjs/runtime/runtime";
import {
  DeployToWorker,
  CollectService,
  CompleteOnboarding,
  DeployService,
  DeployServiceLeavingRoute,
  DeployServiceRouted,
  DeployServiceWallet,
  ExportCompose,
  GetAppState,
  GetCredentials,
  GetEarningsSummary,
  HostCheck,
  ListPayouts,
  PreflightService,
  RecordPayout,
  RemovePayout,
  SaveCredentials,
  DeployAdminStep,
  DeployServiceWithAdminApproval,
  StartAsLead,
  StartDockerDesktop,
  DockerDesktopEngineReady,
  OpenWindowsUpdate,
  RestartToFirmware,
  SetupResume,
  CancelSetup,
  RunSetupStep,
  RestartNow,
  SignOutNow,
} from "../wailsjs/go/main/App";
import { ht, t } from "./render/i18n";
import { setAppHooks } from "./app/hooks";
import { capitalize, chromePlatform, gatePage, maybeResetScroll, officialLogoMark, pageFoot, pageHead, requestScrollReset, root, topbar, updateRuntimeChrome, wireChrome, wireShellNav, withChrome } from "./app/shell";
import { activeView, dockerChanged, setActiveView, setState, state, type View } from "./app/store";
import { showErrorToast, showInfoToast } from "./app/toast";
import { createBoot } from "./render/boot";
import { firstRunSteps, renderGateSteps, type Mode } from "./render/mode";
import { firstRunScreen } from "./render/firstrun";
import { cancelledText, deployErrorText, renderDeployFeedback, runCheckedDeploy, type DeployAnswer, type DeployFeedback, type DeployStatus } from "./render/deploy_consent";
import { serviceFormFields } from "./render/fields";
import { kindLabel, wizardCategoryChoices, wizardCategoryCopy } from "./render/catalog";
import { thirdPartyAckGiven } from "./render/third_party";
import { localDockerGap, renderPreflight } from "./render/preflight";
import { escapeHtml, formatBalance } from "./render/format";
import { renderWizardServiceSetup, wizardServiceMeta } from "./render/wizard";
import { phraseWords, pickPositions, renderPhrasePanel, seedFileVar, walletChoiceRefusal, walletDeployAnswer, wordsMatch, type PhrasePanelView } from "./render/wallet";
import { imageChoice } from "./render/image";
import { runtimeCard } from "./render/onboarding";
import { checkAgainButton, setupFinished } from "./render/dockerguide";
import { DockerGuide, type DockerGuideDeps } from "./render/dockerguide_wire";
import { guidesBesideChecklist, loadRuntimePage, unknownRuntime, unknownRuntimeNotice, withRuntimeReading } from "./render/runtimepage";
import { renderRuntimeSettings, runtimeProviderNote } from "./render/runtime_state";
import { instancesChoice } from "./render/instances";
import { routeChoice, routedDeployText, runRouteDeploy, wizardAfterNav } from "./render/route";
import { runWorkerDeploy, whereChoice, workerDeployText } from "./render/where";
import { composeSelectionExport, deviceLinkText, payoutLedger, renderPayoutFacts } from "./render/details";
import { renderFenceStatusLine } from "./render/fence_status";
import type { AdminStep, AppState, Deployment, HostCheckResult, InstallGuide, NotificationItem, PreflightReport, RouteState, RuntimeStatus, Service, SetupResumeView, WalletChoice, WorkerTarget } from "./wails";
import { redrawActivity, renderActivity } from "./screens/activity";
import { renderSecurityView } from "./screens/security";
import { redrawFleetProxies, renderFleet } from "./screens/fleet";
import { readAcks } from "./app/dom";
import { loadLanguage } from "./app/language";
import { loadImageUpdates, renderSettings } from "./screens/settings";
import { wireJoinForm } from "./app/join";
import { wireSessionConsent } from "./app/consent";
import { renderCatalog } from "./screens/catalog";
import { renderImport, renderImportIfShown } from "./screens/import";
import { askDeployConsent } from "./app/deploy_consent";
import { hideRevealedSeed, renderDashboard } from "./screens/dashboard";
import { wireWalletCopy } from "./app/wallet_copy";
let onboardingStep: "welcome" | "mode" | "join" | "runtime" = "welcome";
// The path the first run is on: "lead" (Run everything here), "follower" (Join my
// CashPilot), or "" before the choice. It decides which steps the bar shows.
let firstRunPath: Mode = "";
// A first run that chose a mode on an earlier start carries on from the runtime step.
let onboardingResumeChecked = false;
// First run's reading of this PC for the runtime step, once it has landed (or
// failed), and whether "Check again" is reading now.
let firstRunHost: HostCheckResult | null = null;
let firstRunHasChecklist = false;
let firstRunHostTried = false;
let firstRunChecking = false;
// A guided setup a restart interrupted (render/dockerguide.ts), and the checklist
// on screen, if any.
let setupResume: SetupResumeView | null = null;
let dockerGuide: DockerGuide | null = null;
let wizardStep = 1;
let wizardCategories: string[] = [];
let wizardSelected: string[] = [];
// The Route box's pick per slug (a proxy id, null for this computer's own IP), kept so
// a redraw of the wizard does not put an unsaved proxy choice back to Direct. Cleared
// when the wizard opens or closes, and on a tab or Add service click (wizardAfterNav).
let wizardRouteDrafts: Record<string, number | null> = {};
// The Where box's pick per slug (a worker id, null for this computer), kept and
// cleared as the Route box's picks are (render/where.ts).
let wizardWhereDrafts: Record<string, number | null> = {};
const wizardPreflightDraws = new Map<string, () => void>();
const wizardDeployFeedback: Record<string, DeployFeedback> = {};
const wizardDeploying = new Map<string, WizardDeploySettings>();
// The window can load before the Go side has finished starting (render/boot.ts):
// wait for it on a calm page, and keep a Try again on the failed page.
const boot = createBoot({
  root,
  chrome: withChrome,
  wireChrome,
  load: async () => {
    wireBackendEvents();
    await loadLanguage();
    await loadAppState();
    await applySetupResume();
    render();
    if (hostReadingPending) {
      hostReadingPending = false;
      void refreshRuntimeSnapshot();
    }
  },
  sleep: (ms) => new Promise((resolve) => setTimeout(resolve, ms)),
  now: () => Date.now(),
});

let backendEventsWired = false;

let eventRefreshInFlight = false;
let hostReadingPending = false;
let runtimeCheckStarted = 0;
let runtimeCheckCompleted = 0;

// A newer check supersedes an older one once it finishes, even if it failed.
function completeRuntimeCheck(request: number) {
  if (request < runtimeCheckCompleted) return false;
  runtimeCheckCompleted = request;
  return true;
}

// The Go backend emits these after background collection cycles and deployment
// changes. Refresh state so passive earnings appear without the user navigating.
function wireBackendEvents() {
  // Once: a Try again after a failed start runs boot again.
  if (backendEventsWired) return;
  backendEventsWired = true;
  EventsOn("earnings:changed", () => void onBackendEvent());
  EventsOn("deployment:changed", () => void onBackendEvent());
  EventsOn("runtime:host-checked", () => {
    if (state) void refreshRuntimeSnapshot();
    else hostReadingPending = true;
  });
  // Background/startup failures the Go side reports via app:error had no listener,
  // so ~every background error was silently dropped. Surface them to the user.
  // A finished run can change the bell too (an undone or a new build), so the
  // app state is read again on every page.
  EventsOn("imageupdates:changed", () => {
    void onBackendEvent();
    if (activeView === "settings") void loadImageUpdates();
  });
  EventsOn("app:error", (payload) => showErrorToast(payload));
  EventsOn("app:notice", (payload) => showInfoToast(payload));
  // Windows reopened CashPilot after a restart while this window was open.
  EventsOn("setup:resume", () => void applySetupResume().then(() => {
    if (dockerGuide) dockerGuide.showResume(setupResume);
    else render();
  }));
}

// A setup a restart interrupted, or a start with --resume-setup, lands on the
// Docker checklist, which reads every step again.
async function applySetupResume() {
  const resume = await SetupResume().catch(() => null);
  if (!resume?.active) return;
  setupResume = resume;
  if (state?.config.firstRunComplete) setActiveView("runtime");
  else onboardingStep = "runtime";
}

// Publish every explicit host check to the shared runtime, even when it fails.
// A reading that a newer one replaced while it ran is not returned: its checklist
// rows would contradict the status on screen (a late "ready" after an earnings
// refresh read "stopped"). The newer reading may have had no rows, so read again.
async function hostCheck(): Promise<HostCheckResult> {
  for (let attempt = 1; ; attempt++) {
    const request = ++runtimeCheckStarted;
    const publish = (result: HostCheckResult | null) => {
      if (!state || !completeRuntimeCheck(request)) return false;
      if (!state.config.firstRunComplete) {
        firstRunHost = result;
        if (result) firstRunHasChecklist = !!result.facts?.supported && !!result.steps?.length;
      }
      if (result && setupFinished(result)) setupResume = null;
      setRuntimeReading(result?.runtime ?? unknownRuntime, result ? result.runtimeNotice : unknownRuntimeNotice);
      return true;
    };
    let result: HostCheckResult;
    try {
      result = await HostCheck();
    } catch (error) {
      publish(null);
      throw error;
    }
    if (publish(result) || !state) return result;
    if (attempt === 3) throw new Error(t("main.hostCheck.changed"));
  }
}

// What the checklist needs from Go. Skip differs per screen.
function guideDeps(skip: DockerGuideDeps["skip"]): DockerGuideDeps {
  return {
    hostCheck,
    currentRuntime: () => state?.runtime ?? unknownRuntime,
    startDocker: StartDockerDesktop,
    dockerEngineReady: DockerDesktopEngineReady,
    openWindowsUpdate: OpenWindowsUpdate,
    restartToFirmware: RestartToFirmware,
    runSetupStep: RunSetupStep,
    restartNow: RestartNow,
    signOutNow: SignOutNow,
    cancelSetup: async () => {
      await CancelSetup();
      setupResume = null;
    },
    openUrl: (url) => {
      if (url) BrowserOpenURL(url);
    },
    failed: (error) => showErrorToast({scope: "runtime", error: String(error)}),
    skip,
  };
}

// App-state reads check Docker too. Apply the result here, so a caller resuming
// after the await cannot replace a runtime reading published in the meantime.
async function loadAppState(scope: "all" | "runtime" = "all") {
  const request = ++runtimeCheckStarted;
  let next: AppState;
  try {
    next = await GetAppState();
  } catch (error) {
    if (completeRuntimeCheck(request)) setRuntimeReading(unknownRuntime, unknownRuntimeNotice);
    if (scope === "all") throw error;
    return;
  }

  const previous = state;
  let current: AppState;
  if (completeRuntimeCheck(request)) {
    current = scope === "runtime" && previous
      ? { ...previous, runtime: next.runtime, notifications: next.notifications }
      : next;
  } else if (scope === "all" && previous) {
    const notice = previous.notifications?.find((item) => item.runtime) ?? null;
    current = { ...next, ...withRuntimeReading(next, previous.runtime, notice) };
  } else {
    return;
  }
  setState(current);
  // The caller draws the first screen and the transition out of onboarding.
  if (previous && (previous.config.firstRunComplete || !current.config.firstRunComplete)) updateRuntimeSurfaces(current);
}

async function onBackendEvent() {
  if (eventRefreshInFlight) return;
  if (!state || !state.config.firstRunComplete) return;
  eventRefreshInFlight = true;
  try {
    await loadAppState();
  } catch {
    // transient background refresh failure — ignore; next event/read recovers
  } finally {
    eventRefreshInFlight = false;
  }
}

function render() {
  if (!state) return;
  // Whatever was on screen is replaced: a checklist there stops drawing.
  dockerGuide?.dispose();
  dockerGuide = null;
  wizardPreflightDraws.clear();
  // A seed phrase on screen goes with the view it was shown in.
  if (activeView !== "dashboard") hideRevealedSeed();
  if (activeView !== "wizard") dropNewWalletPhrase();
  if (activeView !== "wizard" || wizardStep !== 3) closeWizardDeployDrafts();
  if (!state.config.firstRunComplete) {
    renderOnboarding(state);
    return;
  }
  if (activeView === "wizard") {
    renderSetupWizard(state);
    return;
  }
  if (activeView === "catalog") {
    renderCatalog(state);
    return;
  }
  if (activeView === "settings") {
    void renderSettings(state);
    return;
  }
  if (activeView === "fleet") {
    void renderFleet();
    return;
  }
  if (activeView === "activity") {
    void renderActivity();
    return;
  }
  if (activeView === "import") {
    renderImport(state);
    return;
  }
  if (activeView === "runtime") {
    renderRuntimeView(state);
    return;
  }
  if (activeView === "security") {
    renderSecurityView(state);
    return;
  }
  renderDashboard(state);
}

function renderOnboarding(current: AppState) {
  if (!onboardingResumeChecked) {
    onboardingResumeChecked = true;
    if (current.config.mode === "lead" || current.config.mode === "follower") {
      firstRunPath = current.config.mode;
      onboardingStep = "runtime";
    }
  }
  if (onboardingStep === "welcome") {
    renderWelcome();
    return;
  }
  if (onboardingStep === "mode") {
    renderModeStep();
    return;
  }
  if (onboardingStep === "join") {
    renderJoinStep();
    return;
  }
  const runtime = current.runtime;
  // Until the first reading of this PC lands, the card says it is checking: the
  // generic message would tell a PC with virtualization off to open Docker.
  const checking = !runtime.available && !firstRunHostTried;
  if (checking) void firstRunHostCheck();
  const checklist = firstRunHasChecklist;
  // Onboarding proceeds when Docker answers, or when the native runtime can run at
  // least one catalog app here. Native-only is never called ready: the card says
  // most apps need Docker and points at its guide (render/onboarding.ts).
  const card = runtimeCard(runtime, {checking});
  root.innerHTML = gatePage(gateBar(), `
          ${renderGateSteps(firstRunSteps(firstRunPath), "runtime")}
          <h1 class="gate-title">${ht("main.onboarding.title")}</h1>
          <p class="gate-lede">${ht("main.onboarding.lede")}</p>
          <div id="runtime-card-slot">${card.html}</div>
          <div class="gate-actions">
            <button class="btn btn-primary btn-lg" id="continue-btn" ${card.canContinue ? "" : "disabled"}>${ht("main.onboarding.openDashboard")}</button>
            ${checklist ? "" : checkAgainButton("refresh-runtime", firstRunChecking || checking)}
          </div>
          <div id="docker-guide"></div>
          <div id="install-guides" class="guide-grid"></div>
  `, {wide: true});
  wireChrome();
  document.querySelector("#continue-btn")?.addEventListener("click", finishOnboarding);
  document.querySelector("#refresh-runtime")?.addEventListener("click", async () => {
    if (firstRunChecking) return;
    // HostCheck reads this PC afresh, so a fix the user just made shows at once.
    // The button is busy and disabled until it answers.
    firstRunChecking = true;
    render();
    try {
      await hostCheck();
    } catch (error) {
      showErrorToast({scope: "runtime", error: String(error)});
    } finally {
      firstRunChecking = false;
      render();
    }
  });
  const holder = document.querySelector<HTMLDivElement>("#docker-guide");
  if (checklist && holder) {
    dockerGuide = new DockerGuide(holder, guideDeps(finishOnboarding), {resume: setupResume, result: firstRunHost, checkFailed: !firstRunHost});
  }
  renderGuides(guidesBesideChecklist(current.guides || [], checklist));
}

async function finishOnboarding() {
  await CompleteOnboarding();
  await loadAppState();
  render();
}

// First run's first reading of this PC. It lands after the first draw, so the
// runtime step draws again with the reason and the checklist it brings.
let firstRunHostPending = false;
async function firstRunHostCheck() {
  if (firstRunHostPending) return;
  firstRunHostPending = true;
  try {
    await hostCheck();
  } catch {
    // hostCheck has already published the unknown status.
  } finally {
    firstRunHostTried = true;
    firstRunHostPending = false;
    if (state && !state.config.firstRunComplete && onboardingStep === "runtime") render();
  }
}

// The runtime page: the runtime card, then on Windows the Docker checklist and
// elsewhere the install guides. The runtime status in the top bar opens it.
function renderRuntimeView(current: AppState) {
  const card = runtimeCard(current.runtime);
  root.innerHTML = withChrome(`
    <div class="app-layout">
      <div class="main-content">
        ${topbar("runtime", current)}
        <main class="page-content">
          ${pageHead(t("main.runtime.title"))}
          <div id="runtime-card-slot">${card.html}</div>
          <div id="docker-guide"><p class="muted compact-copy">${ht("main.runtime.checking")}</p></div>
          <div id="install-guides" class="guide-grid"></div>
        </main>
        ${pageFoot()}
      </div>
    </div>
  `);
  wireChrome();
  wireShellNav();
  maybeResetScroll();
  const holder = document.querySelector<HTMLDivElement>("#docker-guide");
  const guides = current.guides || [];
  const runtimeViewCurrent = () => activeView === "runtime" && !!holder?.isConnected;
  // The checklist reads the PC when it opens; outside Windows the reading says so
  // and the install guides stay the whole page (render/runtimepage.ts).
  void loadRuntimePage(hostCheck, guides, {
    current: runtimeViewCurrent,
    showGuides: renderGuides,
    showHolder: (html) => {
      if (!holder) return;
      holder.innerHTML = html;
      holder.querySelector("[data-runtime-recheck]")?.addEventListener("click", () => render());
    },
    readResume: SetupResume,
    showChecklist: (result, resume) => {
      if (!holder || !state) return;
      dockerGuide = new DockerGuide(holder, guideDeps(() => showView("dashboard")), {resume, result});
    },
  });
}

// First run: the same bar as the app, one column, one step at a time.
function gateBar() {
  return `<header class="gate-bar"><span class="topbar-brand">${officialLogoMark()}<span>CashPilot</span></span></header>`;
}

// First run, step 2: Run everything here, or Join my CashPilot.
function renderModeStep() {
  root.innerHTML = firstRunScreen("mode", {bar: gateBar(), path: firstRunPath, platform: chromePlatform});
  wireChrome();
  document.querySelectorAll<HTMLButtonElement>("[data-mode-choice]").forEach((button) => {
    button.addEventListener("click", async () => {
      if (button.dataset.modeChoice === "follower") {
        firstRunPath = "follower";
        onboardingStep = "join";
        render();
        return;
      }
      try {
        await StartAsLead();
        await loadAppState();
      } catch (error) {
        showErrorToast({scope: "mode", error: String(error)});
        return;
      }
      firstRunPath = "lead";
      onboardingStep = "runtime";
      render();
    });
  });
}

// First run, the join step of Join my CashPilot.
function renderJoinStep() {
  root.innerHTML = firstRunScreen("join", {bar: gateBar(), path: firstRunPath, platform: chromePlatform});
  wireChrome();
  wireJoinForm(document, () => {
    firstRunPath = "";
    onboardingStep = "mode";
    render();
  }, async () => {
    await loadAppState();
    onboardingStep = "runtime";
    render();
  });
}

function renderWelcome() {
  root.innerHTML = firstRunScreen("welcome", {bar: gateBar(), path: firstRunPath, platform: chromePlatform});
  wireChrome();
  document.querySelector("#get-started")?.addEventListener("click", () => {
    onboardingStep = "mode";
    render();
  });
}

function renderGuides(guides: InstallGuide[]) {
  const holder = document.querySelector<HTMLDivElement>("#install-guides");
  if (!holder) return;
  holder.innerHTML = guides.map((guide) => `
    <article class="guide">
      <h3>${escapeHtml(guide.name)}</h3>
      <p>${escapeHtml(guide.description)}</p>
      <button class="guide-link" data-url="${escapeHtml(guide.url)}">${ht("main.guides.open")}</button>
      ${(guide.commands || []).map((cmd) => `<code>${escapeHtml(cmd)}</code>`).join("")}
      ${(guide.notes || []).map((note) => `<small>${escapeHtml(note)}</small>`).join("")}
    </article>
  `).join("");
  holder.querySelectorAll<HTMLButtonElement>("[data-url]").forEach((button) => {
    button.addEventListener("click", () => {
      const url = button.dataset.url;
      if (url) BrowserOpenURL(url);
    });
  });
}


function setRuntimeReading(runtime: RuntimeStatus, notice: NotificationItem | null) {
  if (!state) return;
  const current = { ...state, ...withRuntimeReading(state, runtime, notice) };
  setState(current);
  updateRuntimeSurfaces(current);
}

function updateRuntimeSurfaces(current: AppState) {
  const slot = document.querySelector("#runtime-card-slot");
  if (slot) {
    const card = runtimeCard(current.runtime);
    slot.innerHTML = card.html;
    const go = document.querySelector<HTMLButtonElement>("#continue-btn");
    if (go) go.disabled = !card.canContinue;
  }
  if (!current.config.firstRunComplete) return;
  if (activeView === "dashboard") {
    render();
    return;
  }
  updateRuntimeChrome(current);
  // Import's Deploy, Fleet's proxied copies and Activity's sampling line follow Docker.
  if (dockerChanged(current.runtime)) {
    if (activeView === "import") renderImportIfShown();
    else if (activeView === "fleet") redrawFleetProxies(current);
    else if (activeView === "activity") redrawActivity();
  }
  if (activeView === "wizard") {
    for (const draw of wizardPreflightDraws.values()) draw();
    const summary = document.querySelector("#wizard-runtime-summary");
    if (summary) summary.innerHTML = wizardSummaryServices((current.services || []).filter((service) => wizardSelected.includes(service.slug)));
  }
  if (activeView === "settings") {
    const card = document.querySelector("#runtime-settings-slot");
    if (card) {
      card.innerHTML = renderRuntimeSettings(current.runtime);
      wireShellNav(card);
    }
    const provider = document.querySelector("[data-runtime-provider-state]");
    if (provider) provider.outerHTML = runtimeProviderNote(current.runtime);
    const fence = document.querySelector("[data-fence-status]");
    if (fence) fence.outerHTML = renderFenceStatusLine(current.isolation, current.runtime, "small");
  }
}

// A Windows host reading can finish after GetAppState returned. Update the open
// surfaces without replacing any in-progress form.
async function refreshRuntimeSnapshot() {
  // The checklist already starts its own host check.
  if (!state?.config.firstRunComplete || activeView === "runtime") return;
  await loadAppState("runtime");
}

function showView(view: View) {
  setActiveView(view);
  render();
  // These views draw Docker controls from the shared reading. Docker may have
  // started or stopped outside CashPilot since it was read, so read it again.
  if (view === "dashboard" || view === "import" || view === "fleet" || view === "activity") void refreshRuntimeSnapshot();
}

function openWizard(input?: string | Event) {
  closeWizardDeployDrafts();
  const slug = typeof input === "string" ? input : "";
  setActiveView("wizard");
  wizardStep = slug ? 3 : 1;
  wizardSelected = slug ? [slug] : [];
  wizardRouteDrafts = {};
  wizardWhereDrafts = {};
  const service = state?.services.find((svc) => svc.slug === slug);
  wizardCategories = service ? [service.category] : [];
  render();
}

function renderSetupWizard(current: AppState) {
  // Reuse only the edits from cards that stay open during this redraw.
  const secretDrafts = new Map([...root.querySelectorAll<HTMLInputElement>('[data-wizard-env][type="password"]')]
    .filter((input) => input.value)
    .map((input) => [wizardSecretInputKey(input), input.value]));
  const services = current.services || [];
  const categories = wizardCategoryChoices(services);
  if (wizardCategories.length === 0 && categories.length > 0) {
    wizardCategories = [categories[0]];
  }
  const filtered = services.filter((svc) => wizardCategories.includes(svc.category));
  const selectedServices = services.filter((svc) => wizardSelected.includes(svc.slug));
  root.innerHTML = withChrome(`
    <div class="app-layout">
      <div class="main-content">
        ${topbar("wizard", current)}
      <main class="page-content setup-content">
        ${pageHead(t("main.wizard.title"), `<button class="btn btn-ghost btn-sm" id="close-wizard">${ht("main.wizard.backToDashboard")}</button>`)}
        <p class="page-lede">${ht("main.wizard.lede")}</p>
        ${renderWizardProgress()}
        <section class="panel wizard-panel active">
          ${wizardStep === 1 ? renderWizardCategories(categories) : ""}
          ${wizardStep === 2 ? renderWizardServices(filtered) : ""}
          ${wizardStep === 3 ? renderWizardSetup(selectedServices) : ""}
          ${wizardStep === 4 ? renderWizardSummary(selectedServices) : ""}
        </section>
        <div class="wizard-footer">
          <button class="secondary" id="wizard-prev" ${wizardStep === 1 ? "disabled" : ""}>${ht("main.wizard.back")}</button>
          <button class="primary" id="wizard-next">${wizardStep === 4 ? ht("main.wizard.goToDashboard") : wizardStep === 3 ? ht("main.wizard.toSummary") : ht("main.wizard.next")}</button>
        </div>
      </main>
        ${pageFoot()}
      </div>
    </div>
  `);
  wireChrome();
  wireShellNav();
  maybeResetScroll();
  document.querySelector("#close-wizard")?.addEventListener("click", closeWizard);
  document.querySelector("#wizard-prev")?.addEventListener("click", () => {
    if (wizardStep > 1) {
      wizardStep -= 1;
      render();
    }
  });
  document.querySelector("#wizard-next")?.addEventListener("click", () => {
    if (wizardStep === 1 && wizardCategories.length === 0) return;
    if (wizardStep === 2 && wizardSelected.length === 0) return;
    if (wizardStep === 4) {
      closeWizard();
      return;
    }
    wizardStep += 1;
    render();
  });
  document.querySelectorAll<HTMLButtonElement>("[data-category]").forEach((button) => {
    button.addEventListener("click", () => {
      const category = button.dataset.category || "";
      wizardCategories = wizardCategories.includes(category)
        ? wizardCategories.filter((item) => item !== category)
        : [...wizardCategories, category];
      wizardSelected = wizardSelected.filter((slug) => {
        const service = services.find((svc) => svc.slug === slug);
        return service ? wizardCategories.includes(service.category) : false;
      });
      render();
    });
  });
  document.querySelectorAll<HTMLButtonElement>("[data-wizard-service]").forEach((button) => {
    button.addEventListener("click", () => {
      const slug = button.dataset.wizardService || "";
      wizardSelected = wizardSelected.includes(slug)
        ? wizardSelected.filter((item) => item !== slug)
        : [...wizardSelected, slug];
      render();
    });
  });
  document.querySelectorAll<HTMLSelectElement>("[data-wizard-route]").forEach((select) => {
    select.addEventListener("change", () => {
      wizardRouteDrafts[select.dataset.wizardRoute || ""] = routeChoice(select.value);
    });
  });
  document.querySelectorAll<HTMLSelectElement>("[data-wizard-where]").forEach((select) => {
    select.addEventListener("change", () => {
      select.setCustomValidity("");
      wizardWhereDrafts[select.dataset.wizardWhere || ""] = whereChoice(select.value);
    });
  });
  document.querySelectorAll<HTMLButtonElement>("[data-wizard-action]").forEach((button) => {
    button.addEventListener("click", () => {
      const slug = button.dataset.slug || "";
      const action = button.dataset.wizardAction || "";
      if (action === "deploy") {
        const where = button.closest("[data-form-slug]")?.querySelector<HTMLSelectElement>("[data-wizard-where]");
        const workerId = whereChoice(where?.value);
        const refusal = missingWizardWorker(workerId);
        where?.setCustomValidity(refusal);
        if (refusal) where?.reportValidity();
      }
      void runWizardAction(slug, action);
    });
  });
  document.querySelectorAll<HTMLButtonElement>("[data-compose-export]").forEach((button) => {
    button.addEventListener("click", () => {
      const slug = button.dataset.composeExport || "";
      const arch = document.querySelector<HTMLSelectElement>(`[data-compose-arch="${slug}"]`)?.value || "";
      void exportCompose([slug], arch, slug);
    });
  });
  document.querySelectorAll<HTMLButtonElement>("[data-compose-export-selection]").forEach((button) => {
    button.addEventListener("click", () => {
      const slugs = (button.dataset.composeExportSelection || "").split(" ").filter(Boolean);
      const arch = document.querySelector<HTMLSelectElement>(`[data-compose-arch="selection"]`)?.value || "";
      void exportCompose(slugs, arch, "compose-selection");
    });
  });
  wireSessionConsent(document);
  wireWalletChoices();
  for (const input of root.querySelectorAll<HTMLInputElement>('[data-wizard-env][type="password"]')) {
    input.value = secretDrafts.get(wizardSecretInputKey(input)) || "";
  }
  fillNewWalletPanel();
  selectedServices.forEach((service) => {
    if (service.collector?.accrual === "pool") {
      const card = root.querySelector(`[data-form-slug="${CSS.escape(service.slug)}"]`);
      const facts = card?.querySelector<HTMLElement>("[data-payout-facts]");
      const output = card?.querySelector<HTMLElement>("[data-output-slug]");
      card?.querySelectorAll("[data-wizard-env]").forEach((input) => {
        input.addEventListener("input", () => {
          if (facts) facts.innerHTML = renderPayoutFacts(service);
          if (output) output.textContent = "";
        });
      });
    }
    void hydrateWizardForm(service);
  });
  selectedServices.forEach((service) => void hydrateWizardPreflight(service));
  selectedServices.forEach((service) => void hydratePayouts(service));
}

// The payout ledger under a service's card: load it, then wire its record form
// and Remove buttons. A record or a removal refreshes the summary in place (not a
// full render, which would drop credentials typed but not saved yet).
async function hydratePayouts(service: Service) {
  const box = document.querySelector<HTMLElement>(`[data-payouts-slug="${CSS.escape(service.slug)}"]`);
  if (!box) return;
  const payouts = await ListPayouts(service.slug).catch(() => null);
  box.innerHTML = payoutLedger(service, payouts);
  box.querySelector<HTMLButtonElement>("[data-record-payout]")?.addEventListener("click", () => void recordPayout(service, box));
  box.querySelectorAll<HTMLButtonElement>("[data-remove-payout]").forEach((button) => {
    button.addEventListener("click", () => void removePayout(service, Number(button.dataset.removePayout)));
  });
}

async function recordPayout(service: Service, box: HTMLElement) {
  const field = (name: string) => box.querySelector<HTMLInputElement>(`[data-payout-field="${name}"]`)?.value.trim() || "";
  const amount = Number(field("amount"));
  if (!(amount > 0)) {
    showErrorToast({scope: "cash-out", error: t("main.payout.enterAmount")});
    return;
  }
  try {
    const payout = await RecordPayout(service.slug, amount, field("currency"), field("method"), field("date"));
    if (payout.fxRateUsd === null || payout.fxRateUsd === undefined) {
      showInfoToast({scope: "cash-out", message: t("main.payout.noRate")});
    }
    await afterPayoutChange(service);
  } catch (error) {
    showErrorToast({scope: "cash-out", error: String(error)});
  }
}

async function removePayout(service: Service, id: number) {
  if (!confirm(t("main.payout.removeConfirm"))) return;
  try {
    await RemovePayout(id);
    await afterPayoutChange(service);
  } catch (error) {
    showErrorToast({scope: "cash-out", error: String(error)});
  }
}

async function afterPayoutChange(service: Service) {
  await hydratePayouts(service);
  const summary = await GetEarningsSummary().catch(() => null);
  if (state && summary) setState({...state, summary});
}

function renderWizardProgress() {
  const labels = [ht("main.wizard.step.categories"), ht("main.wizard.step.services"), ht("main.wizard.step.setup"), ht("main.wizard.step.summary")];
  return `
    <div class="wizard-progress">
      ${labels.map((label, index) => {
        const step = index + 1;
        return `
          <div class="wizard-step ${wizardStep === step ? "active" : step < wizardStep ? "completed" : ""}">
            <span class="wizard-step-number">${step}</span>
            <span class="wizard-step-label">${label}</span>
          </div>
          ${step < labels.length ? `<div class="wizard-step-connector ${step < wizardStep ? "completed" : ""}"></div>` : ""}
        `;
      }).join("")}
    </div>
  `;
}

function renderWizardCategories(categories: string[]) {
  return `
    <h2>${ht("main.wizard.categories.title")}</h2>
    <p class="muted">${ht("main.wizard.categories.lede")}</p>
    <div class="wizard-category-grid">
      ${categories.map((category) => `
        <button class="wizard-category ${wizardCategories.includes(category) ? "selected" : ""}" data-category="${category}">
          <strong>${escapeHtml(wizardCategoryName(category))}</strong>
          <span>${escapeHtml(wizardCategoryCopy(category))}</span>
        </button>
      `).join("")}
    </div>
  `;
}

// A category card's title. The wizard has always written DePIN as "Depin"; the
// catalog's kind names (kindLabel) give every other one the same word.
function wizardCategoryName(category: string) {
  return category === "depin" ? capitalize(category) : kindLabel(category) || capitalize(category);
}

function renderWizardServices(services: Service[]) {
  return `
    <h2>${ht("main.wizard.services.title")}</h2>
    <p class="muted">${ht("main.wizard.services.lede")}</p>
    <div class="wizard-service-grid">
      ${services.map((service) => `
        <button class="wizard-service ${wizardSelected.includes(service.slug) ? "selected" : ""}" data-wizard-service="${escapeHtml(service.slug)}">
          <div class="service-icon">${escapeHtml(service.name[0] || "?")}</div>
          <div>
            <strong>${escapeHtml(service.name)}</strong>
            <span>${escapeHtml(service.shortDescription || service.category)}</span>
            <small>${wizardServiceMeta(service)}</small>
          </div>
        </button>
      `).join("") || `<p class="muted">${ht("main.wizard.services.none")}</p>`}
    </div>
  `;
}

function renderWizardSetup(services: Service[]) {
  if (services.length === 0) {
    return `<p class="muted">${ht("main.wizard.setup.none")}</p>`;
  }
  return `
    <h2>${ht("main.wizard.setup.title")}</h2>
    <p class="muted">${ht("main.wizard.setup.lede")}</p>
    ${composeSelectionExport(services)}
    <div class="wizard-setup-list">
      ${services.map((service) => renderWizardServiceSetup(service, state?.collectorFields, state?.hostname, state?.summary?.breakdown, deploymentOf(service.slug)?.customImage, state?.scaling?.[service.slug], deploymentOf(service.slug)?.instances, state?.route, wizardRouteDrafts[service.slug], state?.config?.sessionConsent, Boolean(deploymentOf(service.slug)), state?.workerTargets, wizardWhereDrafts[service.slug], wizardDeployFeedback[service.slug])).join("")}
    </div>
  `;
}

function renderWizardSummary(services: Service[]) {
  return `
    <div class="wizard-summary">
      <h2>${ht("main.wizard.summary.title")}</h2>
      <p class="muted">${ht("main.wizard.summary.lede")}</p>
      <div class="earnings-breakdown" id="wizard-runtime-summary">${wizardSummaryServices(services)}</div>
    </div>
  `;
}

function wizardSummaryServices(services: Service[]) {
  return services.map((service) => {
    const gap = state && wizardWhereDrafts[service.slug] == null && localDockerGap(service, state.runtime);
    const status = service.manualOnly ? ht("main.wizard.summary.tracking") : gap ? ht("main.wizard.summary.checkDocker") : ht("main.wizard.summary.ready");
    return `<div class="earning-chip"><span>${escapeHtml(service.name)}</span><strong>${status}</strong><small>${escapeHtml(service.category)}</small></div>`;
  }).join("");
}

function deploymentOf(slug: string): Deployment | undefined {
  return state?.deployments?.find((deployment) => deployment.slug === slug);
}

// The Image box's answer for a deploy: null keeps the recorded image (also when the
// card has no box at all), "" goes back to the catalog's.
function readWizardImage(slug: string): string | null {
  const input = document.querySelector<HTMLInputElement>(`[data-form-slug="${slug}"] [data-wizard-image]`);
  return input ? imageChoice(input.value, input.dataset.initial || "") : null;
}

// The Instances box's answer for a deploy: null keeps the recorded count (also when
// the card has no box, or the box is locked).
function readWizardInstances(slug: string): number | null {
  const input = document.querySelector<HTMLInputElement>(`[data-form-slug="${slug}"] [data-wizard-instances]`);
  return input ? instancesChoice(input.value, input.dataset.initial || "", input.disabled) : null;
}

// The Route box's answer: a proxy id, or null for this computer's own IP.
function readWizardRoute(slug: string): number | null {
  const select = document.querySelector<HTMLSelectElement>(`[data-form-slug="${slug}"] [data-wizard-route]`);
  return select ? routeChoice(select.value) : null;
}

// The Where box's answer: a worker id, or null for this computer.
function readWizardWhere(slug: string): number | null {
  const select = document.querySelector<HTMLSelectElement>(`[data-form-slug="${slug}"] [data-wizard-where]`);
  return select ? whereChoice(select.value) : null;
}

function missingWizardWorker(workerId: number | null): string {
  if (workerId === null || state?.workerTargets?.some((worker) => worker.id === workerId)) return "";
  return t("main.wizard.workerUnavailable");
}

function closeWizard() {
  dropNewWalletPhrase();
  wizardStep = 1;
  wizardRouteDrafts = {};
  wizardWhereDrafts = {};
  showView("dashboard");
}

function wizardSecretInputKey(input: HTMLInputElement) {
  return JSON.stringify([input.closest<HTMLElement>("[data-form-slug]")?.dataset.formSlug, input.dataset.wizardEnv]);
}

function closeWizardDeployDrafts() {
  for (const input of root.querySelectorAll<HTMLInputElement>('[data-wizard-env][type="password"]')) input.value = "";
  for (const settings of wizardDeploying.values()) {
    settings.open = false;
    clearRequestSecrets(settings.values, settings.secretKeys, settings.wallet);
  }
  for (const feedback of Object.values(wizardDeployFeedback)) delete feedback.retrySecret;
}

function wizardCredentialInputs(slug: string) {
  return document.querySelectorAll<HTMLInputElement>(`[data-form-slug="${CSS.escape(slug)}"] [data-wizard-env]`);
}

function markWizardSecretsSaved(slug: string, keys: string[]) {
  for (const input of wizardCredentialInputs(slug)) {
    if (input.type === "password" && keys.includes(input.dataset.wizardEnv || "")) {
      input.dataset.savedSecret = "true";
      input.placeholder = t("main.wizard.secretSaved");
    }
  }
}

async function hydrateWizardForm(service: Service) {
  const inputs = wizardCredentialInputs(service.slug);
  try {
    const { values, savedSecrets } = await GetCredentials(service.slug);
    for (const input of inputs) {
      if (!input.isConnected) continue;
      const key = input.dataset.wizardEnv || "";
      if (input.type === "password") {
        if (savedSecrets[key]) {
          input.dataset.savedSecret = "true";
          input.placeholder = t("main.wizard.secretSaved");
        }
      } else if (values[key]) {
        input.value = values[key];
      }
    }
  } catch (error) {
    showErrorToast({scope: "credentials", error: String(error)});
  }
}

// The pre-deploy check, filled in beside the Deploy button once the backend has
// answered. It runs after the card is on screen because it talks to the container
// runtime for the engine architecture. The shared Docker status drives the local
// Deploy button and setup message while those findings load.
async function hydrateWizardPreflight(service: Service) {
  const slot = document.querySelector<HTMLDivElement>(`[data-preflight-slug="${service.slug}"]`);
  if (!slot) return;
  const select = document.querySelector<HTMLSelectElement>(`[data-wizard-where="${service.slug}"]`);
  const deploy = document.querySelector<HTMLButtonElement>(`[data-wizard-action="deploy"][data-slug="${service.slug}"]`);
  let report: PreflightReport | null = null;
  const draw = () => {
    if (!slot.isConnected || !state) return;
    const worker = whereChoice(select?.value);
    const gap = localDockerGap(service, state.runtime);
    if (deploy) deploy.disabled = service.manualOnly || (worker === null && !!gap);
    slot.innerHTML = renderPreflight(report, worker, gap);
    slot.querySelector('[data-view="runtime"]')?.addEventListener("click", () => {
      ({ step: wizardStep, drafts: wizardRouteDrafts } = wizardAfterNav("runtime", wizardStep));
      wizardWhereDrafts = {};
      requestScrollReset();
      showView("runtime");
    });
  };
  wizardPreflightDraws.set(service.slug, draw);
  select?.addEventListener("change", draw);
  draw();
  report = await PreflightService(service.slug).catch(() => null);
  draw();
}

function readWizardForm(slug: string) {
  const values: Record<string, string> = {};
  const savedSecrets: Record<string, boolean> = {};
  const secretKeys: string[] = [];
  for (const input of wizardCredentialInputs(slug)) {
    const key = input.dataset.wizardEnv || "";
    values[key] = input.value;
    if (input.type === "password") {
      if (input.dataset.savedSecret) savedSecrets[key] = true;
      secretKeys.push(key);
      input.value = "";
    }
  }
  const typedSecrets = secretKeys.filter((key) => values[key].trim());
  return { values, savedSecrets, secretKeys, typedSecrets };
}

function clearRequestSecrets(values: Record<string, string>, keys: string[], wallet?: WalletChoice) {
  for (const key of keys) delete values[key];
  if (wallet) wallet.phrase = "";
}

// Wails serializes the arguments during the call. Drop the secret fields
// before awaiting the reply or refreshing the app.
function sendCredentialRequest<T>(
  values: Record<string, string>, keys: string[], send: (request: Record<string, string>) => Promise<T>,
): Promise<T> {
  const request = { ...values };
  try {
    return send(request);
  } finally {
    clearRequestSecrets(request, keys);
  }
}

// A typed value the catalog constrains (the input carries its pattern) is checked
// in the browser first, so a password pasted where a UUID API key belongs is
// pointed at in the form instead of coming back as a backend error after a save.
// The backend check stays authoritative: this is the early warning, not the gate.
function firstInvalidWizardInput(slug: string): HTMLInputElement | null {
  for (const input of document.querySelectorAll<HTMLInputElement>(`[data-form-slug="${slug}"] [data-wizard-env]`)) {
    if (input.pattern && input.value.trim() && !input.checkValidity()) return input;
  }
  return null;
}

async function runWizardAction(slug: string, action: string) {
  const output = document.querySelector<HTMLPreElement>(`[data-output-slug="${slug}"]`);
  const workerId = action === "deploy" ? readWizardWhere(slug) : null;
  const invalid = workerId === null ? firstInvalidWizardInput(slug) : null;
  if (invalid && action === "save") {
    invalid.reportValidity();
    if (output) output.textContent = t("main.wizard.badShape", {field: invalid.dataset.wizardEnv ?? ""});
    return;
  }
  if (action === "deploy") {
    invalid?.reportValidity();
    if (wizardDeploying.has(slug)) return;
    try {
      await wizardDeploy(slug, workerId, invalid ? invalid.dataset.wizardEnv || t("main.wizard.thisField") : undefined);
    } finally {
      const settings = wizardDeploying.get(slug);
      if (settings) clearRequestSecrets(settings.values, settings.secretKeys, settings.wallet);
      wizardDeploying.delete(slug);
    }
    return;
  }
  if (action !== "save" && action !== "collect") return;
  const { values, secretKeys, typedSecrets } = readWizardForm(slug);
  const pool = action === "collect" ? state?.services?.find((service) => service.slug === slug && service.collector?.accrual === "pool") : undefined;
  const card = pool ? output?.closest(".wizard-setup-card") : null;
  const facts = card?.querySelector<HTMLElement>("[data-payout-facts]");
  const controls = card?.querySelectorAll<HTMLInputElement | HTMLButtonElement>('[data-wizard-env], [data-wizard-action="collect"]');
  try {
    controls?.forEach((control) => { control.disabled = true; });
    if (pool && facts) facts.innerHTML = renderPayoutFacts(pool);
    const saved = sendCredentialRequest(values, secretKeys, (request) => SaveCredentials(slug, request));
    clearRequestSecrets(values, secretKeys);
    await saved;
    markWizardSecretsSaved(slug, typedSecrets);
    const feedback = wizardDeployFeedback[slug];
    if (feedback?.retrySecret) {
      delete feedback.retrySecret;
      setWizardDeployFeedback(slug, feedback);
    }
    if (action === "save") {
      if (output) output.textContent = t("main.wizard.credentialsSaved");
      return;
    }
    const record = await CollectService(slug);
    if (pool && facts) {
      const balance = record.error ? null : { amount: record.balance, currency: record.currency };
      facts.innerHTML = renderPayoutFacts(pool, balance);
    }
    if (output) {
      const success = facts ? t("main.wizard.poolUpdated") : t("main.service.collected", {amount: formatBalance(record.balance, record.currency)});
      output.textContent = record.error || success;
    }
    await loadAppState();
  } catch (error) {
    if (output) output.textContent = String(error);
  } finally {
    controls?.forEach((control) => { control.disabled = false; });
    clearRequestSecrets(values, secretKeys);
  }
}

function setWizardDeployFeedback(slug: string, status: DeployFeedback) {
  wizardDeployFeedback[slug] = status;
  const panel = document.querySelector<HTMLDivElement>(`[data-deploy-panel="${CSS.escape(slug)}"]`);
  if (!panel) return;
  panel.innerHTML = renderDeployFeedback(status);
  panel.scrollIntoView({ block: "nearest" });
}

function sayDeploy(slug: string, kind: DeployStatus["kind"], text: string) {
  setWizardDeployFeedback(slug, { kind, text });
}

interface WizardDeploySettings {
  open: boolean;
  values: Record<string, string>;
  proxyId: number | null;
  image: string | null;
  instances: number | null;
  route: RouteState | null | undefined;
  secretKeys: string[];
  typedSecrets: string[];
  wallet?: WalletChoice;
}

// A deploy from the card: every field marked * is filled, and when Windows will
// show its admin prompt, CashPilot's own screen comes first. Then the deploy, whose
// answer replaces "Deploying..." next to Deploy however it ends.
async function wizardDeploy(slug: string, workerId: number | null, invalidField?: string) {
  const service = state?.services?.find((item) => item.slug === slug);
  const name = service?.name || slug;
  const fields = service && !service.custom ? serviceFormFields(service, state?.collectorFields) : [];
  const panel = document.querySelector<HTMLDivElement>(`[data-deploy-panel="${slug}"]`);
  const { values, secretKeys, typedSecrets, savedSecrets } = readWizardForm(slug);
  const settings: WizardDeploySettings = {
    open: true, values, secretKeys, typedSecrets,
    proxyId: readWizardRoute(slug),
    image: readWizardImage(slug),
    instances: readWizardInstances(slug),
    route: state?.route,
    wallet: workerId === null && seedFileVar(service) ? readWalletChoice(slug) : undefined,
  };
  wizardDeploying.set(slug, settings);
  const restoreSecretEdits = () => {
    if (!settings.open) return false;
    let restored = false;
    for (const input of wizardCredentialInputs(slug)) {
      const key = input.dataset.wizardEnv || "";
      if (input.type === "password" && typedSecrets.includes(key) && values[key] && !input.value) {
        input.value = values[key];
        restored = true;
      }
    }
    clearRequestSecrets(values, secretKeys);
    return restored;
  };
  const say = (kind: DeployStatus["kind"], text: string) => {
    if (kind === "partial") {
      markWizardSecretsSaved(slug, typedSecrets);
      clearRequestSecrets(values, secretKeys);
    }
    const retrySecret = (kind === "failed" || kind === "cancelled") && restoreSecretEdits();
    setWizardDeployFeedback(slug, { kind, text, retrySecret, worker: workerId !== null });
  };
  const { proxyId, route } = settings;
  const replacesLocal = proxyId === null
    ? state?.deployments?.some((deployment) => deployment.slug === slug)
    : route?.recorded?.[slug] === proxyId;
  const outcome = await runCheckedDeploy(fields, values, proxyId === null, t("main.deploy.deploying", {name}), {
    confirmReplace: (message) => confirm(message),
    adminStep: () => DeployAdminStep(slug),
    askConsent: (step) => askDeployConsent(panel, name, step),
    say,
    deploy: async (approval, worker) => {
      if (!settings.open) return { kind: "cancelled", text: t("main.deploy.setupClosed") };
      const answer = await deployFromCard(slug, settings, worker, approval);
      if (answer.kind === "ok") clearRequestSecrets(values, secretKeys);
      return answer;
    },
  }, {
    workerId,
    workers: state?.workerTargets,
    workerBusyText: (worker) => t("main.deploy.deployingToWorker", {name, worker: worker.name}),
    invalidField,
    savedSecrets,
    thirdPartyAck: thirdPartyAckGiven(service,
      Boolean(document.querySelector<HTMLInputElement>(`[data-third-party-ack="${CSS.escape(slug)}"]`)?.checked)),
    localReplacement: replacesLocal
      ? proxyId === null ? t("main.deploy.redeployHere", {name}) : t("main.deploy.redeployProxy", {name})
      : undefined,
  }).catch((error) => {
    say("failed", deployErrorText(error));
    return null;
  });
  const form = document.querySelector<HTMLElement>(`[data-form-slug="${slug}"]`);
  form?.querySelectorAll<HTMLInputElement>("[data-wizard-env]").forEach((input) => input.removeAttribute("aria-invalid"));
  if (!outcome || outcome.kind === "done") return;
  if (outcome.kind === "missing") {
    const keys = new Set(outcome.missing.map((field) => field.key));
    form?.querySelectorAll<HTMLInputElement>("[data-wizard-env]").forEach((input) => {
      if (keys.has(input.dataset.wizardEnv || "")) input.setAttribute("aria-invalid", "true");
    });
    setWizardDeployFeedback(slug, { kind: "missing", missing: outcome.missing, retrySecret: restoreSecretEdits() });
    form?.querySelector<HTMLInputElement>('[aria-invalid="true"]')?.focus();
    return;
  }
  if (outcome.kind === "cancelled") say("cancelled", cancelledText());
  else say("failed", outcome.message);
}

// The deploy itself, once the card's checks passed: to a worker, with a wallet
// seed (Sia's hostd), or on this computer, directly or through a proxy. Every path
// answers with what the note next to Deploy says.
async function deployFromCard(
  slug: string, settings: WizardDeploySettings, worker: WorkerTarget | undefined, approval: AdminStep | null,
): Promise<DeployAnswer> {
  const { values, proxyId, image, instances, route, secretKeys, typedSecrets, wallet } = settings;
  if (worker) {
    const outcome = await runWorkerDeploy(slug, worker, proxyId, instances, {
      confirm: (message) => settings.open && confirm(message),
      deploy: (yes) => sendCredentialRequest(values, secretKeys, (request) =>
        DeployToWorker(slug, { workerId: worker.id, values: request, image: image || "", ...yes }),
      ),
    });
    if (outcome.kind === "deployed") {
      if (!outcome.result.credentialWarning) markWizardSecretsSaved(slug, typedSecrets);
      return { kind: "ok", text: workerDeployText(outcome.result) };
    }
    return { kind: "cancelled", text: outcome.kind === "refused" ? outcome.message : t("main.deploy.nothingDeployed") };
  }
  if (wallet) return runWalletDeploy(slug, values, image, instances, wallet, secretKeys, typedSecrets);
  const outcome = await runRouteDeploy(slug, proxyId, image, instances, route, {
    confirm: (message) => confirm(message),
    routed: (proxyId) => sendCredentialRequest(values, secretKeys, (request) =>
      DeployServiceRouted(slug, request, proxyId, readAcks("data-wizard-route-ack", slug)),
    ),
    direct: (leaveRoute) => sendCredentialRequest(values, secretKeys, (request) => {
      if (approval) return DeployServiceWithAdminApproval(slug, request, image, instances, leaveRoute, approval);
      return leaveRoute ? DeployServiceLeavingRoute(slug, request, image, instances) : DeployService(slug, request, image, instances);
    }),
  });
  if (outcome.kind === "refused" || outcome.kind === "cancelled") {
    return { kind: "cancelled", text: outcome.kind === "refused" ? outcome.message : t("main.deploy.nothingDeployed") };
  }
  markWizardSecretsSaved(slug, typedSecrets);
  const followUp = {
    failure: t("main.deploy.refreshFailed"),
    run: async () => {
      await loadAppState();
      return deviceLinkText(state?.services?.find((service) => service.slug === slug), values, state?.addedDevices?.[slug] || "", state?.retryingDevices?.[slug] || "");
    },
  };
  if (outcome.kind === "routed") {
    return { kind: "ok", text: routedDeployText(outcome.result, ""), followUp };
  }
  const deployment = outcome.deployment;
  // The box now holds what runs, so a second Deploy without an edit keeps it.
  const imageInput = document.querySelector<HTMLInputElement>(`[data-form-slug="${slug}"] [data-wizard-image]`);
  if (imageInput) {
    imageInput.value = deployment.customImage || "";
    imageInput.dataset.initial = deployment.customImage || "";
  }
  const instancesInput = document.querySelector<HTMLInputElement>(`[data-form-slug="${slug}"] [data-wizard-instances]`);
  if (instancesInput) {
    instancesInput.value = String(deployment.instances || 1);
    instancesInput.dataset.initial = String(deployment.instances || 1);
  }
  return { kind: "ok", text: t("main.deploy.deployed"), followUp };
}

// A wallet seed kept in a file (Sia's hostd; render/wallet.ts). The phrase is in this
// file's memory only while a panel shows it: newWallet from the deploy that made a
// wallet until its three words are checked back or the panel is closed, revealed for
// up to a minute after a reveal. Never in storage, a toast, the console or an error.
let newWallet: (PhrasePanelView & { words: string[] }) | null = null;
function dropNewWalletPhrase() {
  if (!newWallet) return;
  newWallet.words.fill("");
  newWallet = null;
}

// The deploy card's wallet choice: the phrase box shows only for "Use a wallet I
// already have".
function wireWalletChoices() {
  document.querySelectorAll<HTMLFieldSetElement>("[data-wallet-choice]").forEach((box) => {
    const sync = () => {
      const mode = box.querySelector<HTMLInputElement>("[data-wallet-mode]:checked")?.value;
      const phraseBox = box.querySelector<HTMLElement>("[data-wallet-phrase-box]");
      if (phraseBox) phraseBox.hidden = mode !== "import";
    };
    box.querySelectorAll<HTMLInputElement>("[data-wallet-mode]").forEach((radio) => radio.addEventListener("change", sync));
    sync();
  });
}

// The choice in slug's card, with the typed phrase read once and cleared from the box.
function readWalletChoice(slug: string): WalletChoice {
  const box = document.querySelector<HTMLElement>(`[data-wallet-choice="${slug}"]`);
  const mode = (box?.querySelector<HTMLInputElement>("[data-wallet-mode]:checked")?.value || "keep") as WalletChoice["mode"];
  const input = box?.querySelector<HTMLInputElement>("[data-wallet-phrase]");
  const phrase = mode === "import" ? input?.value || "" : "";
  if (input) input.value = "";
  return { mode, phrase };
}

async function runWalletDeploy(
  slug: string, values: Record<string, string>, image: string | null, instances: number | null, choice: WalletChoice,
  secretKeys: string[], typedSecrets: string[],
): Promise<DeployAnswer> {
  const refusal = walletChoiceRefusal(choice);
  if (refusal) return refusal;
  if (choice.mode === "generate") sayDeploy(slug, "busy", t("main.wallet.creating"));
  const result = await sendCredentialRequest(values, secretKeys, (request) => {
    const requestChoice = { ...choice };
    choice.phrase = "";
    try {
      return DeployServiceWallet(slug, request, image, instances, requestChoice);
    } finally {
      requestChoice.phrase = "";
    }
  });
  markWizardSecretsSaved(slug, typedSecrets);
  const wallet = result.wallet;
  dropNewWalletPhrase();
  if (wallet?.phrase) {
    newWallet = { slug, words: phraseWords(wallet.phrase), address: wallet.address || "", step: "show", positions: [], error: "" };
    wallet.phrase = "";
  }
  fillNewWalletPanel();
  return {
    ...walletDeployAnswer(wallet, newWallet !== null),
    followUp: {
      failure: t("main.deploy.refreshFailed"),
      run: async () => { await loadAppState(); },
    },
  };
}

// Draws the one-time panel in its card, and wires it. Called after every wizard draw.
function fillNewWalletPanel() {
  document.querySelectorAll<HTMLElement>("[data-wallet-panel]").forEach((slot) => {
    slot.innerHTML = newWallet && newWallet.slug === slot.dataset.walletPanel ? renderPhrasePanel(newWallet) : "";
  });
  if (!newWallet) return;
  const panel = document.querySelector<HTMLElement>(`[data-wallet-panel="${newWallet.slug}"]`);
  if (!panel) return;
  panel.querySelector("[data-wallet-written]")?.addEventListener("click", () => {
    if (!newWallet) return;
    newWallet.step = "check";
    newWallet.positions = pickPositions(newWallet.words.length, 3, Math.random);
    newWallet.error = "";
    fillNewWalletPanel();
  });
  panel.querySelector("[data-wallet-back]")?.addEventListener("click", () => {
    if (!newWallet) return;
    newWallet.step = "show";
    newWallet.error = "";
    fillNewWalletPanel();
  });
  panel.querySelector("[data-wallet-dismiss]")?.addEventListener("click", () => {
    if (!confirm(t("main.wallet.dismissConfirm"))) return;
    dropNewWalletPhrase();
    fillNewWalletPanel();
  });
  panel.querySelector("[data-wallet-finish]")?.addEventListener("click", () => {
    if (!newWallet) return;
    const inputs = [...panel.querySelectorAll<HTMLInputElement>("[data-wallet-word]")];
    const typed = newWallet.positions.map((position) => inputs.find((input) => input.dataset.walletWord === String(position))?.value || "");
    inputs.forEach((input) => { input.value = ""; });
    if (!wordsMatch(newWallet.words, newWallet.positions, typed)) {
      newWallet.error = t("main.wallet.mismatch");
      fillNewWalletPanel();
      return;
    }
    const { slug, address } = newWallet;
    dropNewWalletPhrase();
    panel.innerHTML = renderPhrasePanel({ slug, words: [], address, step: "done", positions: [], error: "" });
    wireWalletCopy(panel);
  });
  wireWalletCopy(panel);
}

// Save a compose file for one service. The backend generates it, asks where to put
// it, and answers with the path — or with "" when the save dialog was dismissed,
// which is not an error and must not read like one.
async function exportCompose(slugs: string[], arch: string, outputSlug: string) {
  const output = document.querySelector<HTMLPreElement>(`[data-output-slug="${outputSlug}"]`);
  try {
    const path = await ExportCompose(slugs, arch);
    if (output) output.textContent = path ? t("main.compose.saved", {path}) : "";
  } catch (error) {
    if (output) output.textContent = String(error);
  }
}

// The shell and the screens reach the router through these (app/hooks.ts).
setAppHooks({
  render,
  loadAppState,
  refreshRuntimeSnapshot,
  openWizard,
  navigate(view) {
    ({ step: wizardStep, drafts: wizardRouteDrafts } = wizardAfterNav(view, wizardStep));
    wizardWhereDrafts = {};
    requestScrollReset();
    showView(view);
  },
});

void boot();
