#!/usr/bin/env node
// Browser-free checks on the newer-release note (render/release_notice.ts).
// The note says which version is out, links to its release page, closes with ×,
// and is never a modal. With nothing to show it draws nothing at all.
//
//   node scripts/release_notice_check.mjs      # against ./.harness-build

import { renderReleaseNotice } from "../.harness-build/render/release_notice.js";
import { setLocale } from "../.harness-build/render/i18n.js";

let failures = 0;
let checks = 0;

function check(name, condition, detail = "") {
  checks++;
  if (condition) return;
  failures++;
  console.error(`FAIL  ${name}${detail ? `\n      ${detail}` : ""}`);
}

const url = "https://github.com/GeiserX/CashPilot-Desktop/releases/tag/v2.4.0";

check("null draws nothing", renderReleaseNotice(null) === "");
check("undefined draws nothing", renderReleaseNotice(undefined) === "");
check("no version draws nothing", renderReleaseNotice({version: "", url}) === "");
check("no url draws nothing", renderReleaseNotice({version: "2.4.0", url: ""}) === "");

const html = renderReleaseNotice({version: "2.4.0", url});
check("names the version", html.includes("CashPilotClub Desktop 2.4.0 is out"), html);
check("links to the release page", html.includes(`data-url="${url}"`), html);
check("says what's new", html.includes("what&#39;s new") || html.includes("what's new"), html);
check("has a close button for that version", /data-release-dismiss="2\.4\.0"/.test(html), html);
check("the close button is labelled", /aria-label="Dismiss"/.test(html), html);
check("is a status, not an alert", html.includes('role="status"') && !html.includes('role="alert"'), html);
check("is never a modal", !/<dialog|modal|aria-modal/i.test(html), html);

const hostile = renderReleaseNotice({version: '2.4.0"><script>x</script>', url: 'https://x/"><img src=x onerror=y>'});
check("escapes the version", !hostile.includes("<script>"), hostile);
check("escapes the url", !hostile.includes("<img"), hostile);

setLocale("es", {});
check("a locale without the strings falls back to English", renderReleaseNotice({version: "2.4.0", url}).includes("CashPilotClub Desktop 2.4.0 is out"));
setLocale("en", {});

if (failures) {
  console.error(`release_notice_check: ${failures} of ${checks} checks failed`);
  process.exit(1);
}
console.log(`release_notice_check: ${checks} checks passed`);
