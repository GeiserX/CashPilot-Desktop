#!/usr/bin/env node
// Browser-free checks on the setup card's "balance not tracked" note. A service
// with no balance reader used to be deployed with nothing said, and the first sign
// was a "No reading" item after a Collect that could never work. The backend sends
// the services it can read (AppState.balanceReaders); the card says so before the
// deploy for any other. No list (an older backend, or a joined Desktop, whose server
// reads the balances) is unknown, and says nothing.
//
//   node scripts/balance_reader_check.mjs      # against ./.harness-build

import { renderWizardServiceSetup } from "../.harness-build/render/wizard.js";

let failures = 0;
let checks = 0;
function check(name, condition, detail = "") {
  checks++;
  if (condition) return;
  failures++;
  console.error(`FAIL  ${name}${detail ? `\n      ${detail}` : ""}`);
}

const readers = ["earnfm", "honeygain", "repocket"];
const service = (slug, name) => ({slug, name, status: "active", website: "https://example.test", docker: {env: []}});
const card = (svc, list) => renderWizardServiceSetup(svc, {}, "host", null, null, null, null, null, null, null, false, null, null, undefined, null, null, list);

const unread = card(service("proxybase-xyz", "ProxyBase Markets"), readers);
check("a service with no reader says its balance is not tracked", unread.includes("data-no-balance-reader") && unread.includes("ProxyBase Markets"), unread.slice(0, 600));
check("the note comes before the deploy button", unread.indexOf("data-no-balance-reader") < unread.indexOf('data-wizard-action="deploy"'));
check("a service with a reader has no note", !card(service("honeygain", "Honeygain"), readers).includes("data-no-balance-reader"));
check("no list is unknown: no note", !card(service("proxybase-xyz", "ProxyBase Markets"), null).includes("data-no-balance-reader"));
check("an older caller without the argument: no note", !renderWizardServiceSetup(service("proxybase-xyz", "ProxyBase Markets"), {}, "host").includes("data-no-balance-reader"));
check("the name is escaped", !card(service("x", "<img src=x onerror=y>"), readers).includes("<img"));

if (failures) {
  console.error(`balance_reader_check: ${failures} of ${checks} checks failed`);
  process.exit(1);
}
console.log(`balance_reader_check: ${checks} checks passed`);
