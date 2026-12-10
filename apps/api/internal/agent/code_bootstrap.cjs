const fs = require("node:fs");
let sequence = 0;
function send(operation, fields = {}) {
	const frame = { capability: settings.capability, sequence: ++sequence, operation, ...fields };
	fs.writeSync(1, JSON.stringify(frame) + "\n");
	if (operation === "return") return;
	const bytes = Buffer.alloc(16385);
	for (let length = 0; length <= 16384; length++) {
		if (fs.readSync(0, bytes, length, 1, null) !== 1) throw new Error("bridge closed");
		if (bytes[length] === 10) {
			const reply = JSON.parse(bytes.subarray(0, length).toString("utf8"));
			if (reply.sequence !== sequence) throw new Error("bridge identity");
			return reply.value;
		}
	}
	throw new Error("bridge output limit");
}
const tools = Object.freeze({
	discover: () => send("discover"),
	schema: name => send("schema", { name }),
	invoke: (name, args) => send("invoke", { name, arguments: args }),
});
const AsyncFunction = Object.getPrototypeOf(async function () {}).constructor;
function fail(error) {
	const name = ["Error", "TypeError", "SyntaxError", "ReferenceError", "RangeError"].includes(
		error?.name,
	)
		? error.name
		: "Error";
	// Guest-reported class is diagnostic only; never send messages, stacks or source.
	try {
		send("error", { name });
	} finally {
		process.exit(1);
	}
}
try {
	new AsyncFunction("tools", settings.code)(tools)
		.then(value => send("return", { value: value === undefined ? null : value }))
		.catch(fail);
} catch (error) {
	fail(error);
}
