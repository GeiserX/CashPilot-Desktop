#!/usr/bin/env node
// Browser-free checks on the questions asked before a service is removed.
//
// THE RULE: removing a service never destroys unrecoverable data as a side effect, and
// the question that CAN destroy it says what is lost, by name.
//
// The old dialog said "this deletes the managed container and its Docker volumes" and
// then deleted them. For Mysterium that volume is the node keystore; for Storj it is an
// identity that takes hours of proof-of-work to regenerate and whose loss forfeits the
// held payout balance. One confirm, no backup, gone.
//
//   node scripts/removal_check.mjs      # against ./.harness-build

import { deletableVolumes, deleteDataConfirmText, planHasCritical, removalChoice, removeConfirmText, removedText } from "../.harness-build/render/removal.js";

let failures = 0;
let checks = 0;

function check(name, condition, detail = "") {
  checks++;
  if (condition) return;
  failures++;
  console.error(`FAIL  ${name}${detail ? `\n      ${detail}` : ""}`);
}

function plan(overrides = {}) {
  return {slug: "mysterium", name: "cashpilot-mysterium", volumes: null, binds: null, catalogKnown: true, ...overrides};
}

const keystore = {
  target: "/var/lib/mysterium-node",
  source: "mysterium-data",
  volume: true,
  critical: true,
  holds: "Node identity keystore. Destroying it creates a brand-new identity.",
};

const scratch = {target: "/cache", source: "scratch-data", volume: true, critical: false, holds: ""};

const bigDisk = {target: "/app/config", source: "/Volumes/Storj", volume: false, critical: false, holds: ""};

// --- The first question never promises to delete the data --------------------------

const withData = plan({volumes: [keystore]});
const firstQuestion = removeConfirmText("Mysterium", withData);
check(
  "the remove question says the data stays",
  /stays on this computer/i.test(firstQuestion),
  firstQuestion,
);
check(
  "the remove question does not claim to delete volumes",
  !/delete[^.]*volume/i.test(firstQuestion),
  firstQuestion,
);

// Kept data can be deleted later two ways: docker volume rm, or deploying the service
// again and removing it with its data. The question must not call either the only one,
// and it names the volumes, so the command it gives can be run as written.
check("the remove question does not claim one way is the only way", !/only way/i.test(firstQuestion), firstQuestion);
check(
  "the remove question gives docker volume rm with every volume it keeps",
  removeConfirmText("Mysterium", plan({volumes: [keystore, scratch]})).includes("docker volume rm mysterium-data scratch-data"),
  removeConfirmText("Mysterium", plan({volumes: [keystore, scratch]})),
);
check("the remove question still offers removing it with its data later", /with its data/i.test(firstQuestion), firstQuestion);

// --- A service that runs more than once keeps each copy's own volume too -------------

// Two Traffmonetizer copies with volume_per_copy keep traffmonetizer-data and
// traffmonetizer-data-2. The command names both, and the way back through a redeploy
// says it needs as many copies, or copy 2's volume would never be mounted again.
const twoCopies = plan({slug: "traffmonetizer", volumes: [{target: "/data", source: "traffmonetizer-data", volume: true, critical: false, holds: ""}], copyVolumes: ["traffmonetizer-data-2"]});
const twoCopiesQuestion = removeConfirmText("Traffmonetizer", twoCopies);
check(
  "the remove question of two copies names both copies' volumes",
  twoCopiesQuestion.includes("docker volume rm traffmonetizer-data traffmonetizer-data-2"),
  twoCopiesQuestion,
);
check("the remove question of two copies asks for the same number of copies", /same number of copies/i.test(twoCopiesQuestion), twoCopiesQuestion);
check("a single copy is not told about copies", !/copies/i.test(firstQuestion), firstQuestion);
const twoCopiesData = deleteDataConfirmText("Traffmonetizer", twoCopies);
check("the delete question of two copies lists copy 2's own volume, which goes too", twoCopiesData.includes("traffmonetizer-data-2"), twoCopiesData);
const twoCopiesUnknown = deleteDataConfirmText("Traffmonetizer", {...twoCopies, catalogKnown: false});
check("without the catalog, copy 2's volume is not listed: it stays", !twoCopiesUnknown.includes("traffmonetizer-data-2"), twoCopiesUnknown);
// A catalog entry that renamed its volume: the catalog still knows the service, but the
// removal deletes a copy's volume only when the catalog names it as that copy's own, so
// the old traffmonetizer-data-2 stays and must not be listed as deleted.
const renamed = {...twoCopies, copyVolumesKept: ["traffmonetizer-data-2"]};
const renamedData = deleteDataConfirmText("Traffmonetizer", renamed);
check("a copy volume the delete keeps is not listed as deleted", !renamedData.includes("traffmonetizer-data-2"), renamedData);

// --- The message after a removal says what is really left ----------------------------

const keptBanner = removedText("custom-tau-box", plan({slug: "custom-tau-box", volumes: [{target: "/data", source: "cashpilot-custom-tau-box-data", volume: true, critical: false, holds: ""}]}), false);
check(
  "the banner after keeping the data gives the command with the volume names",
  keptBanner.includes("docker volume rm cashpilot-custom-tau-box-data"),
  keptBanner,
);
check("the banner after keeping the data offers the redeploy too", /set custom-tau-box up again/i.test(keptBanner), keptBanner);
const twoCopiesBanner = removedText("traffmonetizer", twoCopies, false);
check(
  "the banner of two copies names both copies' volumes",
  twoCopiesBanner.includes("docker volume rm traffmonetizer-data traffmonetizer-data-2") && /same number of copies/i.test(twoCopiesBanner),
  twoCopiesBanner,
);
check("the banner after deleting the data says it went", /saved data removed/i.test(removedText("mysterium", withData, true)), removedText("mysterium", withData, true));

// Deleting the data of a service that left the catalog, or whose entry renamed its
// volume, keeps copy 2's volume. The banner names it with the command to delete it,
// and never says all the saved data went.
const delisted = {...twoCopies, catalogKnown: false, copyVolumesKept: ["traffmonetizer-data-2"]};
for (const [label, kept] of [["left the catalog", delisted], ["volume renamed", renamed]]) {
  const banner = removedText("traffmonetizer", kept, true);
  check(`${label}: the banner after deleting the data gives the command for the volume that stayed`, banner.includes("docker volume rm traffmonetizer-data-2"), banner);
  check(`${label}: the banner after deleting the data does not name copy 1's deleted volume as kept`, !banner.includes("traffmonetizer-data "), banner);
  check(`${label}: the banner gives no redeploy advice that cannot delete it`, !/up again/i.test(banner), banner);
}
// Keeping the data of a service that left the catalog: a redeploy is impossible, so the
// banner gives only the command, with every volume.
const delistedKeptBanner = removedText("traffmonetizer", delisted, false);
check("a delisted service's banner names every kept volume", delistedKeptBanner.includes("docker volume rm traffmonetizer-data traffmonetizer-data-2"), delistedKeptBanner);
check("a delisted service's banner gives no redeploy advice", !/up again/i.test(delistedKeptBanner), delistedKeptBanner);
// The catalog renamed the volume: a redeploy mounts the new name, so removing it again
// with its data would still leave the old one. Only the command is given.
const renamedKeptBanner = removedText("traffmonetizer", renamed, false);
check("a renamed volume's banner names every kept volume", renamedKeptBanner.includes("docker volume rm traffmonetizer-data traffmonetizer-data-2"), renamedKeptBanner);
check("a renamed volume's banner gives no redeploy advice", !/up again/i.test(renamedKeptBanner), renamedKeptBanner);

// A routed service has no container of its own, and its removal keeps its volumes
// whatever is answered (docs/proxies.md): no redeploy advice, since that cannot delete
// them, and no promise that something was deleted.
const routed = plan({slug: "urnetwork", routed: true});
const routedQuestion = removeConfirmText("URnetwork", routed);
const routedBanner = removedText("urnetwork", routed, false);
check("the remove question of a routed service says its volumes stay", /never deletes its volumes/i.test(routedQuestion), routedQuestion);
check("the remove question of a routed service gives no redeploy advice", !/set the service up again/i.test(routedQuestion), routedQuestion);
check("a routed service is not told nothing is stored", !/nothing else is stored/i.test(routedQuestion), routedQuestion);
check("a routed service gets no second question", deleteDataConfirmText("URnetwork", routed) === null);
check("the banner of a routed service says its volumes stay", /never deletes its volumes/i.test(routedBanner) && routedBanner.includes("docker volume ls"), routedBanner);
check("the banner of a routed service gives no redeploy advice", !/up again/i.test(routedBanner), routedBanner);

// A routed service has no dashboard row, so its removal is Remove on its copy in Fleet
// (RemoveProxiedCopy). That copy's question and message are the same ones.
const removal = await import("../.harness-build/render/removal.js");
const copyPlan = typeof removal.proxiedCopyPlan === "function" ? removal.proxiedCopyPlan("urnetwork", [{slug: "earnapp"}]) : null;
check("a routed service's proxied copy has a removal plan", copyPlan !== null);
// A service that also has its own row is not removed by removing one of its copies:
// "urnetwork removed" would be false there, so that copy keeps its own short question.
check(
  "a proxied copy of a service with its own row gets no removal plan",
  typeof removal.proxiedCopyPlan === "function" && removal.proxiedCopyPlan("urnetwork", [{slug: "urnetwork"}]) === null,
);
if (copyPlan) {
  const copyQuestion = removeConfirmText("URnetwork", copyPlan);
  const copyBanner = removedText("urnetwork", copyPlan, false);
  check("removing a proxied copy says its volumes stay", /never deletes its volumes/i.test(copyQuestion) && copyQuestion.includes("docker volume ls"), copyQuestion);
  check("removing a proxied copy gives no redeploy advice", !/up again/i.test(copyQuestion), copyQuestion);
  check("the message after removing a proxied copy says its volumes stay", /never deletes its volumes/i.test(copyBanner) && copyBanner.includes("docker volume ls"), copyBanner);
  check("removing a proxied copy asks nothing more", deleteDataConfirmText("URnetwork", copyPlan) === null);
}

// Host folders only: nothing to delete, and nothing to run.
const bindBanner = removedText("storj", plan({slug: "storj", binds: [bigDisk]}), false);
check("the banner of a bind-only service says its folders were not touched", /folders it used/i.test(bindBanner), bindBanner);
check("the banner of a bind-only service gives no command", !/docker volume/i.test(bindBanner), bindBanner);

// Nothing stored: the banner says so and gives no command.
const emptyBanner = removedText("earnfm", plan({slug: "earnfm"}), false);
check("the banner of a service with nothing stored says so", /nothing else was stored/i.test(emptyBanner), emptyBanner);
check("the banner of a service with nothing stored gives no command", !/docker volume/i.test(emptyBanner), emptyBanner);

// No plan could be read: the names are unknown, and the banner says so plainly
// instead of printing a command with no volume in it.
const unknownBanner = removedText("mysterium", null, false);
check("the banner without a plan says the volumes could not be read", /could not read which volumes/i.test(unknownBanner) && unknownBanner.includes("docker volume ls"), unknownBanner);
check("the banner without a plan gives no redeploy advice", !/up again/i.test(unknownBanner), unknownBanner);

// A service with nothing stored gets the short version rather than a promise about
// data it does not have.
const bare = removeConfirmText("EarnFM", plan());
check("a service with no stored data is not told its data survives", !/stays on this computer/i.test(bare), bare);

// A host folder is named, so a user who pointed Storj at a 12 TB disk can see it is
// not in scope.
const withBind = removeConfirmText("Storj", plan({volumes: [keystore], binds: [bigDisk]}));
check("host folders are named in the remove question", withBind.includes("/Volumes/Storj"), withBind);

// --- The second question is separate, and names what is lost ------------------------

const dataQuestion = deleteDataConfirmText("Mysterium", withData);
check("a service with a named volume gets a second question", dataQuestion !== null);
check("the second question names the volume", dataQuestion.includes("mysterium-data"), dataQuestion);
check("the second question names the container path", dataQuestion.includes("/var/lib/mysterium-node"), dataQuestion);
check(
  "the second question repeats what the catalog says is lost",
  dataQuestion.includes("Node identity keystore"),
  dataQuestion,
);
check("the second question says it cannot be recovered", /cannot be recovered/i.test(dataQuestion), dataQuestion);
check("the second question says Cancel keeps the data", /cancel to keep it/i.test(dataQuestion), dataQuestion);

// A service whose data is merely re-downloadable must not be dressed up as
// irreversible: a warning that cries wolf on a cache is a warning nobody reads on a
// keystore.
const scratchQuestion = deleteDataConfirmText("Some Service", plan({volumes: [scratch]}));
check(
  "a non-critical volume is not called unrecoverable",
  !/cannot be recovered/i.test(scratchQuestion),
  scratchQuestion,
);
check("a non-critical volume still names itself", scratchQuestion.includes("scratch-data"), scratchQuestion);

// Nothing deletable means no second question at all: a dialog whose answer changes
// nothing teaches people to click through dialogs.
check("no named volume means no second question", deleteDataConfirmText("EarnFM", plan()) === null);
check(
  "a bind-only service gets no second question",
  deleteDataConfirmText("Storj", plan({binds: [bigDisk]})) === null,
);

// --- planHasCritical drives the extra yes the backend demands -----------------------

check("a critical volume is reported as critical", planHasCritical(withData));
check("a plain volume is not", !planHasCritical(plan({volumes: [scratch]})));
check("a mixed plan is critical", planHasCritical(plan({volumes: [scratch, keystore]})));
check("an empty plan is not critical", !planHasCritical(plan()));

// --- A null slice from Go must not be read as a missing field -----------------------

check("null volumes read as none", deletableVolumes(plan()).length === 0);
check("null binds do not throw", removeConfirmText("EarnFM", plan({volumes: [scratch]})).length > 0);

// --- Keeping the data must not be a dead end -----------------------------------------

// A user who keeps the data has no button anywhere in the app to delete it later: the
// plan and the delete both start from the live container, and it is gone. So the first
// question has to say how it IS done, or the answer is a silent trap.
check(
  "the remove question says how to delete the kept data later",
  /set the service up again and remove it with its data/i.test(firstQuestion),
  firstQuestion,
);
check(
  "a service with nothing stored is not told about deleting data later",
  !/set the service up again/i.test(bare),
  bare,
);

// --- The two answers, turned into what the backend may do ----------------------------

// THE RULE: the extra yes the runtime demands before destroying unrecoverable data is
// only ever given when the user said yes to the question that named that data.

check(
  "keeping the data gives no permission at all",
  removalChoice(withData, false).deleteData === false && removalChoice(withData, false).allowCritical === false,
);
check(
  "deleting unrecoverable data carries the extra yes",
  removalChoice(withData, true).deleteData === true && removalChoice(withData, true).allowCritical === true,
);
// A plan with nothing irreplaceable in it must NOT hand over the critical permission:
// it is the flag that turns off the runtime's last guard, and a delete that never
// needed it would be carrying an unlocked door around.
check(
  "an ordinary volume does not unlock the critical guard",
  removalChoice(plan({volumes: [scratch]}), true).allowCritical === false,
);
check(
  "a plan with no volumes at all does not unlock it either",
  removalChoice(plan(), true).allowCritical === false,
);

if (failures > 0) {
  console.error(`\n${failures} of ${checks} removal checks FAILED`);
  process.exit(1);
}
console.log(`removal_check: ${checks} checks passed`);
