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
//   - Show a link's address only when an allowlist says so (shownAddress). The
//     address is often the point (Repocket's hint names the dashboard page the API
//     key is on), so it shows as "text (https://...)". Only an https address on the
//     exact host of one of the provider's declared URLs, with no user name in it;
//     and for a provider with a referral link, only a page in its declared dashboard
//     area, because a plain link beside the referral link lets a new user sign up
//     without the code (render/details.ts hasReferralLink).
//
// Why not the browser's DOMParser: render/ must run in Node for the checks
// (CLAUDE.md), and a DOM shim there would test a different parser from the one the
// app runs. This reader runs the same in both.
//
// Pure: no DOM, no globals.

import type { Service } from "../wails";
import { hasReferralLink, httpsHost } from "./domain.js";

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
  const name = asciiLower(input.slice(start, i));
  const attributes = new Map<string, string>();
  for (;;) {
    while (i < n && (isSpace(input[i]) || input[i] === "/")) i++;
    if (i >= n) return null;
    if (input[i] === ">") return { name, attributes, end: i + 1 };
    // An attribute name: its first character may be "=", the rest stop at "=".
    const nameStart = i++;
    while (i < n && !isSpace(input[i]) && input[i] !== "/" && input[i] !== ">" && input[i] !== "=") i++;
    const key = asciiLower(input.slice(nameStart, i));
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

/** The URL a link or catalog field names, or null when it is not a plain https address on a named host. */
function httpsUrl(raw: string | undefined | null): URL | null {
  let url: URL;
  try {
    url = new URL(String(raw || "").trim());
  } catch {
    return null;
  }
  // No user name or password: "https://app.repocket.com@evil.example/" reads like Repocket's.
  if (url.protocol !== "https:" || url.username || url.password) return null;
  // httpsHost refuses IP addresses in every form the URL parser writes.
  return httpsHost(url.href) ? url : null;
}

/** A host as compared: lower case, no final dot. */
function hostOf(url: URL): string {
  return asciiLower(url.hostname).replace(/\.+$/, "");
}

/** A path without its final slashes: "/dashboard/" and "/dashboard" are one page. */
function trimPath(path: string): string {
  return path.replace(/\/+$/, "");
}

/**
 * Where a provider with a referral link may send the user: the directory of its
 * declared dashboard page. "https://app.repocket.com/dashboard/wallet" allows
 * everything under "https://app.repocket.com/dashboard/", where the API key page
 * is. A dashboard at the root of its host allows only that page.
 */
function dashboardScope(owner: TextOwner): { host: string; path: string; exact: boolean } | null {
  const dashboard = httpsUrl(owner.cashout?.dashboardUrl);
  if (!dashboard) return null;
  const path = trimPath(dashboard.pathname);
  // A dashboard at a host root would allow that root, which is a landing page.
  if (!path) return null;
  const directory = path.slice(0, path.lastIndexOf("/"));
  return directory ? { host: hostOf(dashboard), path: directory, exact: false } : { host: hostOf(dashboard), path, exact: true };
}

/**
 * The address a link's href may show, or "" when it must not. An allowlist, so
 * nothing the catalog writes can widen it:
 *
 *   - https only, no user name or password, a named host (no IP address);
 *   - the exact host of one of the provider's own declared URLs: its website,
 *     signup link or dashboard;
 *   - the provider's referral signup URL, when the href is exactly that URL, shown
 *     exactly as the catalog has it, code and all;
 *   - otherwise, for a provider with a referral link, only its dashboard area
 *     (dashboardScope), outside the referral link's own route, with no query or
 *     fragment. A plain link beside the referral link would let a new user sign up
 *     without the code, and a page in the dashboard is an instruction for someone
 *     who already has an account. A provider with a referral link and no dashboard
 *     field (or one at a host root) shows no other address.
 */
export function shownAddress(href: string, owner: TextOwner | null | undefined): string {
  if (!owner) return "";
  const url = httpsUrl(href);
  if (!url) return "";
  // The referral link itself: shown exactly as the catalog has it, code and all.
  const referral = referralUrl(owner);
  if (referral && href.trim() === referral) return referral;
  const host = hostOf(url);
  const own = [owner.website, owner.referral?.signupUrl, owner.cashout?.dashboardUrl]
    .map(httpsUrl).filter((item): item is URL => item !== null).map(hostOf);
  if (!own.includes(host)) return "";
  if (hasReferralLink(owner)) {
    const scope = dashboardScope(owner);
    if (!scope || host !== scope.host || url.search || url.hash) return "";
    const path = trimPath(url.pathname);
    if (path !== scope.path && (scope.exact || !path.startsWith(`${scope.path}/`))) return "";
    // Nothing beside the referral link's own route: "/ref/OTHER" or "/ref/" next to
    // "/ref/CODE" would be the same signup without the code.
    const signup = httpsUrl(referral);
    if (signup && hostOf(signup) === host) {
      const signupPath = trimPath(signup.pathname);
      const route = signupPath.slice(0, signupPath.lastIndexOf("/"));
      if (path === signupPath || (route && (path === route || path.startsWith(`${route}/`)))) return "";
    }
  }
  return url.href;
}

/**
 * The provider's referral signup URL exactly as the catalog writes it, or "" when
 * it has no referral link or the URL is not a plain https address.
 */
function referralUrl(owner: TextOwner): string {
  if (!hasReferralLink(owner)) return "";
  const signup = (owner.referral?.signupUrl || "").trim();
  return httpsUrl(signup) ? signup : "";
}

/**
 * An address as the user reads it: host without "www.", path without a final
 * slash, and the query. "" when it is not an address. A text without a scheme is
 * read as https, so "idlepay.io?ref=1" and "https://idlepay.io/?ref=1" are the
 * same address.
 */
function bareAddress(value: string): string {
  const text = value.trim();
  if (!text || /\s/.test(text)) return "";
  try {
    const url = new URL(text.includes("://") ? text : `https://${text}`);
    return `${asciiLower(url.hostname).replace(/^www\./, "")}${trimPath(url.pathname)}${url.search}`;
  } catch {
    return "";
  }
}

// Punctuation a sentence puts around an address: "(see app.repocket.com/x)."
const EDGE_PUNCTUATION = "()[]{}<>\"'.,;:!?";

function trimPunctuation(word: string): string {
  let start = 0;
  let end = word.length;
  while (start < end && EDGE_PUNCTUATION.includes(word[start])) start++;
  while (end > start && EDGE_PUNCTUATION.includes(word[end - 1])) end--;
  return word.slice(start, end);
}

/** Whether one of the words of a link's text already is this address. */
function namesAddress(words: string, address: string): boolean {
  const target = bareAddress(address);
  return words.split(/\s+/).some((word) => {
    const bare = bareAddress(trimPunctuation(word));
    return bare !== "" && bare === target;
  });
}

/**
 * A link text with every scheme-bearing URL in it reduced to its host. Used when
 * the link's address is not shown: the text must not show the refused address
 * either. "https://repocket.com/" reads "repocket.com", which keeps the sentence.
 */
function withoutAddresses(words: string): string {
  return words.split(/(\s+)/).map((word) => {
    if (!word.includes("://")) return word;
    const core = trimPunctuation(word);
    const at = word.indexOf(core);
    let host = "";
    try {
      host = new URL(core).hostname;
    } catch {
      host = "";
    }
    return word.slice(0, at) + host + word.slice(at + core.length);
  }).join("");
}

/** One link as words: its text, and the address in brackets when it may show and adds something. */
function linkWords(text: string, href: string | undefined, owner: TextOwner | null | undefined): string {
  const words = text.trim();
  // A link with no words draws nothing in a browser, so it adds nothing here either.
  if (!words) return "";
  const address = href === undefined ? "" : shownAddress(href, owner);
  if (address && namesAddress(words, address)) return words;
  const label = withoutAddresses(words).trim();
  if (!address) return label;
  return label ? `${label} (${address})` : address;
}

/**
 * The index just after the comment that runs from `from`: it ends at "-->" or
 * "--!>", whichever comes first. -1 when the input ends inside it. One scan that
 * only moves forward: every "--" is looked at once.
 */
function commentEnd(input: string, from: number): number {
  let at = input.indexOf("--", from);
  while (at >= 0) {
    if (input[at + 2] === ">") return at + 3;
    if (input[at + 2] === "!" && input[at + 3] === ">") return at + 4;
    at = input.indexOf("--", at + 1);
  }
  return -1;
}

/** ASCII lower case, one character for one, so offsets in the copy match the input. */
function asciiLower(value: string): string {
  return value.replace(/[A-Z]+/g, (run) => run.toLowerCase());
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
  const lower = asciiLower(input);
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
        const end = commentEnd(input, body);
        if (end < 0) break;
        i = end;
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
  // A "<" kept as text can meet a letter from the next text once a tag between them
  // is gone ("<" + "<a>x" reads "<x"). Part them, so the result never reads as a tag
  // even to a caller that forgets to escape it.
  return out.replace(/<(?=[a-zA-Z!/?])/g, "< ");
}

/**
 * Whether a text names an address ("https://..." or "app.repocket.com"). Such a
 * text is guidance the user may need while typing, so it never goes into a
 * placeholder, which disappears at the first keystroke.
 */
export function mentionsAddress(text: string): boolean {
  return text.includes("://") || /[a-z0-9]\.[a-z]{2}/i.test(text);
}
