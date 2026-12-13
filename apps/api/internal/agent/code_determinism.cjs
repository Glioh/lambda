{
	// Durable Code Mode pins the guest's sources of nondeterminism to values recorded before the
	// sandbox starts, so a retried execution of the same call computes the same result. This is a
	// replay constraint for cooperative code, not an isolation boundary.
	let state = settings.seed >>> 0;
	const random = () => {
		state = (state + 0x6d2b79f5) >>> 0;
		let t = state;
		t = Math.imul(t ^ (t >>> 15), t | 1);
		t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
		return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
	};
	const bytes = n => Buffer.from(Array.from({ length: n }, () => Math.floor(random() * 256)));
	Math.random = random;
	const RealDate = Date;
	const clock = settings.clock;
	class PinnedDate extends RealDate {
		constructor(...args) {
			if (args.length === 0) super(clock);
			else super(...args);
		}
		static now() {
			return clock;
		}
	}
	globalThis.Date = PinnedDate;
	performance.now = () => 0;
	process.hrtime = Object.assign(() => [0, 0], { bigint: () => 0n });
	const nodeCrypto = require("node:crypto");
	nodeCrypto.randomBytes = n => bytes(n);
	nodeCrypto.randomUUID = () => {
		const b = bytes(16);
		b[6] = (b[6] & 0x0f) | 0x40;
		b[8] = (b[8] & 0x3f) | 0x80;
		const h = b.toString("hex");
		return `${h.slice(0, 8)}-${h.slice(8, 12)}-${h.slice(12, 16)}-${h.slice(16, 20)}-${h.slice(20)}`;
	};
	const fill = array => {
		const b = bytes(array.byteLength);
		new Uint8Array(array.buffer, array.byteOffset, array.byteLength).set(b);
		return array;
	};
	nodeCrypto.getRandomValues = fill;
	if (globalThis.crypto) globalThis.crypto.getRandomValues = fill;
	if (globalThis.crypto) globalThis.crypto.randomUUID = nodeCrypto.randomUUID;
}
