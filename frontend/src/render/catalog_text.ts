// Catalog text (descriptions, credential hints, disclosures) ships with HTML links.
// Desktop never draws that HTML: it reads it into plain text here, and every caller
// escapes the text before it reaches the page.
//
// Two things the reader must get right:
//
//   - Read the HTML the way a browser does. A regex that "strips tags" gets the
//     edge cases wrong (a ">" inside a quoted attribute, an unclosed tag, a comment,
//     "data-href=" mistaken for "href=") and can take seconds on hostile input. This
//     is one linear, single pass over the string that follows the HTML tokenizer's
//     states (WHATWG HTML 13.2.5) for tags, attributes, comments and raw text, so
//     every character is looked at a bounded number of times.
//
//   - Show a link's address only when it is safe and allowed. The address is often
//     the point (Repocket's hint names the dashboard the API key is on), so it shows
//     as "text (https://...)". But only an https address on the provider's own domain,
//     with no user name in it; and for a provider with a referral link, never its
//     root, signup or referral page, because a plain link beside the referral link
//     lets a new user sign up without the code (render/details.ts hasReferralLink).
//
// Why not the browser's DOMParser: render/ must run in Node for the checks
// (CLAUDE.md), and a DOM shim there would test a different parser from the one the
// app runs. This reader runs the same in both.
//
// Pure: no DOM, no globals.

import type { Service } from "../wails";
import { hasReferralLink, httpsHost, registrableDomain } from "./domain.js";

/** The service a text belongs to: what decides which addresses may be shown. */
export type TextOwner = Pick<Service, "website" | "referral" | "cashout">;

// Elements whose content is raw text, never shown: a <script> body is not words.
const RAW_TEXT = new Set(["script", "style", "textarea", "title", "xmp", "iframe", "noembed", "noframes", "noscript", "plaintext"]);

function isAlpha(c: string): boolean {
  return (c >= "a" && c <= "z") || (c >= "A" && c <= "Z");
}

function isSpace(c: string): boolean {
  return c === " " || c === "\t" || c === "\n" || c === "\f" || c === "\r";
}

interface Tag { name: string; attributes: Map<string, string>; end: number }

/**
 * Read one tag whose name starts at `start` (just after "<" or "</"). Returns null
 * when the input ends inside the tag: a browser drops such a tag and everything
 * after it. Attribute names are lower-cased and the first one wins, as in a browser.
 */
function readTag(input: string, start: number): Tag | null {
  const n = input.length;
  let i = start;
  while (i < n && !isSpace(input[i]) && input[i] !== "/" && input[i] !== ">") i++;
  const name = input.slice(start, i).toLowerCase();
  const attributes = new Map<string, string>();
  for (;;) {
    while (i < n && (isSpace(input[i]) || input[i] === "/")) i++;
    if (i >= n) return null;
    if (input[i] === ">") return { name, attributes, end: i + 1 };
    // An attribute name: its first character may be "=", the rest stop at "=".
    const nameStart = i++;
    while (i < n && !isSpace(input[i]) && input[i] !== "/" && input[i] !== ">" && input[i] !== "=") i++;
    const key = input.slice(nameStart, i).toLowerCase();
    while (i < n && isSpace(input[i])) i++;
    let value = "";
    if (i < n && input[i] === "=") {
      i++;
      while (i < n && isSpace(input[i])) i++;
      if (i >= n) return null;
      const quote = input[i];
      if (quote === '"' || quote === "'") {
        const close = input.indexOf(quote, i + 1);
        if (close < 0) return null;
        value = input.slice(i + 1, close);
        i = close + 1;
      } else {
        const valueStart = i;
        while (i < n && !isSpace(input[i]) && input[i] !== ">") i++;
        value = input.slice(valueStart, i);
      }
    }
    if (!attributes.has(key)) attributes.set(key, decodeCharacterReferences(value));
  }
}

const NAMED: Record<string, string> = { amp: "&", lt: "<", gt: ">", quot: '"', apos: "'", nbsp: " " };

/** Decode the character references an attribute value may hold: &amp; &#38; &#x26; and a few names. */
function decodeCharacterReferences(value: string): string {
  if (!value.includes("&")) return value;
  return value.replace(/&(?:#(\d{1,8})|#[xX]([0-9a-fA-F]{1,7})|(amp|lt|gt|quot|apos|nbsp));?/g, (whole, dec, hex, name) => {
    if (name) return NAMED[name];
    const code = dec !== undefined ? Number.parseInt(dec, 10) : Number.parseInt(hex, 16);
    if (code === 0 || code > 0x10ffff || (code >= 0xd800 && code <= 0xdfff)) return "�";
    return String.fromCodePoint(code);
  });
}

/**
 * The address a link's href may show, or "" when it must not. Only https, only a
 * named host (no IP address) on one of the provider's own domains (its website,
 * signup or dashboard), and never with a user name or password, which can make
 * "https://app.repocket.com@evil.example/" read like Repocket's.
 *
 * A provider with a referral link also never shows its root, signup or referral
 * page: the address must have a path, and the path or query must not be a signup.
 * A deep dashboard page where the user finds a key after signing up
 * (https://app.repocket.com/dashboard/bandwidth) is an instruction and stays.
 */
export function shownAddress(href: string, owner: TextOwner | null | undefined): string {
  if (!owner) return "";
  let url: URL;
  try {
    url = new URL(href.trim());
  } catch {
    return "";
  }
  if (url.protocol !== "https:" || url.username || url.password || !httpsHost(url.href)) return "";
  const domain = registrableDomain(url.href);
  const own = [owner.website, owner.referral?.signupUrl, owner.cashout?.dashboardUrl].map(registrableDomain).filter(Boolean);
  if (!domain || !own.includes(domain)) return "";
  if (hasReferralLink(owner) && (bareAddress(url.href) === bareAddress(owner.referral?.signupUrl || "")
    || bareAddress(url.href) === bareAddress(owner.website || "")
    || url.pathname.replace(/\/+$/, "") === ""
    || /(^|[^a-z])(sign-?up|sign-?in|register|registration|join|invite|ref|referral|refer|affiliate|promo)([^a-z]|$)/i.test(url.pathname + url.search))) {
    return "";
  }
  return url.href;
}

/**
 * An address as the user reads it: host without "www.", path without a final
 * slash, and the query. "" when it is not an address. A link text without a
 * scheme is read as https, so "idlepay.io?ref=1" and "https://idlepay.io/?ref=1"
 * are the same address.
 */
function bareAddress(value: string): string {
  const text = value.trim();
  if (!text || /\s/.test(text)) return "";
  try {
    const url = new URL(/^[a-z][a-z0-9+.-]*:\/\//i.test(text) ? text : `https://${text}`);
    return `${url.hostname.toLowerCase().replace(/^www\./, "")}${url.pathname.replace(/\/+$/, "")}${url.search}`;
  } catch {
    return "";
  }
}

/** One link as words: its text, and the address in brackets when it may show and adds something. */
function linkWords(text: string, href: string | undefined, owner: TextOwner | null | undefined): string {
  const words = text.trim();
  // A link with no words draws nothing in a browser, so it adds nothing here either.
  if (!words) return "";
  const address = href === undefined ? "" : shownAddress(href, owner);
  if (!address) return words;
  if (bareAddress(words) !== "" && bareAddress(words) === bareAddress(address)) return words;
  return `${words} (${address})`;
}

/**
 * Catalog text as plain text: tags, comments and the bodies of raw-text elements
 * such as <script> removed, and each link's address added when shownAddress allows
 * it. Without an owner no address is shown. The text outside tags is kept as
 * written, character references included, and is escaped by the caller.
 *
 * The result never holds a "<" followed by a letter, "/", "!" or "?": such a "<"
 * always opens a tag or a comment, which is dropped.
 */
export function catalogText(input: string, owner?: TextOwner | null): string {
  const n = input.length;
  const lower = input.toLowerCase();
  let out = "";
  let link: { text: string; href: string | undefined } | null = null;
  const emit = (value: string) => {
    if (link) link.text += value;
    else out += value;
  };
  const closeLink = () => {
    if (!link) return;
    const open = link;
    link = null;
    out += linkWords(open.text, open.href, owner);
  };
  // The end of a comment or bogus comment that starts at `from`, or -1 at EOF.
  const bogusEnd = (from: number) => {
    const gt = input.indexOf(">", from);
    return gt < 0 ? -1 : gt + 1;
  };
  let i = 0;
  while (i < n) {
    const lt = input.indexOf("<", i);
    if (lt < 0) {
      emit(input.slice(i));
      break;
    }
    emit(input.slice(i, lt));
    i = lt;
    const next = input[i + 1] ?? "";
    if (isAlpha(next)) {
      const tag = readTag(input, i + 1);
      if (!tag) break;
      i = tag.end;
      if (tag.name === "a") {
        closeLink(); // A new <a> closes an open one, as in a browser.
        link = { text: "", href: tag.attributes.get("href") };
      }
      if (RAW_TEXT.has(tag.name)) {
        const close = tag.name === "plaintext" ? -1 : lower.indexOf(`</${tag.name}`, i);
        if (close < 0) break;
        i = close;
      }
      continue;
    }
    if (next === "/") {
      const after = input[i + 2] ?? "";
      if (isAlpha(after)) {
        const tag = readTag(input, i + 2);
        if (!tag) break;
        i = tag.end;
        if (tag.name === "a") closeLink();
        continue;
      }
      if (after === ">") {
        i += 3;
        continue;
      }
      const end = bogusEnd(i + 2);
      if (end < 0) break;
      i = end;
      continue;
    }
    if (next === "!") {
      if (input.startsWith("<!--", i)) {
        const body = i + 4;
        if (input.startsWith(">", body)) { i = body + 1; continue; }
        if (input.startsWith("->", body)) { i = body + 2; continue; }
        const plain = input.indexOf("-->", body);
        const bang = input.indexOf("--!>", body);
        const ends = [plain < 0 ? -1 : plain + 3, bang < 0 ? -1 : bang + 4].filter((value) => value >= 0);
        if (!ends.length) break;
        i = Math.min(...ends);
        continue;
      }
      const end = bogusEnd(i + 2);
      if (end < 0) break;
      i = end;
      continue;
    }
    if (next === "?") {
      const end = bogusEnd(i + 2);
      if (end < 0) break;
      i = end;
      continue;
    }
    emit("<");
    i++;
  }
  closeLink();
  return out;
}

/**
 * Whether a text names an address ("https://..." or "app.repocket.com"). Such a
 * text is guidance the user may need while typing, so it never goes into a
 * placeholder, which disappears at the first keystroke.
 */
export function mentionsAddress(text: string): boolean {
  return text.includes("://") || /[a-z0-9]\.[a-z]{2}/i.test(text);
}
