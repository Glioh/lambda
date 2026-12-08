import assert from "node:assert/strict";
import { it, mock } from "node:test";
import { uploadImages } from "@/modules/attachments/lib/upload-images";
import { client } from "../../../../../packages/api-client/src/generated-go/.kubb/client";

const image = { mimeType: "image/png" as const, data: "YWJj", width: 1, height: 1 };
for (const failUpload of [false, true]) {
	it(
		failUpload
			? "does not finalize failed uploads or request unsupported formats"
			: "uploads R2 bytes before finalizing canonical Attachment IDs",
		async t => {
			const config = client.getConfig();
			client.setConfig({ baseURL: "http://api.test" });
			t.after(() => client.setConfig(config));
			const events: string[] = [];
			const fetcher = mock.method(
				globalThis,
				"fetch",
				async (input: RequestInfo | URL, options?: RequestInit) => {
					if (input instanceof Request) {
						const path = new URL(input.url).pathname;
						if (path === "/api/attachments") {
							assert.deepEqual(await input.json(), { mimeType: "image/png", byteSize: 3 });
							events.push("issue");
							return Response.json(
								{
									id: "image-1",
									url: "https://storage.test/upload",
									headers: {
										"Content-Length": ["3"],
										"Content-Type": ["image/png"],
										"Cache-Control": ["private, immutable"],
									},
								},
								{ status: 201 },
							);
						}
						assert.equal(path, "/api/attachments/image-1/complete");
						events.push("complete");
						return Response.json({});
					}
					assert.equal(input, "https://storage.test/upload");
					events.push("put");
					assert.equal(options?.method, "PUT");
					assert.deepEqual(options?.headers, {
						"Content-Type": "image/png",
						"Cache-Control": "private, immutable",
					});
					assert.deepEqual(options?.body, new Uint8Array([97, 98, 99]));
					return new Response(null, { status: failUpload ? 503 : 200 });
				},
			);
			t.after(() => fetcher.mock.restore());
			if (failUpload) {
				await assert.rejects(uploadImages([image]), /upload failed/);
				assert.deepEqual(events, ["issue", "put"]);
				events.length = 0;
				await assert.rejects(uploadImages([{ ...image, mimeType: "image/gif" }]), /convert GIF/);
				assert.deepEqual(events, []);
			} else {
				assert.deepEqual(await uploadImages([image]), ["image-1"]);
				assert.deepEqual(events, ["issue", "put", "complete"]);
			}
		},
	);
}
