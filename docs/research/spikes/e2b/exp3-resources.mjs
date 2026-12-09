// Resource enforcement inside the default 2 vCPU / 512 MiB / ~22 GB-disk sandbox: memory hog,
// fork bomb (bounded), CPU spin, disk fill. After each, probe sandbox responsiveness and the host-side API.

import { createSbx, killSbx, now, Sandbox, sh, sleep, writeRaw } from "./lib.mjs";

const out = {};
const rec = (k, v) => {
	out[k] = v;
	console.log(k, JSON.stringify(v).slice(0, 900));
};

async function apiProbe(id) {
	const t = now();
	const info = await Sandbox.getInfo(id).then(
		i => i.state,
		e => `err:${e.name}`,
	);
	return { state: info, apiMs: Math.round(now() - t) };
}
async function respond(sbx) {
	const t = now();
	const r = await sh(sbx, "echo ok", { timeoutMs: 15_000 });
	return { ok: r.stdout.trim() === "ok", ms: Math.round(now() - t), error: r.error };
}

async function withSbx(name, fn) {
	const sbx = await createSbx(`exp3-${name}`, { timeoutMs: 180_000 });
	try {
		await fn(sbx);
	} catch (e) {
		rec(`${name}_ERROR`, `${e.name}: ${e.message}`);
	} finally {
		const ms = await killSbx(sbx, `exp3-${name}`);
		rec(`${name}_killMs`, Math.round(ms));
	}
}

export default async function () {
	await withSbx("observed", async sbx => {
		const r = await sh(
			sbx,
			"nproc; grep -E 'MemTotal|MemAvailable' /proc/meminfo; df -B1 / | tail -1; ulimit -a | grep -E 'processes|open files'; cat /sys/fs/cgroup/memory.max 2>/dev/null; cat /sys/fs/cgroup/pids.max 2>/dev/null; cat /proc/sys/kernel/pid_max; swapon --show; echo swapdone",
		);
		const info = await sbx.getInfo();
		rec("observedResources", {
			cfg: { cpuCount: info.cpuCount, memoryMB: info.memoryMB },
			probe: r.stdout,
		});
	});

	await withSbx("memhog", async sbx => {
		const t = now();
		const r = await sh(
			sbx,
			`python3 -c "
import sys
b=[]
try:
    for i in range(64):
        b.append(bytearray(64*1024*1024));
        for j in range(0,len(b[-1]),4096): b[-1][j]=1
        print('allocated MiB', (i+1)*64, flush=True)
except MemoryError:
    print('MemoryError')
" 2>&1 | tail -3; echo "exit=$?"`,
			{ timeoutMs: 60_000 },
		);
		rec("memhog", {
			wallMs: Math.round(now() - t),
			result: r,
			after: await respond(sbx),
			api: await apiProbe(sbx.sandboxId),
			dmesgOOM: (
				await sh(sbx, "dmesg 2>/dev/null | grep -ci 'out of memory\\|oom' ; true")
			).stdout.trim(),
		});
	});

	await withSbx("forkbomb", async sbx => {
		// Bounded fork bomb: cannot recurse for more than 20 s (timeout kills the process group).
		const t = now();
		const r = await sh(
			sbx,
			`timeout -s KILL 20 bash -c ':(){ :|:& };:' 2>&1 | tail -2; echo finished`,
			{ timeoutMs: 40_000 },
		);
		const resp = await respond(sbx);
		const left = (await sh(sbx, "ps -e --no-headers | wc -l", { timeoutMs: 20_000 })).stdout.trim();
		rec("forkbomb", {
			wallMs: Math.round(now() - t),
			result: r,
			afterResponsive: resp,
			processesLeftAfter20s: left,
			api: await apiProbe(sbx.sandboxId),
		});
	});

	await withSbx("cpuspin", async sbx => {
		const spin = await sbx.commands.run(
			`sh -c 'for i in 1 2 3 4; do (timeout 15 sh -c "while :; do :; done" &) ; done; sleep 16'`,
			{ background: true },
		);
		await sleep(5000);
		const resp = await respond(sbx); // is the control plane still responsive under 4 spinners on 2 vCPU?
		const load = (await sh(sbx, "cat /proc/loadavg")).stdout.trim();
		const api = await apiProbe(sbx.sandboxId);
		await spin.wait().catch(() => {});
		rec("cpuspin", { spinners: 4, vcpus: 2, responsiveDuringSpin: resp, loadavg: load, api });
	});

	await withSbx("diskfill", async sbx => {
		const t = now();
		const r = await sh(
			sbx,
			`dd if=/dev/zero of=/tmp/fill bs=1M count=40000 status=none 2>&1 | tail -2; df -B1 / | tail -1; ls -l /tmp/fill | awk '{print $5}'`,
			{ timeoutMs: 150_000 },
		);
		const resp = await respond(sbx);
		rec("diskfill", {
			wallMs: Math.round(now() - t),
			result: r,
			afterResponsive: resp,
			api: await apiProbe(sbx.sandboxId),
		});
	});
	writeRaw("exp3-resources.json", out);
}
