// The credential inputs one service's wizard card renders, extracted from main.ts
// so it can be TESTED.
//
// A service's form is its container contract (catalog docker.env) PLUS whatever its
// earnings collector needs on top, and the two are frequently different credentials:
// Repocket's container authenticates with an API key from the dashboard while its
// collector signs in with the account password, and a cookie-driven collector
// (EarnApp, Salad, PacketStream) needs a browser cookie the container never sees.
//
// The collector half now arrives from the backend (AppState.collectorFields, built
// from internal/collectors) rather than a table kept in the frontend. That table went
// stale in exactly the way this file exists to stop: the web catalog renamed
// Repocket's env keys to RP_EMAIL/RP_API_KEY, no frontend entry was added, and the
// form stopped asking for the only credentials its collector can use.
//
// Pure: takes the service and the backend's map, returns the fields to render.

import type { CollectorField, Service } from "../wails";
import { t } from "./i18n.js"; // .js so the emitted ESM resolves in Node

/**
 * earnings marks a field only the earnings collector reads. The deploy never
 * needs it, so the card never marks it * and Deploy never waits for it.
 */
export type ServiceField = CollectorField & { default?: string; earnings?: boolean };

/** Whether Deploy needs this field filled: required by the container, no default. */
export function deployNeeds(field: ServiceField): boolean {
  return Boolean(field.required) && !field.earnings && !field.default;
}

/**
 * The mark after a field's label: * for what the deploy needs, "(for earnings)"
 * for a login only the earnings collector needs. A * the deploy does not wait for
 * would promise a check that never comes.
 */
export function fieldMark(field: ServiceField): string {
  if (deployNeeds(field)) return " *";
  return field.required && field.earnings ? ` ${t("fields.forEarnings")}` : "";
}

// A tag, with quoted attribute values allowed to hold ">": `<a title="a>b">`.
const TAG = /<\/?[a-zA-Z][^>"']*(?:(?:"[^"]*"|'[^']*')[^>"']*)*>/g;
// A link and its text. The text may hold other tags; they are stripped below.
const LINK = /<a\b((?:[^>"']|"[^"]*"|'[^']*')*)>([\s\S]*?)<\/a\s*>/gi;
const HREF = /\bhref\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'>]+))/i;

/**
 * The address a link points to, as plain text, or "" when it is not a plain
 * https address. Only https: a javascript:, data: or any other scheme is never
 * shown, so nothing in a description can pass for a link the user should follow.
 */
function linkAddress(attributes: string): string {
  const match = HREF.exec(attributes);
  const href = (match?.[1] ?? match?.[2] ?? match?.[3] ?? "").replaceAll("&amp;", "&").trim();
  if (!href) return "";
  try {
    const url = new URL(href);
    return url.protocol === "https:" && url.hostname ? url.href : "";
  } catch {
    return "";
  }
}

/** A link's text and address compared without the scheme, "www." or a final slash. */
function sameAddress(text: string, address: string): boolean {
  const bare = (value: string) => value.trim().toLowerCase().replace(/^https?:\/\//, "").replace(/^www\./, "").replace(/\/+$/, "");
  return bare(text) === bare(address);
}

/**
 * Turn a catalog description into plain text. The result is never markup: every
 * caller escapes it before it reaches the page.
 *
 * A link keeps its address as visible text, "text (https://...)", because the
 * address is often the point: Repocket's hint names the dashboard the API key is
 * on. When the text already is the address, it shows once. A link whose href is not
 * https keeps only its text.
 */
export function stripHtml(value: string): string {
  const linked = value.replace(LINK, (_, attributes: string, inner: string) => {
    const text = inner.replace(TAG, "").replace(/<[^>]+>/g, "").trim();
    const address = linkAddress(attributes);
    if (!address) return text;
    if (!text || sameAddress(text, address)) return text || address;
    return `${text} (${address})`;
  });
  return linked.replace(TAG, "").replace(/<[^>]+>/g, "");
}

// Up to this many characters a description is a short hint and fits in the
// input's placeholder. A longer one is guidance the user needs while typing, and a
// placeholder disappears at the first keystroke.
const SHORT_HINT = 40;

/**
 * Where a field's description goes: `placeholder` for a short hint, `help` for
 * guidance shown as text under the input that stays while the user types. A
 * description that only repeats the key or the label is neither.
 */
export function fieldGuidance(field: Pick<ServiceField, "key" | "label" | "description">): { placeholder: string; help: string } {
  const description = (field.description || "").trim();
  if (!description || description === field.key || description === field.label) return { placeholder: "", help: "" };
  return description.length <= SHORT_HINT ? { placeholder: description, help: "" } : { placeholder: "", help: description };
}

/**
 * serviceFormFields returns the inputs to render for a service, in order: every
 * docker.env variable the container declares, then every collector-only field the
 * backend declares for that slug which docker.env does not already cover. A
 * collector-only field carries earnings: the deploy does not read it.
 *
 * docker.env wins on a shared key because it carries the deploy-time extras (a
 * default value, the container's own label) and saving one value under one key is
 * what both the deploy and the collect path then read.
 */
export function serviceFormFields(
  service: Service,
  collectorFields: Record<string, CollectorField[]> | null | undefined,
): ServiceField[] {
  // A wallet seed lives in a file in the node's own volume (render/wallet.ts): it is
  // never a field, so it is never typed, saved or sent back.
  const collector = (collectorFields || {})[service.slug] || [];
  const extraSecrets = new Set([
    ...collector.filter((item) => item.secret).map((item) => item.key),
    ...(service.native?.env || []).filter((item) => item.secret).map((item) => item.key),
  ]);
  const env = (service.docker?.env || []).filter((item) => !item.seedFile).map((item) => ({
    key: item.key,
    label: item.label || item.key,
    description: stripHtml(item.description || item.key),
    secret: item.secret || extraSecrets.has(item.key),
    required: item.required,
    default: item.default,
    pattern: item.pattern,
  }));
  const envKeys = new Set(env.map((item) => item.key));
  return [...env, ...collector.filter((item) => !envKeys.has(item.key)).map((item) => ({
    ...item, secret: extraSecrets.has(item.key), earnings: true,
  }))];
}
