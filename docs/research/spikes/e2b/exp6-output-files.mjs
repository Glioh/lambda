// Bounded output, fan-out inside one sandbox, and file transfer sizes / symlink metadata.

import crypto from "node:crypto";
import { createSbx, killSbx, now, sh, sleep, writeRaw } from "./lib.mjs";

const out = {};
const rec = (k, v) => {
	out[k] = v;
	console.log(k, JSON.stringify(v).slice(0, 700));
};
const MB = 1024 * 1024;
const heapMB = () => Math.round(process.memoryUsage().rss / MB);

export default async function () {
	const sbx = await createSbx("exp6-output-files", { timeoutMs: 290_000 });
	try {
		// A. 100 MiB stdout, SDK default behaviour (no callback): does it buffer the whole thing?
		{
			const rss0 = heapMB(),
				t = now();
			let r, err;
			try {
				r = await sbx.commands.run("head -c 104857600 /dev/zero | tr '\\0' 'A'", {
					timeoutMs: 120_000,
				});
			} catch (e) {
				err = `${e.name}: ${e.message}`;
			}
			rec("stdout100MiB_default", {
				wallMs: Math.round(now() - t),
				returnedStdoutBytes: r?.stdout.length ?? null,
				err,
				rssBeforeMB: rss0,
				rssAfterMB: heapMB(),
			});
		}
		// B. same, client enforces a 64 KiB cap via onStdout + kill (background handle)
		{
			let seen = 0,
				capAt = null;
			const t = now();
			const h = await sbx.commands.run("head -c 104857600 /dev/zero | tr '\\0' 'A'", {
				background: true,
				timeoutMs: 120_000,
				onStdout: d => {
					seen += d.length;
					if (seen >= 65536 && capAt == null) {
						capAt = now() - t;
						h.kill().catch(() => {});
					}
				},
			});
			let waitErr;
			await h.wait().catch(e => (waitErr = `${e.name}: ${e.message}`.slice(0, 120)));
			await sleep(500);
			const left = (await sh(sbx, "pgrep -x tr | wc -l")).stdout.trim();
			rec("stdout100MiB_clientCap64KiB", {
				capReachedAtMs: capAt && Math.round(capAt),
				bytesObservedByClient: seen,
				totalWallMs: Math.round(now() - t),
				waitErr,
				producerProcessesLeft: left,
				note: "bytes in flight past the cap are the stream chunk granularity",
			});
		}
		// C. stderr flood 20 MiB
		{
			const t = now();
			let r, err;
			try {
				r = await sbx.commands.run("head -c 20971520 /dev/zero | tr '\\0' 'E' 1>&2", {
					timeoutMs: 60_000,
				});
			} catch (e) {
				err = `${e.name}`;
			}
			rec("stderr20MiB_default", {
				wallMs: Math.round(now() - t),
				stderrBytes: r?.stderr.length ?? null,
				err,
			});
		}
		// D. fan-out: 150 concurrent short commands through one client
		{
			const N = 150,
				t = now();
			const res = await Promise.allSettled(
				Array.from({ length: N }, (_, i) => sbx.commands.run(`echo ${i}`, { timeoutMs: 60_000 })),
			);
			const ok = res.filter(x => x.status === "fulfilled").length;
			const errs = [
				...new Set(
					res
						.filter(x => x.status === "rejected")
						.map(x => String(x.reason?.name) + ":" + String(x.reason?.message).slice(0, 80)),
				),
			];
			rec("fanout150ConcurrentCommands", {
				ok,
				failed: N - ok,
				errs,
				wallMs: Math.round(now() - t),
			});
		}
		// E. many long-lived processes in one sandbox (envd limit?): start 300 background sleeps
		{
			const t = now();
			const r = await sh(
				sbx,
				`for i in $(seq 1 300); do sleep 120 & done; sleep 1; pgrep -x sleep | wc -l; ulimit -u`,
				{ timeoutMs: 60_000 },
			);
			const list = await sbx.commands.list();
			rec("fanout300Processes", {
				wallMs: Math.round(now() - t),
				result: r.stdout.trim().replace(/\n/g, " / "),
				err: r.error,
				envdListedProcesses: list.length,
			});
			await sh(sbx, "pkill -x sleep");
		}
		// F. file transfer sizes via SDK; verify checksum
		const xfer = [];
		for (const mb of [1, 10, 100]) {
			const buf = crypto.randomBytes(mb * MB);
			const want = crypto.createHash("sha256").update(buf).digest("hex");
			const t = now();
			let up, down, ok, err;
			try {
				await sbx.files.write(`/tmp/f${mb}.bin`, new Blob([buf]));
				up = now() - t;
				const t2 = now();
				const back = await sbx.files.read(`/tmp/f${mb}.bin`, { format: "bytes" });
				down = now() - t2;
				ok = crypto.createHash("sha256").update(back).digest("hex") === want;
			} catch (e) {
				err = `${e.name}: ${e.message}`.slice(0, 160);
			}
			xfer.push({
				mib: mb,
				uploadMs: up && Math.round(up),
				downloadMs: down && Math.round(down),
				checksumMatch: ok,
				err,
				rssMB: heapMB(),
			});
		}
		rec("fileTransferSDK", xfer);
		// G. a size-capped download is a client concern: stream via signed URL with byte cap?
		{
			const url = await sbx.downloadUrl("/tmp/f100.bin");
			const resp = await fetch(url);
			let n = 0;
			const reader = resp.body.getReader();
			while (n < 5 * MB) {
				const { done, value } = await reader.read();
				if (done) break;
				n += value.length;
			}
			await reader.cancel();
			rec("downloadUrlStreamedWithClientCap", {
				status: resp.status,
				contentLength: resp.headers.get("content-length"),
				stoppedAfterBytes: n,
				urlHostIsSandboxSubdomain: new URL(url).host.replace(sbx.sandboxId, "<id>"),
			});
		}
		// H. symlink / path metadata for AH3.2 validation (host must validate; envd follows as sandbox user)
		{
			await sh(
				sbx,
				`ln -sf /etc/passwd /tmp/link-to-passwd; mkdir -p /tmp/d; ln -sfn / /tmp/d/rootlink`,
			);
			const info = await sbx.files.getInfo("/tmp/link-to-passwd").catch(e => `err ${e.name}`);
			const read = await sbx.files.read("/tmp/link-to-passwd").then(
				s => s.slice(0, 20),
				e => `err ${e.name}`,
			);
			const ls = await sbx.files.list("/tmp/d").then(
				l => l.map(x => ({ name: x.name, type: x.type, symlinkTarget: x.symlinkTarget })),
				e => `err ${e.name}`,
			);
			const trav = await sbx.files.read("/tmp/../etc/hostname").then(
				s => s.trim(),
				e => `err ${e.name}`,
			);
			rec("symlinkMetadata", {
				getInfoOnSymlink: info,
				readFollowsSymlink: read,
				listDir: ls,
				dotdotTraversalWithinSandbox: trav,
			});
		}
	} finally {
		await killSbx(sbx, "exp6-output-files");
	}
	writeRaw("exp6-output-files.json", out);
}
