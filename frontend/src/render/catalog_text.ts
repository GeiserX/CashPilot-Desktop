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
//   - Show a link's address only when an allowlist says so (shownAddress), as
//     "text (https://...)". A provider with a referral link shows only that link,
//     exactly as the catalog has it, because a plain link beside it lets a new
//     user sign up without the code (render/details.ts hasReferralLink). Any other
//     provider shows https addresses on the exact hosts it declares. A refused
//     address never shows, not even inside the link's own text.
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

/**
 * The URL a link or catalog field names, or null when it is not a plain https
 * address on a named host. Refused: a user name or password
 * ("https://app.repocket.com@evil.example/" reads like Repocket's), an IP address,
 * a port, a host with a final dot, and any "%" in the path, so what shows is what
 * the browser would open.
 */
function httpsUrl(raw: string | undefined | null): URL | null {
  const text = String(raw || "").trim();
  let url: URL;
  try {
    url = new URL(text);
  } catch {
    return null;
  }
  if (url.protocol !== "https:" || url.username || url.password || url.port) return null;
  // The path as written, before the parser decodes "%2e%2e" into "..": no "%" in it.
  const afterHost = text.indexOf("/", text.indexOf("://") + 3);
  const written = afterHost < 0 ? "" : text.slice(afterHost).split(/[?#]/, 1)[0];
  if (url.hostname.endsWith(".") || url.pathname.includes("%") || written.includes("%")) return null;
  // httpsHost refuses IP addresses in every form the URL parser writes.
  return httpsHost(url.href) ? url : null;
}

/** The exact hosts of a provider's declared URLs: website, signup link, dashboard. */
function ownHosts(owner: TextOwner): string[] {
  return [owner.website, owner.referral?.signupUrl, owner.cashout?.dashboardUrl]
    .map(httpsUrl).filter((item): item is URL => item !== null).map((url) => asciiLower(url.hostname));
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
 * The address a link's href may show, or "" when it must not. An allowlist, so
 * nothing the catalog writes can widen it:
 *
 *   - a provider with a referral link shows exactly one address: its referral
 *     signup URL, when the href is that URL byte for byte, shown as the catalog
 *     has it, code and all. Nothing else, so no plain link to the provider ever
 *     sits beside the referral link, where a new user could sign up without the
 *     code;
 *   - a provider without one shows an https address on the exact host of one of
 *     its declared URLs (website, signup link, dashboard), as httpsUrl allows.
 */
export function shownAddress(href: string, owner: TextOwner | null | undefined): string {
  if (!owner) return "";
  if (hasReferralLink(owner)) {
    const referral = referralUrl(owner);
    return referral && href.trim() === referral ? referral : "";
  }
  const url = httpsUrl(href);
  return url && ownHosts(owner).includes(asciiLower(url.hostname)) ? url.href : "";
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
    return `${asciiLower(url.hostname).replace(/^www\./, "")}${url.pathname.replace(/\/+$/, "")}${url.search}`;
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

/**
 * The host a word names when it reads as an address: any word with a scheme
 * ("https://x", "javascript:..." has none and is not one), or a bare host with an
 * optional path ("repocket.com", "repocket.com/signup", "evil.example/x?ref=1").
 * A bare host needs a dot and a last label of two letters or more, so "1.5" and
 * "e.g" are words. "" when the word is not an address. For a scheme without a
 * readable host the result is "?", which no allowlist holds.
 */
function addressHost(word: string): string {
  if (word.includes("://")) {
    try {
      return asciiLower(new URL(word).hostname) || "?";
    } catch {
      return "?";
    }
  }
  // The host is the leading run of letters, digits, dots and hyphens, so text glued
  // after it ("repocket.com에서", "repocket.com/signup") does not hide it.
  let host = asciiLower(word.match(/^[A-Za-z0-9.-]+/)?.[0] || "");
  let end = host.length;
  while (end > 0 && host[end - 1] === ".") end--;
  host = host.slice(0, end);
  const labels = host.split(".");
  if (labels.length < 2 || labels.some((label) => !/^[a-z0-9-]+$/.test(label))) return "";
  return /^[a-z]{2,}$/.test(labels[labels.length - 1]) ? host : "";
}

/**
 * One link as words: its text, and the address in brackets when shownAddress
 * allows it and the text does not already name it.
 *
 * The text never carries an address the rule refuses. A word in it that reads as
 * an address stays only when it is the shown address. Otherwise, beside a referral
 * link it is dropped (not even the provider's bare home domain), and elsewhere it
 * shrinks to its host when that host is one the provider declares, or is dropped.
 */
function linkWords(text: string, href: string | undefined, owner: TextOwner | null | undefined): string {
  // A link with no words draws nothing in a browser, so it adds nothing here either.
  if (!text.trim()) return "";
  const address = href === undefined ? "" : shownAddress(href, owner);
  const target = address ? bareAddress(address) : "";
  const referral = owner ? hasReferralLink(owner) : false;
  const hosts = owner && !referral ? ownHosts(owner) : [];
  let named = false;
  const kept: string[] = [];
  for (const word of text.split(/\s+/)) {
    if (!word) continue;
    const core = trimPunctuation(word);
    const host = core ? addressHost(core) : "";
    if (!host) {
      kept.push(word);
      continue;
    }
    if (target && bareAddress(core) === target) {
      named = true;
      kept.push(word);
      continue;
    }
    if (referral || !hosts.includes(host)) continue;
    const at = word.indexOf(core);
    kept.push(word.slice(0, at) + host + word.slice(at + core.length));
  }
  // Keep the spaces around the link, or its words run into the text beside it.
  let lead = 0;
  while (lead < text.length && isSpace(text[lead])) lead++;
  let trail = text.length;
  while (trail > lead && isSpace(text[trail - 1])) trail--;
  const label = kept.join(" ");
  const words = !address || named ? label : label ? `${label} (${address})` : address;
  return text.slice(0, lead) + words + text.slice(trail);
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

/**
 * Where the raw text of a <name> element that starts at `from` ends: the "<" of
 * its end tag, which is "</name" followed by a space, "/" or ">" ("</scripts>"
 * does not close <script>). -1 when it never ends. Only moves forward.
 */
function rawTextEnd(input: string, lower: string, name: string, from: number): number {
  const opener = `</${name}`;
  let at = lower.indexOf(opener, from);
  while (at >= 0) {
    const after = input[at + opener.length] ?? "";
    if (after === ">" || after === "/" || isSpace(after)) return at;
    at = lower.indexOf(opener, at + 1);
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
        const close = tag.name === "plaintext" ? -1 : rawTextEnd(input, lower, tag.name, i);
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
