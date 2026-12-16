// The Join my CashPilot form, on the first-run screen and in Settings.
import { JoinCashPilot } from "../../wailsjs/go/main/App";
import { t } from "../render/i18n";
import { renderJoinOutcome } from "../render/mode";
import type { JoinResult } from "../wails";
import { loadAppState } from "./hooks";
import { showErrorToast } from "./toast";

// The join form, on the first run and in Settings: one live heartbeat, then the
// outcome under the form. A failure keeps what the user pasted; a success clears
// the fields, which hold the key, and offers Continue.
export function wireJoinForm(scope: ParentNode, onBack: () => void, onContinue: () => void | Promise<void>) {
  const form = scope.querySelector<HTMLFormElement>("#join-form");
  if (!form) return;
  scope.querySelector<HTMLButtonElement>("#join-back")?.addEventListener("click", onBack);
  form.addEventListener("submit", async (event) => {
    event.preventDefault();
    const connect = form.querySelector<HTMLButtonElement>("#join-connect")!;
    const out = form.querySelector<HTMLElement>("#join-result")!;
    const field = (name: string) => form.querySelector<HTMLInputElement | HTMLTextAreaElement>(`[name=${name}]`)!;
    connect.disabled = true;
    connect.textContent = t("main.join.connecting");
    let result: JoinResult;
    try {
      result = await JoinCashPilot({block: field("block").value, url: field("url").value, key: field("key").value});
    } catch (error) {
      showErrorToast({scope: "mode", error: String(error)});
      connect.disabled = false;
      connect.textContent = t("main.join.connect");
      return;
    }
    out.innerHTML = renderJoinOutcome(result);
    if (!result.ok) {
      connect.disabled = false;
      connect.textContent = t("main.join.connect");
      return;
    }
    field("block").value = "";
    field("key").value = "";
    // Joined now: every screen must read the joined state (no local Collect, the
    // server's pairing), whatever the owner opens next, not only after Continue.
    loadAppState().catch((error) => showErrorToast({scope: "mode", error: String(error)}));
    connect.closest(".gate-actions")?.remove();
    out.querySelector<HTMLButtonElement>("#join-continue")?.addEventListener("click", () => void onContinue());
  });
}
