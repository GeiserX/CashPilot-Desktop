// Read the deployments and the state again, then draw: what an action on a
// service does when it finishes.
import { RefreshDeployments } from "../../wailsjs/go/main/App";
import { loadAppState, render } from "./hooks";
import { state } from "./store";

export async function refreshState() {
  if (!state) return;
  // The backend reads the runtime again; the full read after it carries each
  // deployment's live status. This answer is older than that read, so it never
  // replaces it: a recovered service was drawn as still restarting.
  await RefreshDeployments().catch(() => undefined);
  await loadAppState();
  render();
}
