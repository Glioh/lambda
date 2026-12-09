// Lifecycle: timeout enforcement, kill->unreachable, reconnect after kill, command cancel,
// SDK command-timeout semantics, client disconnect, orphan after client crash, pause/snapshot.

import { spawn } from "node:child_process";
import { createSbx, killSbx, ledger, noteSandboxEnded, now, Sandbox, sh, sleep, writeRaw, } from "./lib.mjs";

const out = {};
const rec = (k, v) => {
	out[k] = v;
	console.log(k, JSON.stringify(v));
};

async function pollUntil(fn, maxMs, stepMs = 500) {
	const t0 = now();
	while (now() - t0 < maxMs) {
		if (await fn()) return now() - t0;
		await sleep(stepMs);
	}
	return null;
}

async function timeoutEnforcement() {
	const sbx = await createSbx("exp2-timeout", { timeoutMs: 15_000 });
	const info = await sbx.getInfo();
	const t0 = Date.now();
	const endAt = new Date(info.endAt).getTime();
	let diedAtMs = null;
	while (Date.now() - t0 < 60_000) {
		const running = await Sandbox.getInfo(sbx.sandboxId).then(
			i => i.state === "running",
			() => false,
		);
		if (!running) {
			diedAtMs = Date.now();
			break;
		}
		await sleep(500);
	}
	const reach = await sh(sbx, "true");
	noteSandboxEnded(sbx, "timeout");
	rec("timeout", {
		configuredMs: 15000,
		startedToEndAtMs: endAt - new Date(info.startedAt).getTime(),
		observedDeadAfterCreateMs: diedAtMs ? diedAtMs - new Date(info.startedAt).getTime() : null,
		deadVsEndAtMs: diedAtMs ? diedAtMs - endAt : null,
		execAfterTimeout: reach,
	});
}

async function killAndReconnect() {
	const sbx = await createSbx("exp2-kill", { timeoutMs: 60_000 });
	await sh(sbx, "true");
	const id = sbx.sandboxId;
	const tk = now();
	await sbx.kill();
	const killReturnMs = now() - tk;
	ledger("kill", { sandboxId: id, exp: "exp2-kill" });
	// time until exec fails and until info says gone
	const execFailMs = await pollUntil(
		async () => (await sh(sbx, "true", { timeoutMs: 3000 })).error != null,
		10_000,
		50,
	);
	const secondKill = await Sandbox.kill(id).catch(e => `err:${e.name}`);
	let reconnect;
	try {
		await Sandbox.connect(id);
		reconnect = "connected";
	} catch (e) {
		reconnect = `${e.name}: ${e.message}`;
	}
	const infoAfter = await Sandbox.getInfo(id).then(
		i => i.state,
		e => `err:${e.name}`,
	);
	const listed = [];
	const p = Sandbox.list();
	while (p.hasNext) listed.push(...(await p.nextItems()).map(s => s.sandboxId));
	rec("killReconnect", {
		killReturnMs,
		execUnreachableAfterKillReturnMs: execFailMs,
		secondKillResult: secondKill,
		reconnectAfterKill: reconnect,
		infoAfter,
		inRunningList: listed.includes(id),
	});
}

async function cancelAndTimeouts() {
	const sbx = await createSbx("exp2-cancel", { timeoutMs: 120_000 });
	const procs = async () =>
		(await sbx.commands.list()).map(p => `${p.pid}:${p.cmd} ${p.args.join(" ")}`);
	// (1) cancel background command with handle.kill()
	const h = await sbx.commands.run("sleep 300", { background: true });
	await sleep(500);
	const before = (await sh(sbx, `pgrep -f "sleep 300" | wc -l`)).stdout.trim();
	const tc = now();
	const killed = await h.kill();
	let goneMs = await pollUntil(
		async () => (await sh(sbx, `pgrep -x sleep | wc -l`)).stdout.trim() === "0",
		10_000,
		50,
	);
	rec("cancelBackground", {
		pgrepBefore: before,
		killReturned: killed,
		killToProcessGoneMs: goneMs,
		wallMs: now() - tc,
	});
	// (2) SDK per-command timeout: does the process survive the client-side timeout?
	const t2 = now();
	let err;
	try {
		await sbx.commands.run("sleep 200", { timeoutMs: 2000 });
	} catch (e) {
		err = `${e.name}: ${e.message}`;
	}
	const rejectedAfterMs = now() - t2;
	await sleep(1000);
	const survivors = (await sh(sbx, `pgrep -x sleep | wc -l`)).stdout.trim();
	rec("sdkCommandTimeout", { rejectedAfterMs, err, sleepProcessesStillRunningAfter: survivors });
	await sh(sbx, "pkill -x sleep");
	// (3) AbortSignal on a foreground command
	const ac = new AbortController();
	setTimeout(() => ac.abort(), 1500);
	const t3 = now();
	let err3;
	try {
		await sbx.commands.run("sleep 200", { signal: ac.signal, timeoutMs: 60_000 });
	} catch (e) {
		err3 = `${e.name}: ${e.message}`;
	}
	const abortMs = now() - t3;
	await sleep(1000);
	rec("abortSignal", {
		rejectedAfterMs: abortMs,
		err: err3,
		sleepProcessesStillRunningAfter: (await sh(sbx, `pgrep -x sleep | wc -l`)).stdout.trim(),
	});
	await sh(sbx, "pkill -x sleep");
	// (4) disconnect while a background job runs: drop handle, new connection sees it?
	const hb = await sbx.commands.run("sh -c 'while true; do date +%s >> /tmp/hb; sleep 1; done'", {
		background: true,
	});
	await sleep(2500);
	await hb.disconnect();
	const sbx2 = await Sandbox.connect(sbx.sandboxId);
	const n1 = (await sh(sbx2, "wc -l < /tmp/hb")).stdout.trim();
	await sleep(3000);
	const n2 = (await sh(sbx2, "wc -l < /tmp/hb")).stdout.trim();
	rec("clientDisconnectBackgroundProcess", {
		heartbeatLinesAfterDisconnect: n1,
		threeSecondsLater: n2,
		stillRunning: Number(n2) > Number(n1),
		listed: await procs(),
	});
	await killSbx(sbx, "exp2-cancel");
}

async function orphanAfterCrash() {
	// A child process creates a sandbox (timeout 25 s), prints its id, then is SIGKILLed with no teardown.
	const code = `
import { Sandbox } from "e2b";
const s = await Sandbox.create("base", { timeoutMs: 25000, metadata: { spike: "ah0.3", exp: "exp2-orphan" } });
await s.commands.run("sleep 600", { background: true });
console.log("ID=" + s.sandboxId);
setInterval(() => {}, 1000);
`;
	const child = spawn(process.execPath, ["--input-type=module", "-e", code], {
		cwd: import.meta.dirname,
		env: process.env,
		stdio: ["ignore", "pipe", "inherit"],
	});
	const id = await new Promise((res, rej) => {
		let buf = "";
		child.stdout.on("data", d => {
			buf += d;
			const m = /ID=(\S+)/.exec(buf);
			if (m) res(m[1]);
		});
		child.on("exit", () => rej(new Error("child exited early")));
	});
	ledger("create", {
		sandboxId: id,
		exp: "exp2-orphan",
		timeoutMs: 25000,
		note: "created by child process",
	});
	const created = Date.now();
	await sleep(2000);
	child.kill("SIGKILL"); // crash: no teardown
	const crashedAt = Date.now();
	const stateAfterCrash = await Sandbox.getInfo(id).then(i => i.state);
	let deadAt = null;
	while (Date.now() - created < 60_000) {
		const st = await Sandbox.getInfo(id).then(
			i => i.state,
			() => "gone",
		);
		if (st !== "running") {
			deadAt = Date.now();
			break;
		}
		await sleep(500);
	}
	ledger("ended", {
		sandboxId: id,
		how: "timeout-after-client-crash",
		lifetimeMs: deadAt ? deadAt - created : null,
	});
	rec("orphanAfterClientCrash", {
		configuredMs: 25000,
		stateRightAfterCrash: stateAfterCrash,
		deadAfterCreateMs: deadAt ? deadAt - created : null,
		deadAfterCrashMs: deadAt ? deadAt - crashedAt : null,
	});
}

async function pauseSnapshot() {
	const sbx = await createSbx("exp2-pause", { timeoutMs: 180_000 });
	const id = sbx.sandboxId;
	await sh(sbx, `echo marker > /tmp/m.txt`);
	const h = await sbx.commands.run(
		"sh -c 'i=0; while true; do i=$((i+1)); echo $i > /tmp/counter; sleep 1; done'",
		{ background: true },
	);
	await sleep(2000);
	const before = (await sh(sbx, "cat /tmp/counter")).stdout.trim();
	const pid = h.pid;
	let pauseRes, resumeRes, after, pidAlive, c2;
	const t0 = now();
	try {
		pauseRes = await sbx.pause();
	} catch (e) {
		pauseRes = `err ${e.name}: ${e.message}`;
	}
	const pauseMs = now() - t0;
	const stateAfterPause = await Sandbox.getInfo(id).then(
		i => i.state,
		e => `err:${e.name}`,
	);
	let resumedMs = null;
	if (stateAfterPause === "paused") {
		const t1 = now();
		try {
			const r = await Sandbox.connect(id, { timeoutMs: 120_000 });
			resumedMs = now() - t1;
			resumeRes = "resumed";
			after = (await sh(r, "cat /tmp/counter; cat /tmp/m.txt")).stdout.trim();
			await sleep(2500);
			c2 = (await sh(r, "cat /tmp/counter")).stdout.trim();
			pidAlive = (await sh(r, `kill -0 ${pid} && echo alive || echo dead`)).stdout.trim();
		} catch (e) {
			resumeRes = `err ${e.name}: ${e.message}`;
		}
	}
	rec("pauseResume", {
		pauseResult: pauseRes,
		pauseMs,
		stateAfterPause,
		resumedMs,
		resumeRes,
		counterBefore: before,
		afterResume: after,
		counterLater: c2,
		pidAliveAfterResume: pidAlive,
		note: "default SDK pause mode = full (memory) snapshot",
	});
	// snapshot API
	let snap;
	try {
		const s2 = await Sandbox.connect(id).catch(() => null);
		if (s2) {
			const t2 = now();
			const info = await s2.createSnapshot({ name: undefined });
			snap = { ms: now() - t2, snapshotId: info.snapshotId ?? info.id ?? Object.keys(info) };
			await Sandbox.deleteSnapshot(info.snapshotId ?? info.id).catch(
				e => (snap.deleteErr = e.message),
			);
		}
	} catch (e) {
		snap = `err ${e.name}: ${e.message}`;
	}
	rec("createSnapshot", snap ?? "not attempted");
	await Sandbox.kill(id).catch(() => {});
	ledger("kill", { sandboxId: id, exp: "exp2-pause" });
	const stAfterKill = await Sandbox.getInfo(id).then(
		i => i.state,
		e => `err:${e.name}`,
	);
	rec("killPaused", { stateAfterKill: stAfterKill });
	void h;
}

export default async function () {
	const step = process.argv[3];
	const steps = {
		timeoutEnforcement,
		killAndReconnect,
		cancelAndTimeouts,
		orphanAfterCrash,
		pauseSnapshot,
	};
	for (const [name, fn] of Object.entries(steps)) {
		if (step && step !== name) continue;
		try {
			await fn();
		} catch (e) {
			rec(`${name}_ERROR`, `${e.name}: ${e.message}`);
		}
	}
	writeRaw(`exp2-lifecycle${step ? "-" + step : ""}.json`, out);
}
