import assert from "node:assert/strict";
import { it } from "node:test";
import { proxyTarget } from "../../src/lib/api/proxy-target.ts";

it("uses the runtime API origin and preserves resource paths and query parameters", t => {
	const previous = process.env.API_URL;
	t.after(() => {
		if (previous === undefined) delete process.env.API_URL;
		else process.env.API_URL = previous;
	});
	delete process.env.API_URL;
	assert.equal(proxyTarget("/api/usage", "")?.href, "http://localhost:4000/api/usage");
	process.env.API_URL = "http://api:4000/";
	for (const path of [
		"/api/projects",
		"/api/chats/id/messages",
		"/api/attachments/id",
		"/api/usage",
	]) {
		assert.equal(proxyTarget(path, "?after=a%2Fb")?.href, `http://api:4000${path}?after=a%2Fb`);
	}
});

it("does not forward unrelated, privileged or similarly named endpoints", () => {
	for (const path of [
		"/api/chat",
		"/api/chats-extra",
		"/api/usage/admin",
		"/api/agent-operations",
		"//example.org",
	]) {
		assert.equal(proxyTarget(path, ""), null);
	}
});
