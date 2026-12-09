// Summarises raw/e2b-spike-2026-12-09/ledger.jsonl (+ Go probe results) into sandbox-ledger-summary.json:
// every sandbox id, experiment, create/end timestamps, lifetime, and cost at list price for 2 vCPU / 0.5 GiB.

import fs from "node:fs";
import path from "node:path";
import { RAW_DIR, writeRaw } from "./lib.mjs";

const PER_SEC = 2 * 0.000014 + 0.5 * 0.0000045; // $/s, e2b.dev/pricing 2026-12-09
const lines = fs
	.readFileSync(path.join(RAW_DIR, "ledger.jsonl"), "utf8")
	.trim()
	.split("\n")
	.map(l => JSON.parse(l));
const byId = new Map();
for (const l of lines) {
	if (l.event === "create")
		byId.set(l.sandboxId, {
			sandboxId: l.sandboxId,
			exp: l.exp,
			created: l.t,
			timeoutMs: l.timeoutMs,
		});
	else if (byId.has(l.sandboxId) && !byId.get(l.sandboxId).ended)
		Object.assign(byId.get(l.sandboxId), { ended: l.t, endEvent: l.event, how: l.how ?? l.event });
}
for (const f of fs.readdirSync(RAW_DIR).filter(x => x.startsWith("goprobe-"))) {
	const j = JSON.parse(fs.readFileSync(path.join(RAW_DIR, f), "utf8"));
	byId.set(j.sandboxId, {
		sandboxId: j.sandboxId,
		exp: `go-probe (${f})`,
		lifetimeSecApprox: ((j.firstExecWallMs ?? 0) + (j.createMs ?? 0) + (j.killMs ?? 0)) / 1000,
		ended: "killed (HTTP " + j.killHTTP + ")",
		timeoutMs: 120000,
	});
}
const rows = [...byId.values()].map(r => ({
	...r,
	lifetimeSec:
		r.lifetimeSecApprox ??
		(r.ended && r.created ? (Date.parse(r.ended) - Date.parse(r.created)) / 1000 : null),
}));
const total = rows.reduce((a, r) => a + (r.lifetimeSec ?? 0), 0);
const ev = [];
for (const r of rows)
	if (r.created && r.ended && !r.lifetimeSecApprox)
		ev.push([Date.parse(r.created), 1], [Date.parse(r.ended), -1]);
ev.sort((a, b) => a[0] - b[0] || a[1] - b[1]);
let cur = 0,
	max = 0;
for (const [, d] of ev) max = Math.max(max, (cur += d));
const out = {
	pricePerSandboxSecondUSD: PER_SEC,
	sandboxCount: rows.length,
	totalSandboxSeconds: Math.round(total),
	totalSandboxMinutes: +(total / 60).toFixed(1),
	estimatedSpendUSD: +(total * PER_SEC).toFixed(4),
	maxConcurrentSdkSandboxes: max,
	sandboxes: rows,
};
writeRaw("sandbox-ledger-summary.json", out);
console.log({ ...out, sandboxes: undefined });
