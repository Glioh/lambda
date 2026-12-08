import assert from "node:assert/strict";
import { describe, it, mock } from "node:test";
import { getProject } from "@lambda/api-client/go";

describe("createServerApiClient request isolation", () => {
	it("sends the request-scoped access token as a Bearer header, never cookies", async () => {
		const sessions = [
			{ user: { id: "user-a" }, accessToken: "token-a" },
			{ user: { id: "user-b" }, accessToken: "token-b" },
			{ user: { id: "user-c" }, accessToken: "" },
			{ user: null },
		];
		mock.module("@workos-inc/authkit-nextjs", {
			namedExports: { withAuth: async () => sessions.shift()! },
		});
		mock.module("server-only", { namedExports: {} });

		const previousApiUrl = process.env.API_URL;
		process.env.API_URL = "http://api.test";
		try {
			const { createServerApiClient } = await import("@/lib/api/server-client");
			const [clientA, clientB, emptyCredentialsClient, noCredentialsClient] = await Promise.all([
				createServerApiClient(),
				createServerApiClient(),
				createServerApiClient(),
				createServerApiClient(),
			]);

			const requestHeaders = async (client: Parameters<typeof getProject>[0]["client"]) => {
				let headers: Record<string, string> | undefined;
				await getProject({
					client,
					path: { projectId: "project-1" },
					transport: async request => {
						headers = request.headers;
						return {
							data: { id: "project-1" },
							status: 200,
							statusText: "OK",
							headers: new Headers({ "content-type": "application/json" }),
							request: new Request(request.url, { method: request.method }),
							response: Response.json({ id: "project-1" }),
						};
					},
				});
				return headers;
			};

			const [headersA, headersB, emptyCredentialsHeaders, noCredentialsHeaders] = await Promise.all(
				[
					requestHeaders(clientA),
					requestHeaders(clientB),
					requestHeaders(emptyCredentialsClient),
					requestHeaders(noCredentialsClient),
				],
			);
			assert.notStrictEqual(clientA, clientB);
			assert.deepEqual(headersA, { authorization: "Bearer token-a" });
			assert.deepEqual(headersB, { authorization: "Bearer token-b" });
			assert.deepEqual(emptyCredentialsHeaders, {});
			assert.deepEqual(noCredentialsHeaders, {});
		} finally {
			if (previousApiUrl === undefined) delete process.env.API_URL;
			else process.env.API_URL = previousApiUrl;
		}
	});
});
