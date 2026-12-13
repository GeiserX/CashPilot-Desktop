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
//     provider shows plain https addresses on the exact hosts it declares. Link
//     text is an allowlist too (LINK_TEXT): words only, so it can never carry an
//     address. Both are matched on the raw string, never after a URL parser has
//     normalised it.
//
// Why not the browser's DOMParser: render/ must run in Node for the checks
// (CLAUDE.md), and a DOM shim there would test a different parser from the one the
// app runs. This reader runs the same in both.
//
// Pure: no DOM, no globals.

import type { Service } from "../wails";
import { hasReferralLink } from "./domain.js";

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

/**
 * Decode the character references an attribute value may hold: &#38; and &#x26;
 * with or without ";", and a few names, which need their ";" ("&lt=2" and
 * "&amp_id=" stay as written).
 */
function decodeCharacterReferences(value: string): string {
  if (!value.includes("&")) return value;
  return value.replace(/&(?:#(\d{1,8});?|#[xX]([0-9a-fA-F]{1,7});?|(amp|lt|gt|quot|apos|nbsp);)/g, (whole, dec, hex, name) => {
    if (name) return NAMED[name];
    const code = dec !== undefined ? Number.parseInt(dec, 10) : Number.parseInt(hex, 16);
    if (code === 0 || code > 0x10ffff || (code >= 0xd800 && code <= 0xdfff)) return "�";
    return String.fromCodePoint(code);
  });
}

// A usable href for a provider without a referral link, matched on the raw string
// after character references are decoded, never through a URL parser that would
// normalise it first: lower-case "https://", a host of [a-z0-9-] labels joined by
// single dots and ending in a label of letters (so no IP address and no final dot),
// and an optional path of [A-Za-z0-9/_.~-]. No "%", "\", "@", ":", "?", "#", space
// or control character anywhere after the scheme. A "." or ".." segment is refused
// separately. Anything else is refused.
const HOST = String.raw`((?:[a-z0-9-]+\.)+[a-z]{2,})`;
const PLAIN_HREF = new RegExp(String.raw`^https://${HOST}(/[A-Za-z0-9/_.~-]*)?$`);
// The host of a declared catalog URL, which may go on with a query.
const DECLARED_URL = new RegExp(String.raw`^https://${HOST}(?:[/?#]|$)`);

/** The host of a raw href PLAIN_HREF allows, or "". */
function plainHost(href: string): string {
  const match = PLAIN_HREF.exec(href);
  if (!match) return "";
  const segments = (match[2] || "").split("/");
  return segments.some((segment) => segment === "." || segment === "..") ? "" : match[1];
}

/** The exact hosts of a provider's declared URLs (website, signup link, dashboard), read from the raw string. */
function ownHosts(owner: TextOwner): string[] {
  return [owner.website, owner.referral?.signupUrl, owner.cashout?.dashboardUrl]
    .map((raw) => DECLARED_URL.exec(String(raw || ""))?.[1] || "")
    .filter(Boolean);
}

/**
 * The address a link's href may show, or "" when it must not. An allowlist, so
 * nothing the catalog writes can widen it:
 *
 *   - a provider with a referral link shows exactly one address: its referral
 *     signup URL, when the href equals it byte for byte. That equality is the whole
 *     check: a signup URL carries its code in a query ("?ref=", "?bonus=") and may
 *     hold "%" or ":", which the plain pattern refuses, and a referral link that
 *     disappears costs the referral. Nothing else ever shows beside it, so no plain
 *     link to the provider sits where a new user could sign up without the code;
 *   - a provider without one shows an href PLAIN_HREF allows, on the exact host of
 *     one of its declared URLs.
 */
export function shownAddress(href: string, owner: TextOwner | null | undefined): string {
  if (!owner) return "";
  if (hasReferralLink(owner)) {
    const referral = (owner.referral?.signupUrl || "").trim();
    return referral && href === referral ? referral : "";
  }
  const host = plainHost(href);
  return host && ownHosts(owner).includes(host) ? href : "";
}

// Link text the author may keep: letters, each with the marks that sit
// on it, ASCII digits, spaces, apostrophes and hyphens. No dot of any kind, no ":",
// "/", "@" or "\", so no text can pass for an address (a look-alike host, a
// homograph, punycode, an IP, "user@"). Left out on purpose: modifier letters (Lm,
// such as the colon-like U+02D0), digits other than 0-9 (such as "⒈" with its own
// full stop, or "⅟" with its own slash), a mark with no letter under it, and the
// marks that draw a slash or a line across a letter or draw nothing at all.
const LINK_TEXT =
  /^(?:[\p{Lu}\p{Ll}\p{Lt}\p{Lo}](?:(?![\u0334-\u0338\u034F\u20D2-\u20D6\u20D8-\u20DA\u20E5-\u20E6\u20EA-\u20EB\uFE00-\uFE0F\u{E0100}-\u{E01EF}])[\p{Mn}\p{Mc}])*|[0-9 '’-])+$/u;

/**
 * One link as words. Text LINK_TEXT allows stays, followed by "(address)" when
 * shownAddress allows one. Any other text is replaced by the shown address, or
 * dropped when none shows, except that text which is exactly the shown address
 * without "https://" stays as written. "" means the link draws nothing.
 */
function linkWords(text: string, href: string | undefined, owner: TextOwner | null | undefined): string {
  const words = text.trim().replace(/\s+/g, " ");
  const address = href === undefined ? "" : shownAddress(href, owner);
  // A referral link with no words (an image, only spaces) still shows its address,
  // in brackets so text written right beside it can never run into the code: it
  // must never vanish because its label did. Any other empty link draws nothing.
  if (!words) return owner && hasReferralLink(owner) && address ? `(${address})` : "";
  let body: string;
  if (address.startsWith("https://") && words === address.slice("https://".length)) body = words;
  else if (LINK_TEXT.test(words)) body = address ? `${words} (${address})` : words;
  else body = address;
  if (!body) return "";
  // Keep the spaces around the link, or its words run into the text beside it.
  const lead = text.length - text.trimStart().length;
  const trail = text.length - text.trimEnd().length;
  return text.slice(0, lead) + body + text.slice(text.length - trail);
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
  // The output as pieces, joined once at the end: trimming the end of one long
  // string after every dropped link would copy it each time.
  const out: string[] = [];
  const last = () => out[out.length - 1] ?? "";
  let link: { text: string; href: string | undefined } | null = null;
  // A link that draws nothing leaves one space where there was any, never two, and
  // none after "(" or "[", at the start, or before closing punctuation, so the prose
  // reads "(same as)." and not "(same as )." or "( )".
  let dropped: { space: boolean } | null = null;
  const append = (value: string) => {
    if (dropped && value) {
      const rest = value.trimStart();
      const space = dropped.space || rest.length < value.length;
      if (!rest) {
        dropped.space = space;
        return;
      }
      if (space && out.length && !/[([]$/.test(last()) && !/^[)\].,;:!?]/.test(rest)) out.push(" ");
      value = rest;
      dropped = null;
    }
    if (value) out.push(value);
  };
  const emit = (value: string) => {
    if (link) link.text += value;
    else append(value);
  };
  const closeLink = () => {
    if (!link) return;
    const open = link;
    link = null;
    const words = linkWords(open.text, open.href, owner);
    if (words) {
      append(words);
    } else {
      let space = /\s/.test(open.text) || Boolean(dropped?.space);
      while (out.length) {
        const piece = last();
        const trimmed = piece.trimEnd();
        if (trimmed.length < piece.length) space = true;
        if (trimmed) {
          out[out.length - 1] = trimmed;
          break;
        }
        out.pop();
      }
      dropped = { space };
    }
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
  return out.join("").replace(/<(?=[a-zA-Z!/?])/g, "< ");
}

/**
 * Whether a text names an address ("https://..." or "app.repocket.com"). Such a
 * text is guidance the user may need while typing, so it never goes into a
 * placeholder, which disappears at the first keystroke.
 */
export function mentionsAddress(text: string): boolean {
  return text.includes("://") || /[a-z0-9]\.[a-z]{2}/i.test(text);
}
