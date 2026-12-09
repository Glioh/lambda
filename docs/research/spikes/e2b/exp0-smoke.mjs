// Exp 0: baseline — pre-existing sandboxes, create, exec, info, kill, post-kill reachability.

import { Sandbox } from "e2b";
import { ledger, loadKey, now, sleep, writeRaw } from "./lib.mjs";

loadKey();
const out = { sdk: "e2b@2.67.1" };
const pre = await Sandbox.list().nextItems();
out.preExisting = pre.map(s => s.sandboxId);

const t0 = now();
const sbx = await Sandbox.create({ timeoutMs: 120_000, metadata: { spike: "ah0.3" } });
out.createMs = now() - t0;
ledger("create", { sandboxId: sbx.sandboxId, timeoutMs: 120000, exp: "exp0" });
const t1 = now();
const r = await sbx.commands.run(
	"echo hi; nproc; free -m | head -2; df -h / | tail -1; id; uname -r; cat /etc/os-release | head -2",
);
out.firstExecMs = now() - t1;
out.stdout = r.stdout;
out.info = await sbx.getInfo();
const t2 = now();
await sbx.kill();
out.killMs = now() - t2;
ledger("kill", { sandboxId: sbx.sandboxId, exp: "exp0" });
await sleep(1000);
out.runningAfterKill = await sbx.isRunning().catch(e => `err:${e.name}`);
writeRaw("exp0-smoke.json", out);
console.log(JSON.stringify({ ...out, info: undefined }, null, 1));
console.log(JSON.stringify(out.info, (k, v) => (/token/i.test(k) ? "[tok]" : v), 1));
