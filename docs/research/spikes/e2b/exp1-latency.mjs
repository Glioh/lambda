// Cold create -> first exec, warm exec, kill; N=12 sequential sandboxes, 10 warm execs each.

import { createSbx, killSbx, now, sh, stats, writeRaw } from "./lib.mjs";

export default async function () {
	const N = 12;
	const create = [],
		first = [],
		warm = [],
		killMs = [],
		cold = [];
	for (let i = 0; i < N; i++) {
		const t0 = now();
		const sbx = await createSbx("exp1-latency", { timeoutMs: 60_000 });
		create.push(sbx.__createMs);
		const t1 = now();
		await sh(sbx, "true");
		first.push(now() - t1);
		cold.push(now() - t0);
		for (let j = 0; j < 10; j++) {
			const t = now();
			await sh(sbx, "true");
			warm.push(now() - t);
		}
		killMs.push(await killSbx(sbx, "exp1-latency"));
	}
	const out = {
		N,
		createMs: stats(create),
		firstExecMs: stats(first),
		createToFirstExecMs: stats(cold),
		warmExecMs: stats(warm),
		killMs: stats(killMs),
	};
	writeRaw("exp1-latency.json", out);
	console.log(JSON.stringify(out, (k, v) => (k === "samples" ? undefined : v), 1));
}
