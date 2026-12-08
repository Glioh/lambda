import assert from "node:assert/strict";
import { describe, it } from "node:test";
import nextConfig from "../../next.config";

describe("Go API rewrites", () => {
	it("routes projects, Chats, attachments and usage to Go", async () => {
		const rewrites = await nextConfig.rewrites?.();
		assert.ok(Array.isArray(rewrites));

		assert.deepEqual(rewrites, [
			{ source: "/api/chats/:path*", destination: "http://localhost:4000/api/chats/:path*" },
			{
				source: "/api/attachments/:path*",
				destination: "http://localhost:4000/api/attachments/:path*",
			},
			{
				source: "/api/projects/:path*",
				destination: "http://localhost:4000/api/projects/:path*",
			},
			{
				source: "/api/usage",
				destination: "http://localhost:4000/api/usage",
			},
		]);
		assert.equal(
			rewrites.some(rewrite => rewrite.source === "/api/chat"),
			false,
		);
	});
});
