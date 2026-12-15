import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { it } from "node:test";

const web = "http://127.0.0.1:3000";
const api = "http://127.0.0.1:4000";
const compose = (...args: string[]) =>
	execFileSync("docker", ["compose", ...args], { encoding: "utf8", timeout: 30000 });

it("serves standalone HTML and its compiled JavaScript", async () => {
	const home = await fetch(web);
	assert.equal(home.status, 200);
	const asset = (await home.text()).match(/src="(\/_next\/static\/[^"]+\.js)"/)?.[1];
	assert.ok(asset);
	assert.equal((await fetch(web + asset)).status, 200);
});

it("runs migrations before serving the API and proxies anonymous calls to Go", async () => {
	const migration = JSON.parse(compose("ps", "-a", "--format", "json", "migrate"));
	assert.equal(migration.State, "exited");
	assert.equal(migration.ExitCode, 0);
	assert.equal((await (await fetch(api + "/api/health")).json()).status, "ok");
	const usage = await fetch(web + "/api/usage");
	assert.equal(usage.status, 401);
	assert.equal((await usage.json()).detail, "Not authenticated.");
});

it("streams a mock completion inside the Compose network", () => {
	const result = compose(
		"exec",
		"-T",
		"web",
		"node",
		"--input-type=module",
		"-e",
		`
		const response = await fetch("http://mockllm:4200/v1/chat/completions", {
			method: "POST",
			headers: { "Content-Type": "application/json" },
			body: JSON.stringify({ model: "mock", messages: [{ role: "user", content: "hello" }], stream: true })
		});
		if (!response.ok) throw new Error(String(response.status));
		console.log(await response.text());
	`,
	);
	assert.match(result, /data: \[DONE\]/);
});
