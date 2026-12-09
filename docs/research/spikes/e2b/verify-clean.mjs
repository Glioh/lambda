// Final check: list running + paused sandboxes via the API; fail if any exist. Prints IDs only.

import { Sandbox } from "e2b";
import { loadKey, writeRaw } from "./lib.mjs";

loadKey();
const found = [];
for (const state of [["running", "paused"]]) {
	const p = Sandbox.list({ query: { state: state } });
	while (p.hasNext)
		found.push(...(await p.nextItems()).map(s => ({ id: s.sandboxId, state: s.state })));
}
const snaps = [];
const sp = Sandbox.listSnapshots();
while (sp.hasNext) snaps.push(...(await sp.nextItems()).map(s => s.snapshotId ?? s.id));
const res = {
	checkedAt: new Date().toISOString(),
	runningOrPausedSandboxes: found,
	persistedSnapshots: snaps,
};
writeRaw("final-list-check.json", res);
console.log(JSON.stringify(res));
process.exit(found.length ? 1 : 0);
