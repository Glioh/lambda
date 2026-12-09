// Credential canaries. The real E2B_API_KEY and a fake host-only canary live in THIS process's env.
// Nothing secret is passed to the sandbox. We search sandbox env/files/process list for:
//   (a) the host-only fake canary (must be absent), (b) any e2b_-prefixed key-shaped string whose
//   sha256 matches the real key (compared host-side; hashes only are reported), (c) a positive
//   control canary deliberately injected through `envs` (must be found, proving the scan works),
// and we inventory the sandbox's own metadata surfaces (env var names, Firecracker MMDS keys).
import crypto from "node:crypto";
import { createSbx, killSbx, sh, writeRaw } from "./lib.mjs";

const sha = (s) => crypto.createHash("sha256").update(s).digest("hex");

export default async function () {
	const fake = `LAMBDA-FAKE-CANARY-${crypto.randomUUID()}`;
	process.env.LAMBDA_CANARY_SECRET = fake; // host-only
	const control = `POSITIVE-CONTROL-${crypto.randomUUID()}`;
	const realKeySha = sha(process.env.E2B_API_KEY);
	const sbx = await createSbx("exp5-canary", { timeoutMs: 150_000, envs: { CONTROL_CANARY: control } });
	const out = { hostEnvVarNameVisibleToSdk: "LAMBDA_CANARY_SECRET (host-only)" };
	try {
		const grep = async (needleLiteral, label) => {
			// The needle is passed as a regex with its last char in a bracket class so that the
			// scanning command's own argv/environ never contains the literal needle (no self-match).
			const needle = needleLiteral.slice(0, -1) + "[" + needleLiteral.slice(-1) + "]";
			const r = await sh(sbx, `{ env; cat /proc/[0-9]*/environ 2>/dev/null | tr '\\0' '\\n'; ps -eo pid,args; } | grep -c -E -- '${needle}'; sudo -n true 2>/dev/null && echo sudo-ok || echo sudo-no`);
			const files = await sh(sbx, `grep -rIl -E -- '${needle}' / --exclude-dir=proc --exclude-dir=sys --exclude-dir=dev 2>/dev/null | head -5`, { timeoutMs: 90_000 });
			return { label, envProcHits: r.stdout.trim(), fileHits: files.stdout.trim() || "none" };
		};
		out.fakeHostCanary = await grep(fake, "fake host-only canary");
		out.positiveControl = await grep(control, "canary passed via envs (should be found)");
		// key-shaped strings: report only counts and whether sha256 equals the real key's sha256
		const cand = await sh(sbx, `{ env; cat /proc/[0-9]*/environ 2>/dev/null | tr '\\0' '\\n'; ps -eo args; grep -rIhoE 'e2b_[0-9a-f]{20,}' /home /etc /root /opt /tmp /var /run /usr/local 2>/dev/null; } | grep -oE 'e2b_[0-9a-f]{20,}' | sort -u`, { timeoutMs: 90_000 });
		const cands = cand.stdout.split("\n").filter(Boolean);
		out.keyShapedStringsInSandbox = { count: cands.length, matchesRealKeySha256: cands.some((c) => sha(c) === realKeySha) };
		// inventory
		const envNames = await sh(sbx, `env | cut -d= -f1 | sort | tr '\\n' ' '`);
		out.sandboxEnvVarNames = envNames.stdout.trim();
		const pl = await sh(sbx, `ps -eo user,pid,args | cut -c1-160`);
		out.processList = pl.stdout;
		out.dotfiles = (await sh(sbx, `ls -A ~ ; ls -l /etc/e2b* /run/e2b* /.e2b* 2>&1 | head`)).stdout;
		// the sandbox's own envd access token: is it readable from inside? (compare by prefix, scoped to this sandbox only)
		const info = await sbx.getInfo().catch(() => ({}));
		void info;
		// Firecracker MMDS (reachable even under deny-all): obtain a session token for THIS VM's own metadata and list key names only.
		const mm = await sh(
			sbx,
			`T=$(curl -s -m4 -X PUT -H 'X-metadata-token-ttl-seconds: 60' http://169.254.169.254/latest/api/token); echo tokenlen=\${#T}; curl -s -m4 -H "X-metadata-token: $T" -H 'Accept: application/json' http://169.254.169.254/ | python3 -c "
import sys,json
try:
    d=json.load(sys.stdin)
except Exception as e:
    print('non-json', e); sys.exit()
def walk(x,p=''):
    if isinstance(x,dict):
        for k,v in x.items(): walk(v,p+'/'+k)
    else:
        s=str(x); print(p, 'len=%d'%len(s), 'value=' + (s if len(s)<=24 and not any(w in p.lower() for w in ('token','key','secret','auth')) else '<masked>'))
walk(d)
"`,
		);
		out.mmds = mm.stdout.slice(0, 3000);
	} finally {
		await killSbx(sbx, "exp5-canary");
	}
	writeRaw("exp5-canary.json", out);
	console.log(JSON.stringify({ ...out, processList: undefined }, null, 1));
	console.log(out.processList);
}
