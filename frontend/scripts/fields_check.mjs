#!/usr/bin/env node
// Browser-free checks on the wizard's credential form.
//
// THE RULE: the form asks for every credential the service needs, and the two
// halves of "needs" are not the same list.
//
//   docker.env       what the CONTAINER authenticates with
//   collectorFields  what the EARNINGS COLLECTOR authenticates with
//
// Repocket is the case that proves they differ: the container takes only an API
// key from the dashboard, while the collector signs in to Firebase with the
// account password. When the web catalog renamed the container's keys, the frontend
// kept its own collector table, nobody added an entry, and the form silently stopped
// asking for the account password — so "Collect Earnings" could only ever answer
// "Repocket email and password are required".
//
//   node scripts/fields_check.mjs      # against ./.harness-build

import { fieldMark, serviceFormFields, stripHtml } from "../.harness-build/render/fields.js";

let failures = 0;
let checks = 0;

function check(name, condition, detail = "") {
  checks++;
  if (condition) return;
  failures++;
  console.error(`FAIL  ${name}${detail ? `\n      ${detail}` : ""}`);
}

function service(slug, env) {
  return { slug, docker: { env } };
}

function envVar(key, extra = {}) {
  return { key, label: key, required: true, secret: false, description: key, default: "", ...extra };
}

const [storage] = serviceFormFields(service("storj", [
  envVar("STORAGE", { label: "Storage allocation", default: "1TB" }),
]));
check("Storj's default storage allocation has no asterisk", fieldMark(storage) === "", JSON.stringify(fieldMark(storage)));

const repocket = service("repocket", [
  envVar("RP_API_KEY", { label: "API Key", secret: true }),
]);

const backendFields = {
  repocket: [
    { key: "REPOCKET_EMAIL", label: "Repocket account email", description: "Account email", required: true },
    { key: "REPOCKET_PASSWORD", label: "Repocket account password", description: "Account password", required: true, secret: true },
  ],
};

// ---------------------------------------------------------------------------
// THE RULE.
// ---------------------------------------------------------------------------
const repocketKeys = serviceFormFields(repocket, backendFields).map((f) => f.key);

check(
  "THE RULE: the collector's own credentials get a field even when docker.env names none of them",
  repocketKeys.includes("REPOCKET_EMAIL") && repocketKeys.includes("REPOCKET_PASSWORD"),
  `rendered keys: ${JSON.stringify(repocketKeys)}`,
);

check(
  "the container's own contract is still asked for",
  repocketKeys.includes("RP_API_KEY"),
  `rendered keys: ${JSON.stringify(repocketKeys)}`,
);

check(
  "docker.env comes first, so the deploy fields lead the card",
  repocketKeys.join(",") === "RP_API_KEY,REPOCKET_EMAIL,REPOCKET_PASSWORD",
  `rendered keys: ${JSON.stringify(repocketKeys)}`,
);

check(
  "the account password renders masked",
  serviceFormFields(repocket, backendFields).find((f) => f.key === "REPOCKET_PASSWORD")?.secret === true,
);

// ---------------------------------------------------------------------------
// One key, one input. A collector field that docker.env already declares must not
// produce a second box for the same key: two inputs write the same credential slot,
// and whichever renders last wins, so the user cannot tell which one was saved.
// ---------------------------------------------------------------------------
const grass = service("grass", [envVar("GRASS_ACCESS_TOKEN", { secret: true })]);
const grassKeys = serviceFormFields(grass, {
  grass: [{ key: "GRASS_ACCESS_TOKEN", label: "Grass access token", description: "token", required: true, secret: true }],
}).map((f) => f.key);

check(
  "a key declared by BOTH halves renders exactly one input",
  grassKeys.length === 1 && grassKeys[0] === "GRASS_ACCESS_TOKEN",
  `rendered keys: ${JSON.stringify(grassKeys)}`,
);

check(
  "the surviving duplicate keeps docker.env's deploy metadata (it carries the default)",
  serviceFormFields(
    service("x", [envVar("TOKEN", { default: "cashpilot-{hostname}" })]),
    { x: [{ key: "TOKEN", label: "other", description: "other" }] },
  )[0].default === "cashpilot-{hostname}",
);

// ---------------------------------------------------------------------------
// Degrading safely: no backend map at all (an old state object, a failed refresh)
// must still render the deploy form rather than throwing on the way in.
// ---------------------------------------------------------------------------
check(
  "a missing collectorFields map still renders the docker.env fields",
  serviceFormFields(repocket, null).map((f) => f.key).join(",") === "RP_API_KEY",
);

check(
  "a service with no fields at all renders none",
  serviceFormFields(service("manual", []), {}).length === 0,
);

// ---------------------------------------------------------------------------
// Placeholders come from the catalog, which writes HTML links into descriptions.
// ---------------------------------------------------------------------------
check(
  "a catalog description's markup is stripped before it becomes a placeholder",
  serviceFormFields(service("s", [envVar("K", { description: 'Copy it from <a href="https://x">x</a> now' })]), {})[0]
    .description === "Copy it from x now",
);

check("stripHtml leaves plain text alone", stripHtml("no markup here") === "no markup here");

// ---------------------------------------------------------------------------
// A link's address is often the point of the sentence: Repocket's hint names the
// dashboard the API key is on, and its text says only "repocket.com". Stripping the
// tag must keep the https address as visible text, and nothing else of the tag.
// ---------------------------------------------------------------------------
const dashboardHint = stripHtml('Copy the key from <a href="https://app.repocket.com/dashboard/bandwidth">repocket.com</a>.');
check(
  "a link whose text differs from its address keeps the address as visible text",
  dashboardHint === "Copy the key from repocket.com (https://app.repocket.com/dashboard/bandwidth).",
  dashboardHint,
);
check(
  "a link whose text already is its address shows it once",
  stripHtml('Sign up with <a href=\"https://link.repocket.com/b1zM\">link.repocket.com/b1zM</a>') === "Sign up with link.repocket.com/b1zM",
  stripHtml('Sign up with <a href=\"https://link.repocket.com/b1zM\">link.repocket.com/b1zM</a>'),
);
check(
  "single-quoted hrefs and extra attributes are read too",
  stripHtml("Log in at <a href='https://app.salad.io' target='_blank'>Salad</a>") === "Log in at Salad (https://app.salad.io/)",
  stripHtml("Log in at <a href='https://app.salad.io' target='_blank'>Salad</a>"),
);
check(
  "an &amp; in an href is the & of the address",
  stripHtml('<a href="https://x.example/?a=1&amp;b=2">here</a>') === "here (https://x.example/?a=1&b=2)",
  stripHtml('<a href="https://x.example/?a=1&amp;b=2">here</a>'),
);

// Hostile descriptions. stripHtml returns text, never markup, and only an https
// address is ever shown.
const hostileCases = [
  ['<a href="javascript:alert(1)">click</a>', "click"],
  ['<a href="JaVaScRiPt:alert(1)">click</a>', "click"],
  ['<a href=" javascript:alert(1)">click</a>', "click"],
  ['<a href="data:text/html,<script>alert(1)</script>">click</a>', "click"],
  ['<a href="http://plain.example/">plain</a>', "plain"],
  ['<a href="https://ok.example/" onclick="alert(1)">ok</a>', "ok (https://ok.example/)"],
  ['<a onclick="alert(1)" href="https://ok.example/">ok</a>', "ok (https://ok.example/)"],
  ['<a href="https://x.example/?q=&quot;><script>alert(1)</script>">t</a>', null],
  ['<a href="https://x.example/a\\"b>c">t</a>', null],
  ['<a title="a>b" href="https://x.example/">t<b onmouseover="alert(1)">bold</b></a>', "tbold (https://x.example/)"],
  ['<a href="https://x.example/"><a href="javascript:alert(1)">inner</a></a>', "inner (https://x.example/)"],
  ['<img src=x onerror=alert(1)>text<script>alert(1)</script>', "textalert(1)"],
  ['<a href="https://x.example/">a "quoted" <i>text</i> &lt;tag&gt;</a>', 'a "quoted" text &lt;tag&gt; (https://x.example/)'],
];
for (const [input, expected] of hostileCases) {
  const out = stripHtml(input);
  check(`hostile description ${JSON.stringify(input)}: no tag survives`, !/<\/?[a-zA-Z!]/.test(out) && !/\bon[a-z]+\s*=/i.test(out), out);
  check(`hostile description ${JSON.stringify(input)}: no unsafe scheme is shown`, !/javascript:|data:|http:\/\//i.test(out), out);
  if (expected !== null) check(`hostile description ${JSON.stringify(input)}: the text reads right`, out === expected, out);
}

// A catalog pattern must survive into the field, or the wizard cannot render it.
check(
  "a docker.env pattern reaches the rendered field",
  serviceFormFields(service("s", [envVar("K", { pattern: "[a-f0-9-]+" })]), {})[0].pattern === "[a-f0-9-]+",
);
check(
  "a field without a pattern carries none",
  serviceFormFields(service("s", [envVar("K")]), {})[0].pattern === undefined,
);

console.log(`${checks - failures}/${checks} checks passed`);
if (failures > 0) process.exit(1);
