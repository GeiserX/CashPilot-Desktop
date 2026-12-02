// What every screen shares: the state Go last sent, and the screen on show.
//
// Both are exported as live bindings, so a screen reads `state` and always sees
// the newest one. Only the setters write them. A screen never keeps its own copy
// of the state: it reads this one each time it draws.
import type { AppState } from "../wails";

export type View = "dashboard" | "wizard" | "catalog" | "settings" | "fleet" | "activity" | "import" | "runtime" | "security";

export let state: AppState | null = null;

export function setState(next: AppState | null) {
  state = next;
}

export let activeView: View = "dashboard";

export function setActiveView(next: View) {
  activeView = next;
}
