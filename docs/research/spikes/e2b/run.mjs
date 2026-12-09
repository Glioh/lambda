// Entry point: node run.mjs <exp1-latency|exp2-lifecycle|...>. Reads E2B_API_KEY from env only.

import { killAllLive, loadKey } from "./lib.mjs";

loadKey();
const name = process.argv[2];
if (!name) throw new Error("usage: node run.mjs <experiment>");
try {
	const mod = await import(`./${name}.mjs`);
	await mod.default();
} finally {
	await killAllLive();
}
