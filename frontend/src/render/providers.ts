// First run's sign-up step: the providers a new user can create accounts with
// before deploying, as the web app's onboarding step 3 lists them
// (GeiserX/CashPilot app/routers/auth.py onboarding_signup_providers and
// app/templates/onboarding.html).
//
// The order is measured fit and safety (the rating grade, the score, fewer
// unknowns, then the name), the same as the web app's first run. The catalog
// page keeps its own order.
//
// Every row has one link. Its Sign up button opens the catalog's signup_url
// character for character, so a referral link keeps its code (the same rule as
// details.ts signupButton). A provider with a referral link gets only that link;
// a provider without one gets its website. The line under the list says that
// Sign up links may carry a referral code.
//
// Pure: takes catalog data, returns HTML. main.ts wires the buttons.

import type { Service } from "../wails";
import { codeEntryCopy } from "./details.js"; // .js so the emitted ESM resolves in Node
import { kindLabel } from "./catalog.js";
import { escapeHtml } from "./format.js";
import { gradeBadge } from "./rating.js";
import { ht } from "./i18n.js";

const GRADE_ORDER = ["A", "B", "C", "D", "F"];

export interface SignupProvider {
  service: Service;
  /** The link the Sign up button opens: the catalog's signup_url, else the website. */
  signupUrl: string;
  /** True when the link carries a referral code (code and signup_url both set). */
  hasReferral: boolean;
  /** The new user's bonus, shown only with a referral link. */
  refereeBonus: string;
  rated: boolean;
  grade: string;
}

type SortKey = [boolean, number, number, number, string];

function sortKey(p: SignupProvider): SortKey {
  const r = p.service.ratingResult;
  const gradeIdx = p.rated && GRADE_ORDER.includes(p.grade) ? GRADE_ORDER.indexOf(p.grade) : GRADE_ORDER.length;
  return [!p.rated, gradeIdx, -(r?.score || 0), r?.unknownCount || 0, (p.service.name || p.service.slug || "").toLowerCase()];
}

function compareKeys(a: SortKey, b: SortKey): number {
  for (let i = 0; i < a.length; i++) {
    const x = a[i];
    const y = b[i];
    if (x === y) continue;
    // Python orders False before True and compares strings by code point; so does this.
    return x < y ? -1 : 1;
  }
  return 0;
}

/**
 * The providers the sign-up step lists, in order. Active or beta, allowed in a
 * container, with an account to create and a link to open. A service the user
 * added from an image is not a provider anyone reviewed, so it is left out.
 */
export function signupProviders(services: Service[] | null | undefined): SignupProvider[] {
  const out: SignupProvider[] = [];
  for (const service of services || []) {
    if (service.custom) continue;
    if (service.status !== "active" && service.status !== "beta") continue;
    if (service.requirements?.containerProhibited === true) continue;
    const ref = service.referral;
    if (ref?.account === false) continue;
    const signupUrl = ref?.signupUrl || service.website || "";
    if (!signupUrl) continue;
    const hasReferral = Boolean(ref?.code && ref?.signupUrl);
    const r = service.ratingResult;
    const rated = Boolean(r?.rated);
    out.push({
      service,
      signupUrl,
      hasReferral,
      refereeBonus: hasReferral ? (ref?.bonus?.referee || "").trim() : "",
      rated,
      grade: rated ? r?.grade || "" : "",
    });
  }
  const keyed = out.map((p) => ({ p, key: sortKey(p) }));
  keyed.sort((a, b) => compareKeys(a.key, b.key));
  return keyed.map((k) => k.p);
}

function providerRow(p: SignupProvider): string {
  const s = p.service;
  const grade = p.grade ? gradeBadge(s.ratingResult) : "";
  const kind = kindLabel(s.category) || s.category;
  const bonus = p.refereeBonus ? `<p class="onboarding-provider-bonus">${ht("details.bonus", { bonus: p.refereeBonus })}</p>` : "";
  const entry = (s.referral?.codeEntry || "").trim();
  const code = entry && p.hasReferral
    ? `<p class="referral-code">${ht("details.typeCode", { name: s.name, code: entry })} ${codeEntryCopy(s, ht("details.copy"))}</p>`
    : "";
  return `
    <div class="onboarding-provider-row" role="listitem" data-slug="${escapeHtml(s.slug)}">
      <div class="onboarding-provider-info">
        <div class="onboarding-provider-head">
          <span class="onboarding-provider-name">${escapeHtml(s.name)}</span>
          ${grade}
          ${kind ? `<span class="badge">${escapeHtml(kind)}</span>` : ""}
        </div>
        ${bonus}
        ${code}
      </div>
      <div class="onboarding-provider-actions">
        <button class="btn btn-secondary btn-sm" data-url="${escapeHtml(p.signupUrl)}">${ht("catalog.signUp")}</button>
      </div>
    </div>`;
}

/**
 * The sign-up step's panel: the list, the referral disclosure when any row has a
 * referral link, then Skip and Continue. Both buttons only move on; nothing is
 * saved and nothing is sent.
 */
export function renderProvidersStep(services: Service[] | null | undefined): string {
  const providers = signupProviders(services);
  const list = providers.length
    ? `<div class="onboarding-providers" role="list">${providers.map(providerRow).join("")}</div>`
    : "";
  const disclosure = providers.some((p) => p.hasReferral)
    ? `<p class="muted compact-copy onboarding-providers-note">${ht("firstrun.providers.disclosure")}</p>`
    : "";
  return `
    <h1 class="gate-title">${ht("firstrun.providers.title")}</h1>
    <p class="gate-lede">${ht("firstrun.providers.lede")}</p>
    ${list}
    ${disclosure}
    <div class="gate-actions">
      <button type="button" class="btn btn-primary btn-lg" id="providers-continue">${ht("mode.continue")}</button>
      <button type="button" class="btn btn-ghost btn-lg" id="providers-skip">${ht("firstrun.providers.skip")}</button>
    </div>
  `;
}
