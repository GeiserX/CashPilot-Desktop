#!/usr/bin/env node
// Every link the renderers draw is classified, so an account link cannot render
// past accountLink() (render/domain.ts).
//
// An account link (cashout.dashboardUrl, dailyReward.url, deviceLink.url,
// supportUrl, a reminder's page) opens a page behind the provider's sign-in. For a
// provider with a referral link it shows only once the service is in use;
// referral_links_check.mjs checks that on the rendered cards. This check reads the
// render sources: every data-url or href built from an expression is either
// accountLink() output (inline, or a const assigned from it), a citation drawn by
// citationLink(), or one of the named non-account links below. A new link fails
// until it is classified. It adds what referral_links_check.mjs cannot: that
// render matrix sees only the surfaces it draws, this sees every renderer.
//
//   node scripts/account_links_check.mjs [render dir]

import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

const dir = process.argv[2] || fileURLToPath(new URL("../src/render", import.meta.url));

/** Non-account links, by file and the expression the address is built from. */
const NON_ACCOUNT = {
  "catalog.ts signupUrl": "the referral signup link, or the website of a provider without one",
  "details.ts url@signupButton": "the referral signup link (signupButton)",
  "providers.ts p.signupUrl": "the referral signup link",
  "rating.ts RATINGS_URL": "our own ratings page",
  "proxies.ts PROXIES_DOCS_URL": "our own docs page",
  "income_export.ts ACCOUNTING_BASIS_URL": "our own docs page",
  "mode.ts pairing.serverUrl": "the user's own CashPilot server",
  "release_notice.ts notice.url": "our own release notes",
  "settings.ts url@link": "our own pages (settings footer links)",
  "securevm.ts microsoftWindows11Download": "Microsoft's Windows download page",
  "citation.ts url@citationLink": "the citation helper itself",
};

const ATTR = /(?:href|data-url)="\$\{(.*?)\}"/g;

let failures = 0;
let links = 0;
// A positive control instead of a count: the setup card's dashboard button is a
// known account link, so a scan that reads the wrong place cannot pass.
let sawDashboard = false;
for (const file of readdirSync(dir).filter((name) => name.endsWith(".ts")).sort()) {
  const src = readFileSync(join(dir, file), "utf8");
  const lines = src.split("\n");
  lines.forEach((line, index) => {
    for (const match of line.matchAll(ATTR)) {
      links++;
      let expr = match[1].trim();
      const inner = /^escapeHtml\((.*)\)$/.exec(expr);
      if (inner) expr = inner[1].trim();
      const head = expr.split(/[\s+(]/)[0];
      if (file === "wizard.ts" && expr === "dashboardUrl") sawDashboard = true;
      if (expr.startsWith("accountLink(")) continue;
      // A const assigned from accountLink() earlier in the file.
      const before = [...lines.slice(0, index), line.slice(0, match.index)].join("\n");
      const assigned = [...before.matchAll(new RegExp(`const ${head.replace(/[.$]/g, "\\$&")} = ([^;]*);`, "g"))].pop();
      if (/^\w+$/.test(head) && assigned && assigned[1].includes("accountLink(")) continue;
      // The enclosing function, for names reused in several places ("url").
      const fn = [...before.matchAll(/(?:function (\w+)\(|const (\w+) = \([^)]*\)(?:: \w+)? =>)/g)].pop();
      const named = `${file} ${head}`;
      const scoped = fn ? `${file} ${head}@${fn[1] || fn[2]}` : named;
      if (NON_ACCOUNT[named] || NON_ACCOUNT[scoped]) continue;
      failures++;
      console.error(`FAIL  ${file}:${index + 1}: a link built from ${match[1]} is not classified (accountLink, citationLink or NON_ACCOUNT)`);
    }
  });
}
if (!sawDashboard) {
  failures++;
  console.error(`FAIL  the setup card's dashboard link (wizard.ts dashboardUrl) was not found in ${dir}: the scan reads the wrong place`);
}
console.log(`${links} rendered links classified, ${failures} unclassified`);
if (failures) process.exit(1);
