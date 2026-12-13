#!/usr/bin/env node
// Catalog text to plain text (render/catalog_text.ts, reached through stripHtml).
//
// THE RULES:
//   1. The output is text, never markup: no tag, no comment, no handler, whatever
//      the input, and it is read in linear time even when the input is hostile.
//   2. A link's address shows as "text (https://...)" only when it is https, has
//      no user name or password, sits on the provider's own domain, and adds
//      something the text does not already say.
//   3. A provider with a referral link never shows its root, signup or referral
//      page beside it: only a deep page such as a dashboard path, which is an
//      instruction after signup. Otherwise the user could sign up without the code.
//
// It runs over hostile fixtures and over every link in the real catalog: the
// service files and every translation in services/_i18n.
//
//   node scripts/catalog_text_check.mjs      # against ./.harness-build

import { readFileSync, readdirSync, statSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { stripHtml, fieldGuidance } from "../.harness-build/render/fields.js";
import { registrableDomain, hasReferralLink } from "../.harness-build/render/details.js";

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
// A provider without one.
const plain = { website: "https://idlepay.io", referral: { signupUrl: "", code: "" }, cashout: { dashboardUrl: "" } };

// ---------------------------------------------------------------------------
// Rule 2: the address the link points to shows when it may.
// ---------------------------------------------------------------------------
const dashboard = 'Copy the key from <a href="https://app.repocket.com/dashboard/bandwidth">repocket.com</a>.';
check("a deep dashboard address shows beside its link text",
  stripHtml(dashboard, repocket) === "Copy the key from repocket.com (https://app.repocket.com/dashboard/bandwidth).",
  stripHtml(dashboard, repocket));
check("without the service it belongs to, no address shows", stripHtml(dashboard) === "Copy the key from repocket.com.", stripHtml(dashboard));
check("a link whose text already is its address shows it once",
  stripHtml('Sign up with <a href="https://link.repocket.com/b1zM">link.repocket.com/b1zM</a>', repocket) === "Sign up with link.repocket.com/b1zM");
check("text and address are compared as addresses: idlepay.io?ref= is https://idlepay.io/?ref=",
  stripHtml('<a href="https://idlepay.io/?ref=5896D60E">idlepay.io?ref=5896D60E</a>', plain) === "idlepay.io?ref=5896D60E",
  stripHtml('<a href="https://idlepay.io/?ref=5896D60E">idlepay.io?ref=5896D60E</a>', plain));
check("single-quoted hrefs and extra attributes are read",
  stripHtml("<a href='https://app.repocket.com/dashboard' target='_blank'>here</a>", repocket) === "here (https://app.repocket.com/dashboard)");
check("&amp; in an href is the & of the address",
  stripHtml('<a href="https://idlepay.io/k?a=1&amp;b=2">here</a>', plain) === "here (https://idlepay.io/k?a=1&b=2)");
check("&#38; and &#x26; in an href are the & of the address too",
  stripHtml('<a href="https://idlepay.io/k?a=1&#38;b=2&#x26;c=3">here</a>', plain) === "here (https://idlepay.io/k?a=1&b=2&c=3)",
  stripHtml('<a href="https://idlepay.io/k?a=1&#38;b=2&#x26;c=3">here</a>', plain));

// ---------------------------------------------------------------------------
// Rule 2: an address that must not show. The link text stays.
// ---------------------------------------------------------------------------
const refused = [
  ["javascript:", '<a href="javascript:alert(1)">click</a>', "click"],
  ["javascript: in mixed case", '<a href="JaVaScRiPt:alert(1)">click</a>', "click"],
  ["javascript: after a space", '<a href=" javascript:alert(1)">click</a>', "click"],
  ["javascript: written with character references", '<a href="jav&#x61;script:alert(1)">click</a>', "click"],
  ["data:", '<a href="data:text/html,<script>alert(1)</script>">click</a>', "click"],
  ["http:", '<a href="http://app.repocket.com/dashboard">plain</a>', "plain"],
  ["a user name before the host", '<a href="https://app.repocket.com@evil.example/dashboard">repocket</a>', "repocket"],
  ["a user name and password", '<a href="https://app.repocket.com:pw@evil.example/dashboard">repocket</a>', "repocket"],
  ["a user name on the provider's own host", '<a href="https://user@app.repocket.com/dashboard">repocket</a>', "repocket"],
  ["an IPv4 host", '<a href="https://192.0.2.1/dashboard">box</a>', "box"],
  ["an IPv4 host written as a number", '<a href="https://3221225985/dashboard">box</a>', "box"],
  ["an IPv6 host", '<a href="https://[2001:db8::1]/dashboard">box</a>', "box"],
  ["another provider's domain", '<a href="https://evil.example/dashboard">repocket.com</a>', "repocket.com"],
  ["a look-alike domain", '<a href="https://app.repocket.com.evil.example/dashboard">repocket.com</a>', "repocket.com"],
  ["data-href is not href", '<a data-href="https://evil.example/x" href="https://app.repocket.com/dashboard/bandwidth">repocket.com</a>',
    "repocket.com (https://app.repocket.com/dashboard/bandwidth)"],
  ["href= inside another attribute is not href", '<a title="use href=https://evil.example/x" href="https://app.repocket.com/dashboard/bandwidth">repocket.com</a>',
    "repocket.com (https://app.repocket.com/dashboard/bandwidth)"],
  ["the first href wins, as in a browser", '<a href="https://app.repocket.com/dashboard" href="https://evil.example/x">r</a>', "r (https://app.repocket.com/dashboard)"],
];
for (const [name, input, expected] of refused) {
  const out = stripHtml(input, repocket);
  check(`refused address: ${name}`, out === expected, out);
}

// ---------------------------------------------------------------------------
// Rule 3: beside a referral link, no root, signup or referral page of the provider.
// ---------------------------------------------------------------------------
const referralCases = [
  ["the provider's root", '<a href="https://repocket.com">here</a>', "here"],
  ["the provider's root with a slash", '<a href="https://www.repocket.com/">here</a>', "here"],
  ["a subdomain's root", '<a href="https://app.repocket.com/">here</a>', "here"],
  ["a root with a query", '<a href="https://repocket.com/?utm=x">here</a>', "here"],
  ["the referral link itself", '<a href="https://link.repocket.com/b1zM">here</a>', "here"],
  ["a signup page", '<a href="https://app.repocket.com/signup">here</a>', "here"],
  ["a sign-up page", '<a href="https://app.repocket.com/auth/sign-up">here</a>', "here"],
  ["a register page", '<a href="https://app.repocket.com/register">here</a>', "here"],
  ["another referral code", '<a href="https://app.repocket.com/ref/OTHER">here</a>', "here"],
  ["a ref query", '<a href="https://app.repocket.com/home?ref=OTHER">here</a>', "here"],
  ["a deep dashboard page stays", '<a href="https://app.repocket.com/dashboard/bandwidth">here</a>', "here (https://app.repocket.com/dashboard/bandwidth)"],
];
for (const [name, input, expected] of referralCases) {
  const out = stripHtml(input, repocket);
  check(`referral rule: ${name}`, out === expected, out);
}
check("without a referral link the provider's root may show",
  stripHtml('<a href="https://idlepay.io/">here</a>', plain) === "here (https://idlepay.io/)", stripHtml('<a href="https://idlepay.io/">here</a>', plain));

// ---------------------------------------------------------------------------
// Rule 1: hostile markup becomes text, and only text.
// ---------------------------------------------------------------------------
const markup = [
  ["onclick on the link", '<a href="https://app.repocket.com/dashboard" onclick="alert(1)">ok</a>', "ok (https://app.repocket.com/dashboard)"],
  ["onclick before href", '<a onclick="alert(1)" href="https://app.repocket.com/dashboard">ok</a>', "ok (https://app.repocket.com/dashboard)"],
  ["a quote and a tag in the href", '<a href="https://app.repocket.com/x?q=&quot;><img src=x onerror=alert(1)>">t</a>', null],
  ["a quote that ends the href early", '<a href="https://app.repocket.com/a"b>c">t</a>', null],
  ["> inside a quoted attribute", '<a title="a>b" href="https://app.repocket.com/dashboard">t<b onmouseover="alert(1)">bold</b></a>', "tbold (https://app.repocket.com/dashboard)"],
  ["a nested link", '<a href="https://app.repocket.com/dashboard"><a href="javascript:alert(1)">inner</a></a>', "inner"],
  ["a script body", "<img src=x onerror=alert(1)>text<script>alert(1)</script>", "text"],
  ["a style body", "a<style>body{display:none}</style>b", "ab"],
  ["quotes and references in link text", '<a href="https://app.repocket.com/dashboard">a "quoted" <i>text</i> &lt;tag&gt;</a>', 'a "quoted" text &lt;tag&gt; (https://app.repocket.com/dashboard)'],
  ["an unclosed tag at the end", "safe <img src=x onerror=alert(1)", "safe "],
  ["an unclosed quoted attribute", 'safe <a href="https://app.repocket.com/x>more', "safe "],
  ["a comment holding >", "a<!-- x > <script>alert(1)</script> -->b", "ab"],
  ["a comment closed by --!>", "a<!-- x --!>b", "ab"],
  ["an empty comment", "a<!-->b<!--->c", "abc"],
  ["an unclosed comment", "a<!-- <script>alert(1)</script>", "a"],
  ["CDATA holding >: a bogus comment that ends at the first >", "a<![CDATA[ x>y ]]>b", "ay ]]>b"],
  ["a processing instruction", "a<?php echo 1 ?>b", "ab"],
  ["a bogus end tag", "a</ x>b", "ab"],
  ["a split <a", "a<\na href=x>b", "a<\na href=x>b"],
  ["a < that is not a tag", "1 < 2 and 3 <= 4", "1 < 2 and 3 <= 4"],
  ["an upper-case tag", '<A HREF="https://app.repocket.com/dashboard">X</A>', "X (https://app.repocket.com/dashboard)"],
  ["a tag split by a newline", "a<b\nonclick=x>c", "ac"],
  ["an unclosed script", "a<script>alert(1)", "a"],
];
for (const [name, input, expected] of markup) {
  const out = stripHtml(input, repocket);
  check(`markup "${name}": no tag survives`, !/<[a-zA-Z!/?]/.test(out), out);
  check(`markup "${name}": no handler survives`, !/\bon[a-z]+\s*=/i.test(out), out);
  check(`markup "${name}": no unsafe scheme shows`, !/javascript:|data:|https:\/\/evil/i.test(out), out);
  if (expected !== null) check(`markup "${name}": reads right`, out === expected, JSON.stringify(out));
}

// ---------------------------------------------------------------------------
// Rule 1: linear time. 200 KB of each hostile shape in well under 100 ms; the
// regex this replaced took 15.6 s on the first.
// ---------------------------------------------------------------------------
const shapes = {
  "<a  repeated": "<a ".repeat(70000),
  "<a > repeated": "<a >".repeat(50000),
  "unclosed quotes": '<a href="'.repeat(23000),
  "comment openers": "<!--".repeat(50000),
  "bogus openers": "</ ".repeat(70000),
  "script openers": "<script>".repeat(25000),
  "nested tags in a link": '<a href="https://app.repocket.com/dashboard">' + "<b>x</b>".repeat(25000) + "</a>",
  "attributes without end": "<a " + "x=1 ".repeat(50000),
  "references in an href": '<a href="https://app.repocket.com/' + "&#38;".repeat(40000) + '">t</a>',
  "dotted text": "a.".repeat(100000),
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
const shortLink = stripHtml('Key from <a href="https://a.co/k">a.co</a>', plain);
check("a short description with an address is help, not a placeholder",
  fieldGuidance({ key: "K", label: "Key", description: shortLink }).help === shortLink, JSON.stringify(fieldGuidance({ key: "K", label: "Key", description: shortLink })));
check("a short description with a URL is help too",
  fieldGuidance({ key: "K", label: "Key", description: "From https://x.io/k" }).placeholder === "");
check("a short plain hint stays a placeholder",
  fieldGuidance({ key: "K", label: "Key", description: "Your account email" }).placeholder === "Your account email");

// ---------------------------------------------------------------------------
// Every link in the real catalog: the service files and every translation.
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
check("the catalog was read", services.size >= 50 && hasReferralLink(services.get("repocket")), `${services.size} services`);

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

/** The addresses stripHtml added: "(https://...)" right after the link text. */
function addedAddresses(out) {
  return [...out.matchAll(/(\S[^()]*?) \((https:\/\/[^\s()]+)\)/g)].map((match) => ({ text: match[1], address: match[2] }));
}
const bare = (value) => {
  try {
    const url = new URL(/^[a-z]+:\/\//i.test(value) ? value : `https://${value}`);
    return `${url.hostname.replace(/^www\./, "")}${url.pathname.replace(/\/+$/, "")}${url.search}`;
  } catch { return ""; }
};

let linksSeen = 0;
let addressesShown = 0;
// Read each text as written, then with every link text replaced by "here", so the
// address rules run on every real href and not only where the text is the address.
for (const variant of ["as written", "link text replaced"]) {
  for (const item of texts) {
    const service = services.get(item.slug);
    if (!service) { check(`a translated key names a known service: ${item.where}`, false); continue; }
    const input = variant === "as written" ? item.text : item.text.replace(/(<a\b[^>]*>)[\s\S]*?(<\/a\s*>)/gi, "$1here$2");
    linksSeen += anchors(input);
    const out = stripHtml(input, service);
    const where = `${variant}: ${item.where}`;
    check(`${where}: no tag`, !/<[a-zA-Z!/?]/.test(out), out);
    check(`${where}: no handler`, !/\bon[a-z]+\s*=/i.test(out), out);
    const own = [service.website, service.referral.signupUrl, service.cashout.dashboardUrl].map(registrableDomain).filter(Boolean);
    for (const { text, address } of addedAddresses(out)) {
      addressesShown++;
      const url = new URL(address);
      check(`${where}: ${address} is https without a user name`, url.protocol === "https:" && !url.username && !url.password, out);
      check(`${where}: ${address} is the provider's own domain`, own.includes(registrableDomain(address)), out);
      if (hasReferralLink(service)) {
        check(`${where}: beside a referral link, ${address} is a deep page`,
          url.pathname.replace(/\/+$/, "") !== "" && !/(sign-?up|register|ref|invite|join)/i.test(url.pathname + url.search)
          && bare(address) !== bare(service.referral.signupUrl) && bare(address) !== bare(service.website), out);
      }
      check(`${where}: ${address} does not repeat its text`, bare(text.split(/\s/).pop() || "") !== bare(address), out);
      check(`${where}: ${address} shows once`, out.split(address).length === 2, out);
    }
  }
}
check("the catalog loop read every link, twice", linksSeen >= 2 * (180 + 9), `${linksSeen} links`);
console.log(`catalog links: ${linksSeen} read, ${addressesShown} addresses shown`);

console.log(`${checks - failures}/${checks} catalog text checks passed`);
if (failures > 0) process.exit(1);
