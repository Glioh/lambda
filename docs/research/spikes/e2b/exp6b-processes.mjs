// Redo of the many-processes fan-out: children are detached (no inherited stdout) so the command returns.

import { createSbx, killSbx, now, sh, writeRaw } from "./lib.mjs";

export default async function () {
	const sbx = await createSbx("exp6b-processes", { timeoutMs: 120_000 });
	const out = {};
	try {
		for (const n of [300, 1500, 3000]) {
			const t = now();
			const r = await sh(
				sbx,
				`for i in $(seq 1 ${n}); do (sleep 60 >/dev/null 2>&1 &) ; done 2>/tmp/err.txt; sleep 1; echo started=$(pgrep -x sleep | wc -l) errlines=$(wc -l < /tmp/err.txt) head=$(head -c 120 /tmp/err.txt)`,
				{ timeoutMs: 60_000 },
			);
			const resp = await sh(sbx, "echo ok", { timeoutMs: 20_000 });
			out[`spawn${n}`] = {
				wallMs: Math.round(now() - t),
				result: r.stdout.trim(),
				error: r.error,
				controlPlaneResponsiveAfter: resp.stdout.trim() === "ok",
			};
			console.log(`spawn${n}`, JSON.stringify(out[`spawn${n}`]));
			await sh(sbx, "pkill -x sleep");
		}
		out.userLimits = (
			await sh(
				sbx,
				"ulimit -u; cat /sys/fs/cgroup/pids.max 2>/dev/null; cat /proc/sys/kernel/threads-max",
			)
		).stdout.trim();
	} finally {
		await killSbx(sbx, "exp6b-processes");
	}
	writeRaw("exp6b-processes.json", out);
}
