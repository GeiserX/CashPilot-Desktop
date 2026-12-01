import assert from "node:assert/strict";
import { renderIncomeExport, incomeExportCurrencies } from "../.harness-build/render/income_export.js";
import { setLocale } from "../.harness-build/render/i18n.js";

setLocale("en");

// Currencies always include USD, stay sorted, and deduplicate.
{
  const list = incomeExportCurrencies(["GBP", "EUR", "USD", "EUR"]);
  assert.deepEqual(list, ["USD", "EUR", "GBP"]);
}

// Renders form controls, accounting-basis note, retention warning, and preset buttons.
{
  const html = renderIncomeExport({
    today: "2026-03-10",
    fiatCurrencies: ["EUR", "USD"],
    displayCurrency: "EUR",
  });
  assert.match(html, /class="income-export"/);
  assert.match(html, /data-income-range="this"/);
  assert.match(html, /data-income-range="last"/);
  assert.match(html, /name="start"/);
  assert.match(html, /name="end"/);
  assert.match(html, /max="2026-03-10"/);
  assert.match(html, /<option value="EUR" selected>EUR<\/option>/);
  assert.match(html, /<option value="USD">USD<\/option>/);
  assert.match(html, /data-url="https:\/\/geiserx\.github\.io\/CashPilot\/income-export\/#choose-an-accounting-basis"/);
}

// Falls back to USD when display currency is not in the fiat list.
{
  const html = renderIncomeExport({
    today: "2026-03-10",
    fiatCurrencies: ["EUR"],
    displayCurrency: "BTC",
  });
  assert.match(html, /<option value="USD" selected>USD<\/option>/);
}

console.log("income_export_check: ok");
