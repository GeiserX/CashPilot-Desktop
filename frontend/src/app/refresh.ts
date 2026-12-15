// Read the deployments and the state again, then draw: what an action on a
// service does when it finishes.
import { RefreshDeployments } from "../../wailsjs/go/main/App";
import { loadAppState, render } from "./hooks";
import { setState, state } from "./store";

export async function refreshState(manual = false) {
  if (!state) return;
  const deployments = await RefreshDeployments().catch((error) => {
    // An automatic redraw can use cached rows. An explicit Refresh needs an answer.
    if (manual) throw error;
    return state?.deployments || [];
  });
  await loadAppState();
  setState({...state, deployments});
  render();
}
