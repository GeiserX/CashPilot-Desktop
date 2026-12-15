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
import { renderServicesTable } from "../.harness-build/render/services.js";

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

// The Collect button on a service with no reader could never work: the backend
// refuses it (CollectService). The card and the dashboard rows hide it then, and
// keep it when the backend sends no list (an older backend, or a joined Desktop).
const collectButton = 'data-wizard-action="collect"';
check("the setup card of a service with no reader has no Collect", !unread.includes(collectButton), unread);
check("the setup card of a service with a reader keeps Collect", card(service("honeygain", "Honeygain"), readers).includes(collectButton));
check("no list on the setup card: Collect stays", card(service("proxybase-xyz", "ProxyBase Markets"), null).includes(collectButton));
check("an older caller of the setup card: Collect stays", renderWizardServiceSetup(service("proxybase-xyz", "ProxyBase Markets"), {}, "host").includes(collectButton));
const pool = {...service("supportxmr", "SupportXMR"), collector: {accrual: "pool"}};
check("a pool with a reader keeps Check pool balance", card(pool, ["supportxmr"]).includes(collectButton));

const deployment = (slug) => ({slug, name: slug, image: `${slug}:1`, status: "running", cpuPercent: 0, memoryMb: 0, runtime: "docker"});
const table = (list) => renderServicesTable({
  services: [service("proxybase-xyz", "ProxyBase Markets"), service("honeygain", "Honeygain"), service("golem", "Golem")],
  deployments: [deployment("proxybase-xyz"), deployment("honeygain")],
  // golem runs elsewhere and kept a balance read before.
  earnings: [{platform: "golem", balance: 4.2, currency: "USD"}],
  displayCurrency: "USD",
  balanceReaders: list,
});
const collectRow = (html, slug) => html.includes(`data-row-action="collect" data-slug="${slug}"`);
const withList = table(readers);
check("a deployed service with no reader has no Collect in its row", !collectRow(withList, "proxybase-xyz"), withList);
check("a deployed service with a reader keeps Collect in its row", collectRow(withList, "honeygain"));
check("a service elsewhere with no reader has no Collect in its row", !collectRow(withList, "golem"));
check("its other row actions stay", withList.includes('data-row-action="logs" data-slug="proxybase-xyz"'));
const noList = table(null);
check("no list in the table: every Collect stays", ["proxybase-xyz", "honeygain", "golem"].every((slug) => collectRow(noList, slug)), noList);
const unset = table(undefined);
check("an older caller of the table: every Collect stays", ["proxybase-xyz", "honeygain", "golem"].every((slug) => collectRow(unset, slug)));

if (failures) {
  console.error(`balance_reader_check: ${failures} of ${checks} checks failed`);
  process.exit(1);
}
console.log(`balance_reader_check: ${checks} checks passed`);
