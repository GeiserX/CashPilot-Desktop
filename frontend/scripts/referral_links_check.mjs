#!/usr/bin/env node
// One rule, checked on the HTML the app renders: no plain link beside a referral link.
//
// Where a provider has a referral link (referral.code and referral.signup_url), every
// surface that offers it shows ONLY that link to the provider. A second button to the
// same provider (its website, its dashboard, a claim page) lets a new user sign up
// without the code, and the referral quietly earns nothing. A provider with no
// referral link keeps its plain link.
//
// It runs over the real catalog (services/*/*.yml), every provider, on every surface
// that renders provider links: the setup card (signup strip, facts, daily reward) and
// the catalog row. A few fixtures add what the catalog has no entry for today.
//
//   node scripts/referral_links_check.mjs      # against ./.harness-build

import { readFileSync, readdirSync, statSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { renderWizardServiceSetup } from "../.harness-build/render/wizard.js";
import { catalogRow } from "../.harness-build/render/catalog.js";
import { registrableDomain } from "../.harness-build/render/details.js";

let failures = 0;
let checks = 0;

function check(name, condition, detail = "") {
  checks++;
  if (condition) return;
  failures++;
  console.error(`FAIL  ${name}${detail ? `\n      ${detail}` : ""}`);
}

// --- the real catalog -------------------------------------------------------------

const servicesDir = fileURLToPath(new URL("../../services", import.meta.url));

/** A YAML scalar as written on one line: quotes removed, a trailing comment dropped. */
function scalar(raw) {
  let value = raw.trim();
  if (value.startsWith('"') || value.startsWith("'")) {
    const quote = value[0];
    const end = value.indexOf(quote, 1);
    return end > 0 ? value.slice(1, end) : value.slice(1);
  }
  const comment = value.search(/\s#/);
  if (comment >= 0) value = value.slice(0, comment);
  return value.trim();
}

/**
 * The few fields this check needs from one service file: top-level scalars and the
 * scalars one level under referral:, cashout:, docker:, daily_reward: and mining:. Lists, folded
 * text and deeper keys are not read.
 */
function readService(text) {
  const top = {};
  const nested = { referral: {}, cashout: {}, docker: {}, daily_reward: {}, mining: {} };
  let block = "";
  for (const line of text.split("\n")) {
    if (/^\s*(#|$)/.test(line)) continue;
    const topKey = line.match(/^([a-z_]+):(.*)$/);
    if (topKey) {
      block = topKey[1];
      top[block] = scalar(topKey[2]);
      continue;
    }
    const sub = line.match(/^ {2}([a-z_]+):(.*)$/);
    if (sub && nested[block]) nested[block][sub[1]] = scalar(sub[2]);
  }
  return { top, ...nested };
}

function yamlFiles(dir) {
  return readdirSync(dir).flatMap((name) => {
    const path = join(dir, name);
    if (statSync(path).isDirectory()) return name.startsWith("_") ? [] : yamlFiles(path);
    return name.endsWith(".yml") && !name.startsWith("_") ? [path] : [];
  });
}

/** A catalog entry in the shape ListServices() returns, from one service file. */
function toService(file) {
  const { top, referral, cashout, docker, daily_reward: reward, mining } = readService(readFileSync(file, "utf8"));
  const account = referral.account === "false" ? false : null;
  return {
    name: top.name || "",
    slug: top.slug || "",
    category: top.category || "other",
    status: top.status || "active",
    website: top.website || "",
    supportUrl: top.support_url || "",
    description: "",
    shortDescription: "",
    referral: {
      signupUrl: referral.signup_url || "",
      code: referral.code || "",
      codeEntry: referral.code_entry || "",
      program: null,
      bonus: { referrer: "", referee: "" },
      account,
    },
    docker: { image: docker.image || "", env: [], ports: [], volumes: [] },
    requirements: { residentialIp: true },
    cashout: { method: "redirect", dashboardUrl: cashout.dashboard_url || "", minAmount: 0, currency: "USD", notes: "" },
    dailyReward: reward.exists === "true"
      ? { exists: true, what: reward.what || "A reward", window: reward.window || "day", claim: reward.claim || "dashboard", url: reward.url || "", site: reward.site || registrableDomain(reward.url || "") }
      : undefined,
    // The miner fee card on the setup card links mining.dev_fee_source.
    mining: "mining" in top
      ? { devFeePercent: mining.dev_fee_percent ? Number(mining.dev_fee_percent) : null, devFeeSource: (mining.dev_fee_source || "").startsWith("https://") ? mining.dev_fee_source : "", poolFeeNote: "" }
      : null,
    manualOnly: !docker.image && !("native" in top),
    _file: file,
  };
}

const files = yamlFiles(servicesDir);
const catalog = files.map(toService).filter((service) => service.slug && service.name);

// The reader must have read the catalog, or every check below passes on nothing.
check("the catalog was read", catalog.length >= 50 && catalog.length === files.length, `${catalog.length} services from ${files.length} files`);
const honeygain = catalog.find((service) => service.slug === "honeygain");
check(
  "the reader gets a known referral link character for character",
  honeygain?.referral.signupUrl === "https://dashboard.honeygain.com/ref/SERGIB4014" && honeygain?.referral.code === "SERGIB4014",
  JSON.stringify(honeygain?.referral),
);

// --- the rule ---------------------------------------------------------------------

function hasReferral(service) {
  return Boolean((service.referral?.code || "").trim() && (service.referral?.signupUrl || "").trim());
}

/** Our own guide pages, which are not the provider's. */
const OWN_SITE = /^https:\/\/geiserx\.github\.io\/CashPilot\//;

/** The provider's domains: its website, signup, dashboard, support and claim links. */
function providerDomains(service) {
  return new Set(
    [service.website, service.referral?.signupUrl, service.cashout?.dashboardUrl, service.supportUrl, service.dailyReward?.url]
      .map((url) => registrableDomain((url || "").trim()))
      .filter(Boolean),
  );
}

/** Every external link in the markup that opens the provider's own site. */
function providerLinks(service, html) {
  const domains = providerDomains(service);
  return [...html.matchAll(/\bdata-url="([^"]*)"/g)]
    .map((match) => match[1].replaceAll("&amp;", "&"))
    .filter((url) => !OWN_SITE.test(url) && domains.has(registrableDomain(url)));
}

/**
 * A surface obeys the rule when, for a provider with a referral link, the only link
 * to the provider is that referral link (and it is there at all), and for a provider
 * without one, the plain link is there.
 */
function checkSurface(surface, service, html, inUse = false) {
  const links = providerLinks(service, html);
  if (hasReferral(service)) {
    const signup = service.referral.signupUrl.trim();
    // Once the service is in use, its account links (behind the sign-in) may show.
    const account = inUse ? accountUrls(service) : new Set();
    const plain = links.filter((url) => url !== signup && !account.has(url));
    check(
      `${surface}: ${service.slug} shows no plain link beside its referral link`,
      plain.length === 0,
      `referral ${signup}; also offers ${[...new Set(plain)].join(" , ")}`,
    );
    check(`${surface}: ${service.slug} shows its referral link`, links.includes(signup), links.join(" , ") || "(no provider link)");
  } else if ((service.website || service.referral?.signupUrl || "").trim()) {
    check(`${surface}: ${service.slug} without a referral keeps a plain link`, links.length > 0, "(no provider link)");
    check(`${surface}: ${service.slug} shows no provider link twice`, new Set(links).size === links.length, links.join(" , "));
  }
}

/** The account links of a provider: pages behind its sign-in. */
function accountUrls(service) {
  return new Set([service.cashout?.dashboardUrl, service.dailyReward?.url, service.supportUrl].map((url) => (url || "").trim()).filter(Boolean));
}

function setupCard(service, deployed = false, breakdown = null) {
  return renderWizardServiceSetup(service, {}, "desktop", breakdown, null, null, null, null, null, {}, deployed);
}

function checkService(service) {
  checkSurface("setup card", service, setupCard(service));
  checkSurface("setup card, deployed", service, setupCard(service, true), true);
  checkSurface("catalog row", service, catalogRow(service, undefined, false));
}

const withReferral = catalog.filter(hasReferral);
check("the catalog has referral links to check", withReferral.length >= 20, `${withReferral.length} with a referral link`);
catalog.forEach(checkService);

// Field help shows in every state, in use too, so a referral link in it shows its
// words and no address (render/fields.ts). The signup section draws the referral
// link instead, and it must keep the URL exactly as the catalog has it: its code
// often sits in a query ("?ref=") and a URL may hold "%", which a plain-address
// pattern refuses, so a stricter check there would drop the referral link and its
// earnings without a sound.
const escapeText = (value) => value.replaceAll("&", "&amp;").replaceAll("<", "&lt;").replaceAll(">", "&gt;").replaceAll('"', "&quot;");
const queryOrPercent = withReferral.filter((service) => /[?%]/.test(service.referral.signupUrl.trim()));
check("some catalog referral URLs hold a ? or %, so the field-help check below can fail", queryOrPercent.length > 0, `${queryOrPercent.length}`);
console.log(`referral URLs with a ? or %: ${queryOrPercent.length} of ${withReferral.length}`);
for (const service of withReferral) {
  const signup = service.referral.signupUrl.trim();
  const withField = { ...service, docker: { ...service.docker, image: service.docker.image || "example@sha256:abc",
    env: [{ key: "REF_KEY", label: "Key", required: true, secret: false, description: `Sign up with <a href="${escapeText(signup)}">this link</a> to get the key.` }] } };
  const html = setupCard(withField);
  check(`field help: ${service.slug} shows no referral address`, !html.includes(escapeText(`this link (${signup})`)) && html.includes("this link"), signup);
  check(`signup: ${service.slug} keeps its referral link unchanged beside that field help`, providerLinks(withField, html).includes(signup), signup);
}

// --- what the catalog has no entry for today ---------------------------------------

const base = {
  category: "bandwidth",
  status: "active",
  description: "",
  shortDescription: "",
  docker: { image: "example@sha256:abc", env: [], ports: [], volumes: [] },
  requirements: { residentialIp: true },
  manualOnly: false,
};

// A referral link on its own domain, a dashboard and a daily reward with a claim page:
// three more doors to the same provider.
checkService({
  ...base,
  name: "Rewarded",
  slug: "fixture-rewarded",
  website: "https://www.rewarded.example.com",
  referral: { signupUrl: "https://ref.rewarded.example.com/r/CODE1", code: "CODE1", program: true, bonus: { referrer: "", referee: "" } },
  cashout: { method: "redirect", dashboardUrl: "https://dash.rewarded.example.com/", minAmount: 0, currency: "USD", notes: "" },
  dailyReward: { exists: true, what: "A daily chest", window: "day", claim: "dashboard", url: "https://dash.rewarded.example.com/chest", site: "example.com" },
});

// Account links show only once the service is in use: deployed here, or holding a
// balance. Before that, the referral link is the only door.
const fixtureRewarded = {
  ...base,
  name: "Rewarded",
  slug: "fixture-rewarded",
  website: "https://www.rewarded.example.com",
  referral: { signupUrl: "https://ref.rewarded.example.com/r/CODE1", code: "CODE1", program: true, bonus: { referrer: "", referee: "" } },
  cashout: { method: "redirect", dashboardUrl: "https://dash.rewarded.example.com/home", minAmount: 0, currency: "USD", notes: "" },
  dailyReward: { exists: true, what: "A daily chest", window: "day", claim: "dashboard", url: "https://dash.rewarded.example.com/chest", site: "example.com" },
};
const notInUse = setupCard(fixtureRewarded);
check("not in use: no dashboard link beside the referral link", !notInUse.includes('data-url="https://dash.rewarded.example.com/home"'));
check("not in use: no daily reward claim page beside the referral link", !notInUse.includes('data-url="https://dash.rewarded.example.com/chest"'));
const deployedCard = setupCard(fixtureRewarded, true);
check("deployed: the dashboard link shows", deployedCard.includes('data-url="https://dash.rewarded.example.com/home"'));
check("deployed: the daily reward claim page shows", deployedCard.includes('data-url="https://dash.rewarded.example.com/chest"'));
const withBalance = setupCard(fixtureRewarded, false, [{ platform: "fixture-rewarded", balance: 1.5, currency: "USD" }]);
check("a balance above 0 is in use: the dashboard link shows", withBalance.includes('data-url="https://dash.rewarded.example.com/home"'));
const zeroBalance = setupCard(fixtureRewarded, false, [{ platform: "fixture-rewarded", balance: 0, currency: "USD" }]);
check("a zero balance is not in use", !zeroBalance.includes('data-url="https://dash.rewarded.example.com/home"'));

// No referral: the website and the claim page stay.
const plainRewarded = {
  ...base,
  name: "Plain rewarded",
  slug: "fixture-plain-rewarded",
  website: "https://www.plainrewarded.example.com",
  referral: { signupUrl: "", code: "", program: false, bonus: { referrer: "", referee: "" } },
  cashout: { method: "redirect", dashboardUrl: "", minAmount: 0, currency: "USD", notes: "" },
  dailyReward: { exists: true, what: "A daily chest", window: "day", claim: "dashboard", url: "https://www.plainrewarded.example.com/chest", site: "example.com" },
};
checkService(plainRewarded);
check(
  "no referral: the claim page is still offered",
  setupCard(plainRewarded).includes('data-url="https://www.plainrewarded.example.com/chest"'),
);

// A code with no signup link is not a referral link: the website is the plain link.
checkService({
  ...base,
  name: "Half",
  slug: "fixture-half",
  website: "https://www.half.example.com",
  referral: { signupUrl: "", code: "HALF", program: true, bonus: { referrer: "", referee: "" } },
  cashout: { method: "redirect", dashboardUrl: "https://www.half.example.com/dash", minAmount: 0, currency: "USD", notes: "" },
});

console.log(`${checks - failures}/${checks} referral link checks passed (${catalog.length} catalog services, ${withReferral.length} with a referral link)`);
if (failures) process.exit(1);
