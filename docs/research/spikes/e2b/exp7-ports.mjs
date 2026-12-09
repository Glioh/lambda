// Inbound exposure: is a service started inside the sandbox reachable from the public Internet via the
// sandbox URL, with defaults vs allowPublicTraffic=false / exposeLocalhostPorts=false?

import { createSbx, killSbx, sh, sleep, writeRaw } from "./lib.mjs";

const out = {};
async function probe(name, opts) {
	const sbx = await createSbx(`exp7-${name}`, { timeoutMs: 90_000, ...opts });
	try {
		await sbx.commands.run(
			"sh -c 'echo secret-file > /tmp/index.html; cd /tmp && python3 -m http.server 8000 --bind 0.0.0.0 >/dev/null 2>&1'",
			{ background: true },
		);
		await sbx.commands.run(
			"sh -c 'cd /tmp && python3 -m http.server 8001 --bind 127.0.0.1 >/dev/null 2>&1'",
			{ background: true },
		);
		await sleep(2000);
		const info = await sbx.getInfo();
		const a = await fetch(`https://${sbx.getHost(8000)}/index.html`).then(
			r => r.status,
			e => `err:${e.message}`,
		);
		const b = await fetch(`https://${sbx.getHost(8001)}/index.html`).then(
			r => r.status,
			e => `err:${e.message}`,
		);
		const tok = info.trafficAccessToken;
		const a2 = tok
			? await fetch(`https://${sbx.getHost(8000)}/index.html`, {
					headers: { "e2b-traffic-access-token": tok },
				}).then(
					r => r.status,
					e => `err:${e.message}`,
				)
			: "n/a";
		out[name] = {
			opts,
			publicFetchPort8000_allInterfaces: a,
			publicFetchPort8001_loopbackOnly: b,
			withTrafficTokenPort8000: a2,
			hasTrafficAccessToken: Boolean(tok),
			network: info.network ?? null,
		};
		console.log(name, JSON.stringify(out[name]));
	} finally {
		await killSbx(sbx, `exp7-${name}`);
	}
}
export default async function () {
	await probe("defaults", {});
	await probe("allowPublicTraffic-false", { network: { allowPublicTraffic: false } });
	await probe("allowPublicTraffic-false+noLocalhostPorts", {
		network: { allowPublicTraffic: false, exposeLocalhostPorts: false },
	});
	writeRaw("exp7-ports.json", out);
	void sh;
}
