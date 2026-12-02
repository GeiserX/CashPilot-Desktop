// Read the deployments and the state again, then draw: what an action on a
// service does when it finishes.
import { RefreshDeployments } from "../../wailsjs/go/main/App";
import { loadAppState, render } from "./hooks";
import { setState, state } from "./store";

export async function refreshState() {
  if (!state) return;
  const deployments = await RefreshDeployments().catch(() => state?.deployments || []);
  await loadAppState();
  setState({...state, deployments});
  render();
}
