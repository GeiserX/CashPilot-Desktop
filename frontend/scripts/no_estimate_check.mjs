#!/usr/bin/env node
// The app never shows the catalog's monthly earnings estimate.
//
// THE RULE: what a service pays changes too often for a fixed "$low-$high /
// month" to stay true, so no screen draws it. The catalog files and the Go
// struct (internal/catalog) keep earnings.monthly_low, monthly_high and per for
// now, and src/wails.d.ts mirrors that struct, so only that file may name them.
// Earnings the user's own nodes report are not this estimate.
//
//   node scripts/no_estimate_check.mjs      # reads ../src, needs no build

import { readdirSync, readFileSync } from "node:fs";
import { join, relative } from "node:path";
import { fileURLToPath } from "node:url";

const SRC = fileURLToPath(new URL("../src", import.meta.url));
// The generated type of the Go struct that keeps the fields.
const ALLOWED = new Set(["wails.d.ts"]);
// monthlyLow / monthlyHigh in any spelling, and the estimate's unit, earnings.per.
const ESTIMATE = /monthly_?(?:low|high)|earnings\??\.per\b|earnings\[\s*["']per["']\s*\]/i;

let failures = 0;
let checks = 0;

function check(name, condition, detail = "") {
  checks++;
  if (condition) return;
  failures++;
  console.error(`FAIL  ${name}${detail ? `\n      ${detail}` : ""}`);
}

function sources(dir) {
  return readdirSync(dir, { withFileTypes: true }).flatMap((entry) => {
    const path = join(dir, entry.name);
    if (entry.isDirectory()) return entry.name === "locales" ? [] : sources(path);
    return /\.(ts|js|mjs|html)$/.test(entry.name) ? [path] : [];
  });
}

// The pattern itself: every form of the estimate, and nothing that is not one.
for (const line of ["e.monthlyLow > 0", "service.earnings.monthlyHigh", "earnings.monthly_low", "svc.earnings?.per", "service.earnings.per", "earnings['per']"]) {
  check(`the guard sees ${line}`, ESTIMATE.test(line));
}
for (const line of ["perNode", "earnings.period", "earnings per day", "service.earnings.notes", "input.earnings.map"]) {
  check(`the guard ignores ${line}`, !ESTIMATE.test(line));
}

const found = [];
for (const path of sources(SRC)) {
  const rel = relative(SRC, path);
  if (ALLOWED.has(rel)) continue;
  readFileSync(path, "utf-8").split("\n").forEach((line, i) => {
    if (ESTIMATE.test(line)) found.push(`src/${rel}:${i + 1}: ${line.trim().slice(0, 120)}`);
  });
}
check("no screen reads the catalog's earnings estimate; it goes stale, so it must not be shown", found.length === 0, found.join("\n      "));

console.log(`${checks - failures}/${checks} no-estimate checks passed`);
if (failures) process.exit(1);
