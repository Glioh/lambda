// Shared helpers for the AH0.3 E2B spike. The API key is read ONLY from the
// process environment (E2B_API_KEY). For convenience, if it is unset and
// E2B_ENV_FILE points at a dotenv file, only that single variable is loaded.
// The key is never printed, logged, written, or passed into a sandbox.

import fs from "node:fs";
import path from "node:path";
import { performance } from "node:perf_hooks";
import { fileURLToPath } from "node:url";
// ---- sandbox tracking: every sandbox is created through createSbx so it is
// ledgered and force-killed on exit. Hard cap: timeout <= 300 s.
import { Sandbox } from "e2b";

const here = path.dirname(fileURLToPath(import.meta.url));
export const RAW_DIR =
	process.env.SPIKE_RAW_DIR || path.resolve(here, "../../raw/e2b-spike-2026-12-09");
fs.mkdirSync(RAW_DIR, { recursive: true });

export function loadKey() {
	if (!process.env.E2B_API_KEY && process.env.E2B_ENV_FILE) {
		for (const line of fs.readFileSync(process.env.E2B_ENV_FILE, "utf8").split(/\r?\n/)) {
			const m = /^E2B_API_KEY=(.*)$/.exec(line);
			if (m) process.env.E2B_API_KEY = m[1].trim().replace(/^["']|["']$/g, "");
		}
	}
	if (!process.env.E2B_API_KEY) throw new Error("E2B_API_KEY not set");
	return process.env.E2B_API_KEY;
}

export const now = () => performance.now();
export const sleep = ms => new Promise(r => setTimeout(r, ms));

export function stats(xs) {
	const s = [...xs].sort((a, b) => a - b);
	const q = p => s[Math.min(s.length - 1, Math.max(0, Math.ceil(p * s.length) - 1))];
	return { n: s.length, min: s[0], p50: q(0.5), p95: q(0.95), max: s[s.length - 1], samples: xs };
}

// Redact the API key (defence in depth) from anything we persist.
export function redact(v) {
	const key = process.env.E2B_API_KEY;
	// Per-sandbox bearer tokens (envd/traffic access tokens) are also masked.
	let s =
		typeof v === "string"
			? v
			: JSON.stringify(
					v,
					(k, x) =>
						/access ?token/i.test(k) && typeof x === "string" ? "[SANDBOX_TOKEN_MASKED]" : x,
					2,
				);
	if (key) s = s.split(key).join("[REDACTED_E2B_KEY]");
	return s;
}

export function writeRaw(name, data) {
	fs.writeFileSync(path.join(RAW_DIR, name), redact(data) + "\n");
}

// Ledger of every sandbox created (append-only JSONL, one line per event).
const LEDGER = path.join(RAW_DIR, "ledger.jsonl");
export function ledger(event, fields) {
	fs.appendFileSync(
		LEDGER,
		redact({ t: new Date().toISOString(), event, ...fields }).replace(/\n\s*/g, " ") + "\n",
	);
}

export { Sandbox };
const live = new Map();
export async function createSbx(exp, opts = {}) {
	const timeoutMs = opts.timeoutMs ?? 120_000;
	if (timeoutMs > 300_000) throw new Error("spike budget: timeout must be <= 5 min");
	const t0 = now();
	const sbx = await Sandbox.create("base", {
		metadata: { spike: "ah0.3", exp },
		...opts,
		timeoutMs,
	});
	const createMs = now() - t0;
	live.set(sbx.sandboxId, { sbx, startedAt: Date.now() });
	ledger("create", {
		sandboxId: sbx.sandboxId,
		exp,
		timeoutMs,
		createMs,
		network: opts.network,
		allowInternetAccess: opts.allowInternetAccess,
	});
	sbx.__createMs = createMs;
	return sbx;
}
export async function killSbx(sbx, exp) {
	const t0 = now();
	let ok;
	try {
		ok = await sbx.kill();
	} catch (e) {
		ok = `err:${e.name}:${e.message}`;
	}
	const rec = live.get(sbx.sandboxId);
	live.delete(sbx.sandboxId);
	ledger("kill", {
		sandboxId: sbx.sandboxId,
		exp,
		ok,
		killMs: now() - t0,
		lifetimeMs: rec ? Date.now() - rec.startedAt : null,
	});
	return now() - t0;
}
export function noteSandboxEnded(sbx, how) {
	const rec = live.get(sbx.sandboxId);
	live.delete(sbx.sandboxId);
	ledger("ended", {
		sandboxId: sbx.sandboxId,
		how,
		lifetimeMs: rec ? Date.now() - rec.startedAt : null,
	});
}
export async function killAllLive() {
	for (const { sbx } of [...live.values()]) await killSbx(sbx, "cleanup");
}
process.on("SIGINT", async () => {
	await killAllLive();
	process.exit(130);
});
export async function sh(sbx, cmd, opts = {}) {
	try {
		const r = await sbx.commands.run(cmd, { timeoutMs: 30_000, ...opts });
		return { exit: r.exitCode, stdout: r.stdout, stderr: r.stderr };
	} catch (e) {
		return {
			exit: e.exitCode ?? null,
			stdout: e.stdout ?? "",
			stderr: e.stderr ?? "",
			error: `${e.name}: ${e.message}`,
		};
	}
}
