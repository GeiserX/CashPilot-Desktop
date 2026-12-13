#!/usr/bin/env node
// Catalog text to plain text (render/catalog_text.ts, reached through stripHtml).
//
// THE RULES:
//   1. The output is text, never markup: no tag, no comment, no handler, whatever
//      the input, and it is read in linear time even when the input is hostile.
//   2. A link's address shows as "text (https://...)" only when an allowlist says
//      so: https, no user name or password, a named host, and the EXACT host of one
//      of the provider's declared URLs (website, signup link, dashboard). A refused
//      address never shows, not even as the link's own text.
//   3. A provider with a referral link shows only pages in its declared dashboard
//      area: never its signup link, a host root, or anything else. A plain link
//      beside the referral link lets a new user sign up without the code.
//
// The catalog part checks every link in the real catalog (the service files and
// every translation in services/_i18n) against an oracle computed here from the
// YAML, not with the renderer's own helpers. A seeded fuzz wraps real catalog
// links in random markup.
//
//   node scripts/catalog_text_check.mjs      # against ./.harness-build

import { readFileSync, readdirSync, statSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { stripHtml, fieldGuidance } from "../.harness-build/render/fields.js";

let failures = 0;
let checks = 0;

function check(name, condition, detail = "") {
  checks++;
  if (condition) return;
  failures++;
  console.error(`FAIL  ${name}${detail ? `\n      ${detail}` : ""}`);
}

// A provider with a referral link, like Repocket in the catalog.
const repocket = {
  website: "https://repocket.com",
  referral: { signupUrl: "https://link.repocket.com/b1zM", code: "b1zM" },
  cashout: { dashboardUrl: "https://app.repocket.com/dashboard/wallet" },
};
// A provider without one, with a website and a dashboard on another host.
const plain = { website: "https://idlepay.io", referral: { signupUrl: "", code: "" }, cashout: { dashboardUrl: "https://app.idlepay.io/devices" } };
// A provider on a shared host.
const tenant = { website: "https://tenant.github.io/app", referral: { signupUrl: "", code: "" }, cashout: { dashboardUrl: "" } };

function expect(name, input, owner, expected) {
  const out = stripHtml(input, owner);
  check(name, out === expected, `${JSON.stringify(out)} (wanted ${JSON.stringify(expected)})`);
}

// ---------------------------------------------------------------------------
// Rule 3: a provider with a referral link shows that link and no other address.
// ---------------------------------------------------------------------------
expect("the referral link shows unchanged beside its text", 'Sign up with <a href="https://link.repocket.com/b1zM">this link</a>.', repocket, "Sign up with this link (https://link.repocket.com/b1zM).");
expect("the referral link written as its own text shows once", 'Sign up with <a href="https://link.repocket.com/b1zM">link.repocket.com/b1zM</a>', repocket, "Sign up with link.repocket.com/b1zM");
expect("the referral link written with references shows unchanged", '<a href="https://link.repocket.com/b1z&#77;">here</a>', repocket, "here (https://link.repocket.com/b1zM)");
expect("a label that already holds the referral URL does not repeat it",
  '<a href="https://link.repocket.com/b1zM">Open https://link.repocket.com/b1zM</a>', repocket, "Open https://link.repocket.com/b1zM");
expect("nor when it ends a sentence", '<a href="https://link.repocket.com/b1zM">open link.repocket.com/b1zM.</a>', repocket, "open link.repocket.com/b1zM.");
const nearReferral = [
  ["the referral URL with a query", "https://link.repocket.com/b1zM?x=1"],
  ["the referral URL with a fragment", "https://link.repocket.com/b1zM#x"],
  ["the referral URL with a final slash", "https://link.repocket.com/b1zM/"],
  ["a longer code", "https://link.repocket.com/b1zMX"],
  ["another code", "https://link.repocket.com/OTHER"],
  ["no code", "https://link.repocket.com/"],
  ["the referral URL in upper case", "https://LINK.repocket.com/b1zM"],
  ["the referral URL with a port", "https://link.repocket.com:443/b1zM"],
  ["the website", "https://repocket.com"],
  ["the provider's root with www", "https://www.repocket.com/"],
  ["the declared dashboard page", "https://app.repocket.com/dashboard/wallet"],
  ["a page beside the dashboard", "https://app.repocket.com/dashboard/share-internet"],
  ["a signup page", "https://app.repocket.com/signup"],
  ["a short referral route /r/", "https://app.repocket.com/r/abc"],
  ["a one-letter route /c", "https://app.repocket.com/c"],
  ["an /invited route", "https://app.repocket.com/invited"],
  ["a translated signup route", "https://app.repocket.com/es/registro"],
];
for (const [name, href] of nearReferral) expect(`referral rule: ${name} is refused`, `<a href="${href}">here</a>`, repocket, "here");
// kryptex-quai: dashboard_url equals its website, a public pool page.
const kryptex = { website: "https://pool.kryptex.com/en/quai-kawpow", referral: { signupUrl: "https://kryptex.com/?ref=CODE", code: "CODE" }, cashout: { dashboardUrl: "https://pool.kryptex.com/en/quai-kawpow" } };
for (const href of ["https://pool.kryptex.com/en", "https://pool.kryptex.com/en/xmr", "https://pool.kryptex.com/en/signup", "https://pool.kryptex.com/en/quai-kawpow"]) {
  expect(`referral rule: kryptex-quai never shows ${href}`, `<a href="${href}">pool</a>`, kryptex, "pool");
}

// ---------------------------------------------------------------------------
// Rule 2: a provider without a referral link shows https addresses on the exact
// hosts it declares.
// ---------------------------------------------------------------------------
expect("an address on the website host shows", '<a href="https://idlepay.io/help/keys">here</a>', plain, "here (https://idlepay.io/help/keys)");
expect("an address on the dashboard host shows", '<a href="https://app.idlepay.io/devices">here</a>', plain, "here (https://app.idlepay.io/devices)");
expect("the root may show", '<a href="https://idlepay.io/">here</a>', plain, "here (https://idlepay.io/)");
expect("without the service it belongs to, no address shows", '<a href="https://idlepay.io/help">here</a>', null, "here");
expect("text and address are compared as addresses: idlepay.io?ref= is https://idlepay.io/?ref=",
  '<a href="https://idlepay.io/?ref=5896D60E">idlepay.io?ref=5896D60E</a>', plain, "idlepay.io?ref=5896D60E");
expect("single-quoted hrefs and extra attributes are read", "<a href='https://idlepay.io/x' target='_blank'>here</a>", plain, "here (https://idlepay.io/x)");
expect("&amp; in an href is the & of the address", '<a href="https://idlepay.io/k?a=1&amp;b=2">here</a>', plain, "here (https://idlepay.io/k?a=1&b=2)");
expect("&#38; and &#x26; in an href are the & of the address too",
  '<a href="https://idlepay.io/k?a=1&#38;b=2&#x26;c=3">here</a>', plain, "here (https://idlepay.io/k?a=1&b=2&c=3)");
expect("a shared host's own tenant shows", '<a href="https://tenant.github.io/app/x">here</a>', tenant, "here (https://tenant.github.io/app/x)");
const refused = [
  ["javascript:", '<a href="javascript:alert(1)">click</a>', "click"],
  ["javascript: in mixed case", '<a href="JaVaScRiPt:alert(1)">click</a>', "click"],
  ["javascript: after a space", '<a href=" javascript:alert(1)">click</a>', "click"],
  ["javascript: written with character references", '<a href="jav&#x61;script:alert(1)">click</a>', "click"],
  ["data:", '<a href="data:text/html,<script>alert(1)</script>">click</a>', "click"],
  ["http:", '<a href="http://idlepay.io/x">plain</a>', "plain"],
  ["a user name before the host", '<a href="https://idlepay.io@evil.example/x">idlepay</a>', "idlepay"],
  ["a user name and password", '<a href="https://idlepay.io:pw@evil.example/x">idlepay</a>', "idlepay"],
  ["a user name on the provider's own host", '<a href="https://user@idlepay.io/x">idlepay</a>', "idlepay"],
  ["a port", '<a href="https://idlepay.io:8443/x">idlepay</a>', "idlepay"],
  ["a host with a final dot", '<a href="https://idlepay.io./x">idlepay</a>', "idlepay"],
  ["a % in the path", '<a href="https://idlepay.io/%2e%2e/x">idlepay</a>', "idlepay"],
  ["a space in the path, which the parser writes as %20", '<a href="https://idlepay.io/a b">idlepay</a>', "idlepay"],
  ["an IPv4 host", '<a href="https://192.0.2.1/x">box</a>', "box"],
  ["an IPv4 host written as a number", '<a href="https://3221225985/x">box</a>', "box"],
  ["an IPv6 host", '<a href="https://[2001:db8::1]/x">box</a>', "box"],
  ["another provider's domain", '<a href="https://evil.example/x">here</a>', "here"],
  ["a look-alike domain", '<a href="https://idlepay.io.evil.example/x">here</a>', "here"],
  ["an undeclared host of the provider's domain", '<a href="https://evil.idlepay.io/x">here</a>', "here"],
  ["data-href is not href", '<a data-href="https://evil.example/x" href="https://idlepay.io/x">here</a>', "here (https://idlepay.io/x)"],
  ["href= inside another attribute is not href", '<a title="use href=https://evil.example/x" href="https://idlepay.io/x">here</a>', "here (https://idlepay.io/x)"],
  ["the first href wins, as in a browser", '<a href="https://idlepay.io/x" href="https://evil.example/x">r</a>', "r (https://idlepay.io/x)"],
];
for (const [name, input, expected] of refused) expect(`refused address: ${name}`, input, plain, expected);
expect("another tenant of a shared host is refused", '<a href="https://other.github.io/app/x">here</a>', tenant, "here");

// ---------------------------------------------------------------------------
// Rule 2: a refused address never shows, not even inside the link's own text.
// ---------------------------------------------------------------------------
// Beside a referral link, an address in link text other than the referral URL is
// dropped, even the provider's bare home domain.
expect("referral card: a home link whose text is its URL drops it", 'Visit <a href="https://repocket.com/">https://repocket.com/</a> today', repocket, "Visit  today");
expect("referral card: a bare home domain as link text is dropped", 'same as <a href="https://app.repocket.com/dashboard/share-internet">repocket.com</a>).', repocket, "same as ).");
expect("referral card: a schemeless signup path is dropped", '<a href="https://repocket.com/signup">sign up at repocket.com/signup now</a>', repocket, "sign up at now");
expect("referral card: an evil address with a query is dropped", '<a href="https://evil.example/x?ref=1">go to evil.example/x?ref=1</a>', repocket, "go to");
expect("referral card: a label with two URLs keeps neither", '<a href="https://repocket.com/">https://repocket.com/ or app.repocket.com/signup</a>', repocket, "or");
expect("referral card: beside the shown referral URL, another URL in the label is dropped",
  '<a href="https://link.repocket.com/b1zM">link.repocket.com/b1zM or https://evil.example/x</a>', repocket, "link.repocket.com/b1zM or");
// Without a referral link, an address in link text shrinks to its host when that
// host is declared, and is dropped when it is not.
expect("plain: a refused link whose text is its URL keeps only a declared host",
  '<a href="http://idlepay.io/">https://idlepay.io/help</a>', plain, "idlepay.io");
expect("plain: a schemeless path on a declared host shrinks to the host", '<a href="javascript:x">see idlepay.io/signup now</a>', plain, "see idlepay.io now");
expect("plain: an evil address is dropped", '<a href="https://evil.example/x?ref=1">evil.example/x?ref=1</a>', plain, "");
expect("plain: a mixed label with two URLs keeps the declared host only",
  '<a href="javascript:x">https://evil.example/a and https://app.idlepay.io/k</a>', plain, "and app.idlepay.io");
expect("plain: an evil URL next to the shown one is dropped, the shown one stays",
  '<a href="https://idlepay.io/x">https://idlepay.io/x (not https://evil.example/x)</a>', plain, "https://idlepay.io/x (not");
expect("without a service, every address in link text is dropped", '<a href="https://idlepay.io/x">idlepay.io/x</a>', null, "");
expect("referral card: a bare domain with text glued after it is dropped", '<a href="https://repocket.com/">repocket.com에서</a> 가입', repocket, " 가입");
expect("plain: a host with text glued after it shrinks to the host", '<a href="javascript:x">idlepay.io에서</a>', plain, "idlepay.io");
expect("numbers and abbreviations are words, not addresses", '<a href="javascript:x">v1.5 e.g. done</a>', plain, "v1.5 e.g. done");


// ---------------------------------------------------------------------------
// Rule 1: hostile markup becomes text, and only text.
// ---------------------------------------------------------------------------
const markup = [
  ["onclick on the link", '<a href="https://idlepay.io/x" onclick="alert(1)">ok</a>', "ok (https://idlepay.io/x)"],
  ["onclick before href", '<a onclick="alert(1)" href="https://idlepay.io/x">ok</a>', "ok (https://idlepay.io/x)"],
  ["a quote and a tag in the href's query, shown percent-encoded", '<a href="https://idlepay.io/x?q=&quot;><img src=x onerror=alert(1)>">t</a>', "t (https://idlepay.io/x?q=%22%3E%3Cimg%20src=x%20onerror=alert(1)%3E)"],
  ["a quote that ends the href early", '<a href="https://idlepay.io/a"b>c">t</a>', 'c">t (https://idlepay.io/a)'],
  ["> inside a quoted attribute", '<a title="a>b" href="https://idlepay.io/x">t<b onmouseover="alert(1)">bold</b></a>', "tbold (https://idlepay.io/x)"],
  ["a nested link", '<a href="https://idlepay.io/x"><a href="javascript:alert(1)">inner</a></a>', "inner"],
  ["a script body", "<img src=x onerror=alert(1)>text<script>alert(1)</script>", "text"],
  ["a style body", "a<style>body{display:none}</style>b", "ab"],
  ["quotes and references in link text", '<a href="https://idlepay.io/x">a "quoted" <i>text</i> &lt;tag&gt;</a>', 'a "quoted" text &lt;tag&gt; (https://idlepay.io/x)'],
  ["an unclosed tag at the end", "safe <img src=x onerror=alert(1)", "safe "],
  ["an unclosed quoted attribute", 'safe <a href="https://idlepay.io/x>more', "safe "],
  ["a comment holding >", "a<!-- x > <script>alert(1)</script> -->b", "ab"],
  ["a comment closed by --!>", "a<!-- x --!>b", "ab"],
  ["a comment with -- inside", "a<!-- x -- y --->b", "ab"],
  ["--!> before -->", "a<!-- x --!>b-->c", "ab-->c"],
  ["--> before --!>", "a<!-- x -->b--!>c", "ab--!>c"],
  ["an empty comment", "a<!-->b<!--->c", "abc"],
  ["an unclosed comment", "a<!-- <script>alert(1)</script>", "a"],
  ["CDATA holding >: a bogus comment that ends at the first >", "a<![CDATA[ x>y ]]>b", "ay ]]>b"],
  ["a processing instruction", "a<?php echo 1 ?>b", "ab"],
  ["a bogus end tag", "a</ x>b", "ab"],
  ["a split <a", "a<\na href=x>b", "a<\na href=x>b"],
  ["a < that is not a tag", "1 < 2 and 3 <= 4", "1 < 2 and 3 <= 4"],
  ["an upper-case tag", '<A HREF="https://idlepay.io/x">X</A>', "X (https://idlepay.io/x)"],
  ["a tag split by a newline", "a<b\nonclick=x>c", "ac"],
  ["an unclosed script", "a<script>alert(1)", "a"],
  ["</scripts> does not close <script>", "a<script>x</scripts>y</script>z", "az"],
  ["</script/ closes it", "a<script>x</script/>z", "az"],
  // "İ".toLowerCase() is two characters; a lower-cased copy would shift every offset after it.
  ["a character whose lower case is longer", "İstanbul <style>body{}</style> end", "İstanbul  end"],
  ["several of them before a script", "İİİİ<script>x</script>ok", "İİİİok"],
  // A Kelvin sign (U+212A) lower-cases to an ASCII "k" but is not an ASCII letter, so a "<" before it is text.
  ["a Kelvin sign after <", "a<\u212Aelvin>b</\u212Aelvin>c", "a<\u212Aelvin>bc"],
];
for (const [name, input, expected] of markup) {
  const out = stripHtml(input, plain);
  check(`markup "${name}": no tag survives`, !/<[a-zA-Z!/?]/.test(out), out);
  check(`markup "${name}": no handler survives`, !/\bon[a-z]+\s*=/i.test(out), out);
  check(`markup "${name}": no unsafe scheme shows`, !/javascript:|data:|https:\/\/evil/i.test(out), out);
  if (expected !== null) check(`markup "${name}": reads right`, out === expected, JSON.stringify(out));
}

// ---------------------------------------------------------------------------
// Rule 1: linear time. 200 KB of each hostile shape in well under 100 ms.
// ---------------------------------------------------------------------------
const shapes = {
  "<a  repeated": "<a ".repeat(70000),
  "<a > repeated": "<a >".repeat(50000),
  "unclosed quotes": '<a href="'.repeat(23000),
  "comment openers": "<!--".repeat(50000),
  // Each comment ends with -->, so a search for --!> would read to the end every time.
  "comments ending -->": "<!--a-->".repeat(25000),
  "comments ending --!>": "<!--a--!>".repeat(23000),
  "one comment of dashes": "<!--" + "-".repeat(200000),
  "one comment of --!": "<!--" + "--!".repeat(70000),
  "bogus openers": "</ ".repeat(70000),
  "script openers": "<script>".repeat(25000),
  "nested tags in a link": '<a href="https://app.repocket.com/dashboard/x">' + "<b>x</b>".repeat(25000) + "</a>",
  "attributes without end": "<a " + "x=1 ".repeat(50000),
  "references in an href": '<a href="https://app.repocket.com/' + "&#38;".repeat(40000) + '">t</a>',
  "dotted text": "a.".repeat(100000),
  "one long word in a link": "<a href=\"javascript:x\">" + "a".repeat(200000) + "://</a>",
  "dots then a letter in a link": '<a href="javascript:x">' + ".".repeat(200000) + "x</a>",
  "a dotted host in a link": '<a href="javascript:x">' + "a.".repeat(100000) + "com</a>",
  "many words in a link": '<a href="https://app.repocket.com/dashboard/x">' + "x ".repeat(100000) + "</a>",
  "letters before a style": "İ".repeat(200000) + "<style>x</style>",
};
for (const [name, input] of Object.entries(shapes)) {
  const started = performance.now();
  stripHtml(input, repocket);
  fieldGuidance({ key: "K", label: "K", description: input });
  const took = performance.now() - started;
  check(`200 KB of ${name} reads in under 100 ms`, input.length >= 190_000 && took < 100, `${input.length} chars, ${took.toFixed(1)} ms`);
}

// ---------------------------------------------------------------------------
// fieldGuidance: a description that names an address is guidance, whatever its
// length, so the address stays on screen while the user types.
// ---------------------------------------------------------------------------
const shortLink = stripHtml('Key from <a href="https://a.co/k">a.co</a>', { website: "https://a.co", referral: { signupUrl: "", code: "" }, cashout: { dashboardUrl: "" } });
check("a short description with an address is help, not a placeholder",
  fieldGuidance({ key: "K", label: "Key", description: shortLink }).help === shortLink, JSON.stringify(fieldGuidance({ key: "K", label: "Key", description: shortLink })));
check("a short description with a URL is help too",
  fieldGuidance({ key: "K", label: "Key", description: "From https://x.io/k" }).placeholder === "");
check("a short plain hint stays a placeholder",
  fieldGuidance({ key: "K", label: "Key", description: "Your account email" }).placeholder === "Your account email");

// ---------------------------------------------------------------------------
// The real catalog, against an oracle computed here from the YAML.
// ---------------------------------------------------------------------------
const servicesDir = fileURLToPath(new URL("../../services", import.meta.url));

/** A YAML scalar on one line: a double-quoted string read with its escapes. */
function scalar(raw) {
  const value = raw.trim();
  if (value.startsWith('"')) {
    try { return JSON.parse(value.replace(/\\\//g, "/")); } catch { return value.slice(1, value.lastIndexOf('"')); }
  }
  if (value.startsWith("'")) return value.slice(1, value.lastIndexOf("'")).replaceAll("''", "'");
  return value.replace(/\s#.*$/, "");
}

function yamlFiles(dir) {
  return readdirSync(dir).flatMap((name) => {
    const path = join(dir, name);
    if (statSync(path).isDirectory()) return name.startsWith("_") ? [] : yamlFiles(path);
    return name.endsWith(".yml") && !name.startsWith("_") ? [path] : [];
  });
}

/** What decides the addresses: website, referral signup and code, cashout dashboard; plus env descriptions. */
function readService(file) {
  const text = readFileSync(file, "utf8");
  const service = { slug: "", website: "", referral: { signupUrl: "", code: "" }, cashout: { dashboardUrl: "" }, descriptions: [] };
  let block = "";
  for (const line of text.split("\n")) {
    const top = line.match(/^([a-z_]+):(.*)$/);
    if (top) {
      block = top[1];
      if (block === "slug") service.slug = scalar(top[2]);
      if (block === "website") service.website = scalar(top[2]);
      continue;
    }
    const sub = line.match(/^ {2}([a-z_]+):(.*)$/);
    if (sub && block === "referral" && sub[1] === "signup_url") service.referral.signupUrl = scalar(sub[2]);
    if (sub && block === "referral" && sub[1] === "code") service.referral.code = scalar(sub[2]);
    if (sub && block === "cashout" && sub[1] === "dashboard_url") service.cashout.dashboardUrl = scalar(sub[2]);
    // A docker.env or native.env entry's description, or any other one-line text with a link.
    const description = line.match(/^ {6,}description:(.*)$/);
    if (description && (block === "docker" || block === "native")) service.descriptions.push(scalar(description[1]));
    else if (/<a\b/i.test(line)) service.descriptions.push(scalar(line.replace(/^\s*[a-z_]+:/, "")));
  }
  return service;
}

const services = new Map(yamlFiles(servicesDir).map(readService).filter((s) => s.slug).map((s) => [s.slug, s]));
const repocketYaml = services.get("repocket");
check("the catalog was read", services.size >= 50 && repocketYaml?.cashout.dashboardUrl === "https://app.repocket.com/dashboard/wallet",
  `${services.size} services`);

/** Every translated text with a link, with the service its key belongs to. */
const translated = [];
for (const name of readdirSync(join(servicesDir, "_i18n")).filter((file) => file.endsWith(".yml"))) {
  const lines = readFileSync(join(servicesDir, "_i18n", name), "utf8").split("\n");
  let key = "";
  for (const line of lines) {
    const flat = line.match(/^([a-z0-9][a-z0-9_-]*\.[^:\s]+):\s*(.*)$/i);
    if (flat) {
      key = flat[1];
      if (flat[2].trim()) translated.push({ slug: key.split(".")[0], text: scalar(flat[2]), where: `${name} ${key}` });
      continue;
    }
    const nested = line.match(/^\s+text:\s*(.*)$/);
    if (nested && key) translated.push({ slug: key.split(".")[0], text: scalar(nested[1]), where: `${name} ${key}` });
  }
}
const texts = [
  ...[...services.values()].flatMap((service) => service.descriptions.map((text) => ({ slug: service.slug, text, where: `${service.slug} env` }))),
  ...translated.filter((item) => /<a\b/i.test(item.text)),
];
const anchors = (text) => (text.match(/<a\b/gi) || []).length;
const i18nAnchors = translated.reduce((sum, item) => sum + anchors(item.text), 0);
check("every translated link was read (180 on 2026-12-13)", i18nAnchors >= 180, `${i18nAnchors} links`);

/** The oracle: the exact hosts the YAML declares for a service, read here with URL. */
function parsed(raw) {
  try { return raw ? new URL(raw) : null; } catch { return null; }
}
function oracle(service) {
  const declared = [service.website, service.referral.signupUrl, service.cashout.dashboardUrl].map(parsed).filter(Boolean);
  return {
    hosts: new Set(declared.map((url) => url.hostname.toLowerCase())),
    referral: Boolean(service.referral.code && service.referral.signupUrl),
    signup: parsed(service.referral.signupUrl),
    dashboard: parsed(service.cashout.dashboardUrl),
  };
}

const bare = (value) => {
  try {
    const url = new URL(/^[a-z]+:\/\//i.test(value) ? value : `https://${value}`);
    return `${url.hostname.replace(/^www\./, "")}${url.pathname.replace(/\/+$/, "")}${url.search}`;
  } catch { return ""; }
};

/**
 * The host a word names when it reads as an address, written here without the
 * renderer's helpers: a word with "://", or a bare host[/path] whose last label is
 * two letters or more. "" when it is not an address.
 */
function wordHost(word) {
  const core = word.replace(/^[()[\]{}<>"'.,;:!?]+/, "").replace(/[()[\]{}<>"'.,;:!?]+$/, "");
  if (core.includes("://")) {
    try { return new URL(core).hostname.toLowerCase() || "?"; } catch { return "?"; }
  }
  const host = (core.match(/^[A-Za-z0-9.-]+/) || [""])[0].replace(/\.+$/, "").toLowerCase();
  const labels = host.split(".");
  if (labels.length < 2 || labels.some((label) => !/^[a-z0-9-]+$/.test(label))) return "";
  return /^[a-z]{2,}$/.test(labels[labels.length - 1]) ? host : "";
}

/** The address inside a word: from its scheme to the first bracket or quote, or the word less its edge punctuation. */
function addressPart(word) {
  const url = word.match(/https?:\/\/[^\s()<>"']*/i);
  // A bare address ends at the first character that is not printable ASCII: "link.x/y에서".
  const bareWord = (word.replace(/^[("']+/, "").match(/^[\x21-\x7e]+/) || [""])[0];
  return url ? url[0].replace(/[.,;:!?]+$/, "") : bareWord.replace(/[().,;:!?"']+$/g, "");
}

/** The rule invariants on one output, for a service from the catalog. */
function invariants(where, out, service, input) {
  check(`${where}: no tag`, !/<[a-zA-Z!/?]/.test(out), out);
  check(`${where}: no handler`, !/\bon[a-z]+\s*=/i.test(out), out);
  const rule = oracle(service);
  const referral = rule.referral ? service.referral.signupUrl.trim() : "";
  // The reader adds an address only as " (https://...)" after a link's text.
  for (const [, before, address] of out.matchAll(/(\S*) \((https:\/\/[^\s()]+)\)/g)) {
    if (rule.referral) {
      check(`${where}: beside a referral link, the only address added is the referral URL, unchanged`, address === referral, `${address} | ${out}`);
      continue;
    }
    const url = parsed(address);
    check(`${where}: ${address} parses, https, no user name, no port`, url && url.protocol === "https:" && !url.username && !url.password && !url.port, out);
    if (!url) continue;
    check(`${where}: ${address} is on a host the YAML declares`, rule.hosts.has(url.hostname.toLowerCase()), `${[...rule.hosts]} | ${out}`);
    check(`${where}: ${address} does not repeat the word before it`, bare(before.replace(/[().,;:!?"']+$/, "")) !== bare(address), out);
  }
  // Every address-like word anywhere in the output, link text included. Words the
  // author wrote outside any link are theirs; everything else must pass the rule.
  const outside = input.replace(/<a\b[^>]*>[\s\S]*?<\/a\s*>/gi, " ");
  const authorHosts = new Set(outside.split(/[\s<>"'=]+/).map(wordHost).filter(Boolean));
  for (const word of out.split(/\s+/)) {
    const host = wordHost(word);
    if (!host || authorHosts.has(host)) continue;
    if (rule.referral) {
      check(`${where}: on a referral card, the only address in the text is the referral URL`, bare(addressPart(word)) === bare(referral), `${word} | ${out}`);
    } else {
      check(`${where}: ${word} in the text is on a host the YAML declares`, rule.hosts.has(host), `${[...rule.hosts]} | ${out}`);
    }
  }
}

let linksSeen = 0;
let addressesShown = 0;
// Read each text as written, then with every link text replaced by "here", so the
// rules run on every real href and not only where the text is the address.
for (const variant of ["as written", "link text replaced"]) {
  for (const item of texts) {
    const service = services.get(item.slug);
    if (!service) { check(`a translated key names a known service: ${item.where}`, false); continue; }
    const input = variant === "as written" ? item.text : item.text.replace(/(<a\b[^>]*>)[\s\S]*?(<\/a\s*>)/gi, "$1here$2");
    linksSeen += anchors(input);
    const out = stripHtml(input, service);
    addressesShown += (out.match(/ \(https:\/\//g) || []).length;
    invariants(`${variant}: ${item.where}`, out, service, input);
  }
}
check("the catalog loop read every link, twice", linksSeen >= 2 * (180 + 9), `${linksSeen} links`);

// ---------------------------------------------------------------------------
// Every catalog referral link: the exact URL is the referral link and shows
// unchanged; the same URL with another code or none never shows, so a referral
// link can never fall back to a bare one.
// ---------------------------------------------------------------------------
/** The URL with its code replaced by `code` ("" drops it), wherever the code sits. */
function withCode(signupUrl, code, replacement) {
  if (!signupUrl.includes(code)) return [];
  const replaced = signupUrl.split(code).join(replacement);
  return replacement ? [replaced] : [replaced, replaced.replace(/[?&][a-z_]+=$/i, ""), replaced.replace(/\/+$/, "")];
}
let referralServices = 0;
for (const service of services.values()) {
  const signup = service.referral.signupUrl.trim();
  if (!(service.referral.code && signup)) continue;
  referralServices++;
  const exact = stripHtml(`Sign up with <a href="${signup}">this link</a>.`, service);
  check(`${service.slug}: the exact referral URL shows unchanged`, exact === `Sign up with this link (${signup}).`, exact);
  const asText = stripHtml(`Sign up with <a href="${signup}">${signup}</a>.`, service);
  check(`${service.slug}: a referral link written as its own text shows once, unchanged`, asText === `Sign up with ${signup}.`, asText);
  const variants = [...withCode(signup, service.referral.code, "OTHERCODE"), ...withCode(signup, service.referral.code, "")]
    .filter((variant) => variant !== signup);
  check(`${service.slug}: the code was found in the referral URL`, variants.length > 0, signup);
  for (const variant of variants) {
    const out = stripHtml(`Sign up with <a href="${variant}">this link</a>.`, service);
    check(`${service.slug}: ${variant} (the referral URL without its code) never shows`, out === "Sign up with this link.", out);
  }
}
check("every referral service was walked", referralServices >= 40, `${referralServices} services`);

// ---------------------------------------------------------------------------
// A seeded fuzz: random tag, attribute, entity and comment soup around real
// catalog links. Deterministic, so a failure reproduces.
// ---------------------------------------------------------------------------
function mulberry32(seed) {
  return () => {
    seed = (seed + 0x6d2b79f5) | 0;
    let t = Math.imul(seed ^ (seed >>> 15), 1 | seed);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}
const random = mulberry32(20261213);
const pick = (list) => list[Math.floor(random() * list.length)];
const realLinks = texts.flatMap((item) => (item.text.match(/<a\b[^>]*>[\s\S]*?<\/a\s*>/gi) || []).map((link) => ({ slug: item.slug, link })));
// Plain words never start with "on", so a handler in the output can only come from a tag.
const words = ["word", "İstanbul", "<", ">", '"', "'", "=", "&", "&#38;", "&lt;", "-->", "--!>", "]]>", " ", "x.y", "https://evil.example/x", "-"];
const tags = [
  () => `<b>`, () => `</i>`, () => `<br/>`, () => `<p class="x">`,
  () => `<img src=x onerror=alert(${Math.floor(random() * 9)})>`,
  () => `<a href="${pick(["javascript:alert(1)", "https://evil.example/", "https://app.repocket.com@evil.example/", "data:text/html,x", "https://192.0.2.1/"])}">`,
  () => `</a>`, () => `<a title='x>y' data-href="https://evil.example/">`,
  () => `<!-- ${pick(["x", "<b>", "-->", "- -"])} -->`, () => `<!-- x --!>`, () => `<!--->`, () => `<!-->`,
  () => `<![CDATA[ a>b ]]>`, () => `<?x y?>`, () => `</ x>`,
  () => `<script>alert(1)</script>`, () => `<style>b{}</style>`, () => `<SCRIPT>x</SCRIPT>`,
  () => `<a href="https://app.repocket.com/dashboard/&#x77;allet">`,
];
let fuzzCases = 0;
let slowest = 0;
for (let round = 0; round < 3000; round++) {
  const { slug, link } = pick(realLinks);
  const service = services.get(slug);
  const parts = [];
  const count = 1 + Math.floor(random() * 12);
  for (let k = 0; k < count; k++) parts.push(random() < 0.4 ? pick(words) : pick(tags)());
  parts.splice(Math.floor(random() * (parts.length + 1)), 0, link);
  // Sometimes end inside a construct: an unclosed tag, quote, comment or script.
  if (random() < 0.2) parts.push(pick(["<img src=x onerror=alert(1)", '<a href="', "<!-- x", "<script>x", "<b"]));
  // Parts are joined with a space, so the oracle can tell an author word from a link word.
  const input = parts.join(" ");
  const started = performance.now();
  const out = stripHtml(input, service);
  slowest = Math.max(slowest, performance.now() - started);
  fuzzCases++;
  invariants(`fuzz ${round}`, out, service, input);
  if (failures > 50) break;
}
check("the fuzz ran every case", fuzzCases === 3000, `${fuzzCases} cases`);
check("every fuzz case read in under 20 ms", slowest < 20, `${slowest.toFixed(1)} ms`);
// The fuzz input as a whole, 200 KB of it, in linear time.
const soup = [];
while (soup.join("").length < 200_000) soup.push(random() < 0.5 ? pick(words) : pick(tags)(), pick(realLinks).link);
const soupInput = soup.join("");
const soupStarted = performance.now();
stripHtml(soupInput, repocket);
const soupTook = performance.now() - soupStarted;
check("200 KB of fuzz soup reads in under 100 ms", soupTook < 100, `${soupInput.length} chars, ${soupTook.toFixed(1)} ms`);

console.log(`catalog links: ${linksSeen} read, ${addressesShown} addresses shown; fuzz: ${fuzzCases} cases, slowest ${slowest.toFixed(1)} ms`);
console.log(`${checks - failures}/${checks} catalog text checks passed`);
if (failures > 0) process.exit(1);
