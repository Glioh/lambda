// Egress policy experiments. Each config gets its own sandbox (<=3 concurrent). The probe script is
// uploaded to the sandbox; no secrets are ever passed in.

import fs from "node:fs";
import { ALL_TRAFFIC } from "e2b";
import { createSbx, killSbx, Sandbox, sh, writeRaw } from "./lib.mjs";

const probe = fs.readFileSync(new URL("./egress-probe.py", import.meta.url), "utf8");

const ALL = [
	{ name: "control-open", mode: "none", opts: {} },
	{
		name: "allowInternetAccess-false",
		mode: "none",
		fast: true,
		opts: { allowInternetAccess: false },
	},
	{ name: "denyOut-all", mode: "none", fast: true, opts: { network: { denyOut: [ALL_TRAFFIC] } } },
	{
		name: "denyAll+allow-portquiz.net",
		mode: "portquiz",
		fast: true,
		opts: { network: { denyOut: [ALL_TRAFFIC], allowOut: ["portquiz.net"] } },
	},
	{
		name: "denyAll+allow-httpbin.org",
		mode: "httpbin",
		fast: true,
		opts: { network: { denyOut: [ALL_TRAFFIC], allowOut: ["httpbin.org"] } },
	},
	{
		name: "denyAll+allow-google.com",
		mode: "google",
		fast: true,
		opts: { network: { denyOut: [ALL_TRAFFIC], allowOut: ["google.com"] } },
	},
	{
		name: "denyAll+allow-IP-1.1.1.1",
		mode: "ip",
		fast: true,
		opts: { network: { denyOut: [ALL_TRAFFIC], allowOut: ["1.1.1.1"] } },
	},
	{
		name: "open+denyOut-linklocal-169.254.0.0/16",
		mode: "none",
		fast: true,
		opts: { network: { denyOut: ["169.254.0.0/16"] } },
	},
];
const only = process.argv[3];
const CONFIGS = only ? ALL.filter(c => only.split(",").includes(c.name)) : ALL;

async function one(cfg) {
	const sbx = await createSbx(`exp4-${cfg.name}`, { timeoutMs: 150_000, ...cfg.opts });
	try {
		const info = await sbx.getInfo();
		await sbx.files.write("/tmp/egress-probe.py", probe);
		const r = await sh(sbx, `python3 /tmp/egress-probe.py ${cfg.mode}${cfg.fast ? " fast" : ""}`, {
			timeoutMs: 140_000,
		});
		let parsed;
		try {
			parsed = JSON.parse(r.stdout);
		} catch {
			parsed = { raw: r.stdout.slice(0, 2000), stderr: r.stderr.slice(0, 500), error: r.error };
		}
		return {
			name: cfg.name,
			requestedOpts: JSON.parse(JSON.stringify(cfg.opts)),
			sdk: "e2b@2.67.1",
			observedNetworkInfo: info.network ?? null,
			results: parsed,
		};
	} finally {
		await killSbx(sbx, `exp4-${cfg.name}`);
	}
}

export default async function () {
	const all = [];
	for (let i = 0; i < CONFIGS.length; i += 3) {
		const batch = await Promise.all(
			CONFIGS.slice(i, i + 3).map(c =>
				one(c).catch(e => ({ name: c.name, error: `${e.name}: ${e.message}` })),
			),
		);
		all.push(...batch);
	}
	writeRaw(
		only ? `exp4-egress-${only.replace(/[^a-z0-9]+/gi, "_")}.json` : "exp4-egress.json",
		all,
	);
	for (const c of all) {
		console.log("== ", c.name, c.error ?? "");
		for (const [k, v] of Object.entries(c.results ?? {})) {
			if (typeof v === "object" && !Array.isArray(v))
				console.log(
					"  ",
					k.padEnd(48),
					v.out ??
						v.result ??
						JSON.stringify({ a: v.answered, rc: v.rcode, n: v.answers, e: v.err }),
					v.exit != null ? `exit=${v.exit}` : "",
					v.ms + "ms",
				);
		}
	}
	void Sandbox;
}
