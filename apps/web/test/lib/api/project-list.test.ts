import assert from "node:assert/strict";
import { it } from "node:test";
import { allProjectsQueryOptions } from "@/lib/api/project-list";
import { createApiClient } from "@lambda/api-client/go/client";

it("loads every sidebar page from Go using the server's cursor and credentials", async () => {
	const urls: string[] = [];
	const client = createApiClient({
		baseURL: "http://api.test",
		headers: { authorization: "Bearer test" },
		transport: async request => {
			assert.equal(request.headers.authorization, "Bearer test");
			urls.push(request.url);
			const data =
				urls.length === 1
					? { items: [{ id: "first" }], nextCursor: "next" }
					: { items: [{ id: "second" }], nextCursor: null };
			return {
				data,
				status: 200,
				statusText: "OK",
				headers: new Headers({ "content-type": "application/json" }),
				request: new Request(request.url),
				response: Response.json(data),
			};
		},
	});
	const result = await allProjectsQueryOptions({ client }).queryFn({
		signal: new AbortController().signal,
	});
	assert.deepEqual(
		result.items.map(item => item.id),
		["first", "second"],
	);
	assert.match(urls[1], /cursor=next/);
});
