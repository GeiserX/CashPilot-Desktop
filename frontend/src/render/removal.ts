// The two questions asked before a service is removed, extracted from main.ts so they
// can be TESTED.
//
// Removing a service used to ask one question — "this deletes the managed container and
// its Docker volumes" — and then delete every named volume the container had. For
// Mysterium that volume is the node's keystore; for Storj it is an identity whose ID is
// proof-of-work bound, takes hours to regenerate, and whose loss forfeits the held
// payout balance. Neither is in a backup anywhere. So the user was one confirm away
// from destroying something no one could get back, and the confirm did not say so.
//
// Now removing the service removes the container and keeps the data. Deleting the data
// is a second question, and it names what is lost, volume by volume, in the words the
// catalog uses.
//
// Pure: takes the plan the backend read off the live container, returns text.

import type { DataMount, RemovalPlan } from "../wails";
import { t } from "./i18n.js"; // .js so the emitted ESM resolves in Node

// mounts is the defensive read of a Go slice, which marshals to null when empty.
function mounts(list: DataMount[] | null | undefined): DataMount[] {
  return list ?? [];
}

/** Named volumes this service keeps, which deleting the data would destroy. */
export function deletableVolumes(plan: RemovalPlan): DataMount[] {
  return mounts(plan.volumes);
}

/**
 * Every named volume a removal that keeps the data leaves on this computer: the
 * service's own, then the ones its copies 2..N mount of their own. Those stay too, so
 * a command to delete kept data that named only the first would leave them behind.
 */
export function keptVolumeNames(plan: RemovalPlan): string[] {
  return [...deletableVolumes(plan).map((volume) => volume.source), ...(plan.copyVolumes ?? [])];
}

/** Whether deleting the data would destroy something that cannot be recovered. */
export function planHasCritical(plan: RemovalPlan): boolean {
  return deletableVolumes(plan).some((volume) => volume.critical);
}

/**
 * The first question: remove the service at all.
 *
 * It states what survives, because that is the fact that changed and the one a user
 * deciding between "remove" and "stop" needs. Host folders are listed by name: a user
 * who pointed Storj at a 12 TB disk should be able to see that CashPilot is not about
 * to go near it.
 */
export function removeConfirmText(serviceName: string, plan: RemovalPlan): string {
  const lines = [t("removal.remove.title", { service: serviceName }), ""];
  if (plan.routed) {
    // No container of its own, and its volumes stay whatever is answered: nothing to
    // ask about, and a redeploy is no way to delete them.
    lines.push(t("removal.remove.routed"));
    return lines.join("\n");
  }
  const kept = keptVolumeNames(plan);
  const binds = mounts(plan.binds);
  if (kept.length === 0 && binds.length === 0) {
    lines.push(t("removal.remove.nothingElse"));
    return lines.join("\n");
  }
  lines.push(t("removal.remove.dataStays"));
  if (kept.length > 0) {
    // Kept data goes later by docker volume rm, or by setting the service up again and
    // removing it with its data; the volume names make the command one to copy. Copy
    // N's own volume is mounted again only by a deploy with N copies.
    const key = plan.copyVolumes?.length ? "removal.remove.askedNextCopies" : "removal.remove.askedNext";
    lines.push("", t(key, { volumes: kept.join(" ") }));
  }
  if (binds.length > 0) {
    lines.push("", t("removal.remove.folders"));
    for (const bind of binds) lines.push(`  ${bind.source}`);
  }
  return lines.join("\n");
}

/**
 * The second question: also delete the saved data.
 *
 * Returns null when the service has no named volume, so the app never asks a question
 * whose answer changes nothing. Cancel keeps the data, which is said out loud: a dialog
 * where the safe choice is the unlabelled one is a trap.
 */
export function deleteDataConfirmText(serviceName: string, plan: RemovalPlan): string | null {
  const volumes = deletableVolumes(plan);
  if (volumes.length === 0) return null;

  const lines = [t("removal.data.title", { service: serviceName }), ""];
  if (planHasCritical(plan)) {
    lines.push(t("removal.data.critical"));
  } else {
    lines.push(t("removal.data.fromScratch"));
  }
  lines.push("", t("removal.data.list"));
  for (const volume of volumes) {
    lines.push(`  ${volume.source} (${volume.target})`);
    if (volume.holds) lines.push(`    ${volume.holds}`);
  }
  // Copies 2..N take their own volumes with them, but only while the catalog still
  // knows the service (Manager.copyVolumesToDelete); otherwise those stay.
  if (plan.catalogKnown) for (const name of plan.copyVolumes ?? []) lines.push(`  ${name}`);
  lines.push("", t("removal.data.cancel"));
  return lines.join("\n");
}

/**
 * The line shown once the service is removed. plan is null when it could not be read,
 * and then the volume names are unknown, which the line says instead of giving a
 * command with nothing to delete in it.
 */
export function removedText(slug: string, plan: RemovalPlan | null, deleteData: boolean): string {
  if (deleteData) return t("main.service.removedWithData", { slug });
  if (!plan) return t("main.service.removedDataUnknown", { slug });
  if (plan.routed) return t("main.service.removedRouted", { slug });
  const kept = keptVolumeNames(plan);
  if (kept.length > 0) {
    const key = plan.copyVolumes?.length ? "main.service.removedKeptDataCopies" : "main.service.removedKeptData";
    return t(key, { slug, volumes: kept.join(" ") });
  }
  if (mounts(plan.binds).length > 0) return t("main.service.removedFoldersKept", { slug });
  return t("main.service.removedNothingKept", { slug });
}

/** How far the user agreed to go. */
export type RemovalChoice = { deleteData: boolean; allowCritical: boolean };

/**
 * The two answers, turned into what the backend is allowed to do.
 *
 * Deleting data the catalog marks unrecoverable takes an extra yes that the runtime
 * checks for separately, and that yes is what the second question already asked for:
 * it names every volume and quotes what each one holds, so a user who says yes to it
 * has been told exactly what is lost. A third dialog on top would add no information,
 * and a dialog that adds no information is one people learn to click through.
 *
 * Saying no to the second question withdraws the permission entirely, which is why
 * allowCritical can never be true on its own.
 */
export function removalChoice(plan: RemovalPlan, deleteData: boolean): RemovalChoice {
  return {deleteData, allowCritical: deleteData && planHasCritical(plan)};
}
