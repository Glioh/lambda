// Same canary scan but as root (passwordless sudo exists in the default template), including root-owned
// processes' environments (envd) and E2B's own files. Only names / hashes are recorded for secret-looking values.

import crypto from "node:crypto";
import { createSbx, killSbx, sh, writeRaw } from "./lib.mjs";

const sha = s => crypto.createHash("sha256").update(s).digest("hex");

export default async function () {
	const fake = `LAMBDA-FAKE-CANARY-${crypto.randomUUID()}`;
	process.env.LAMBDA_CANARY_SECRET = fake;
	const realKeySha = sha(process.env.E2B_API_KEY);
	const sbx = await createSbx("exp5b-canary-root", { timeoutMs: 150_000 });
	const out = {};
	try {
		const needle = fake.slice(0, -1) + "[" + fake.slice(-1) + "]";
		const procHits = await sh(
			sbx,
			`sudo -n sh -c "cat /proc/[0-9]*/environ | tr '\\0' '\\n'; ps -eo args" 2>/dev/null | grep -c -E '${needle}'`,
		);
		const fileHits = await sh(
			sbx,
			`sudo -n grep -rIl -E '${needle}' / --exclude-dir=proc --exclude-dir=sys --exclude-dir=dev 2>/dev/null | head -5`,
			{ timeoutMs: 100_000 },
		);
		out.fakeCanaryAsRoot = {
			envAndProcessHits: procHits.stdout.trim(),
			fileHits: fileHits.stdout.trim() || "none",
		};
		const cand = await sh(
			sbx,
			`sudo -n sh -c "cat /proc/[0-9]*/environ | tr '\\0' '\\n'; grep -rIhoE 'e2b_[0-9a-f]{20,}' / --exclude-dir=proc --exclude-dir=sys --exclude-dir=dev" 2>/dev/null | grep -oE 'e2b_[0-9a-f]{20,}' | sort -u`,
			{ timeoutMs: 100_000 },
		);
		const cands = cand.stdout.split("\n").filter(Boolean);
		out.keyShapedAsRoot = {
			count: cands.length,
			matchesRealKeySha256: cands.some(c => sha(c) === realKeySha),
		};
		out.envdEnvironNames = (
			await sh(
				sbx,
				`sudo -n cat /proc/$(pgrep -x envd | head -1)/environ | tr '\\0' '\\n' | cut -d= -f1 | sort | tr '\\n' ' '`,
			)
		).stdout.trim();
		out.dotE2b = (
			await sh(sbx, `sudo -n sed -E 's/[0-9a-f]{32,}/<hex-masked>/g' /.e2b`)
		).stdout.trim();
		out.runE2b = (await sh(sbx, `sudo -n ls -lR /run/e2b | head -20`)).stdout.trim();
		out.isRoot = (await sh(sbx, `sudo -n id`)).stdout.trim();
	} finally {
		await killSbx(sbx, "exp5b-canary-root");
	}
	writeRaw("exp5b-canary-root.json", out);
	console.log(JSON.stringify(out, null, 1));
}
