import { mkdir, writeFile } from "node:fs/promises";
import { dirname, resolve } from "node:path";
import { buildApp } from "../apps/api-legacy/src/app.js";

const outputPath = resolve("apps/api-legacy/openapi.json");

const main = async () => {
	const app = buildApp({
		logger: false,
		principalResolver: () => ({ userId: "openapi-generation", sessionId: "openapi-generation" }),
		proPlanResolver: () => false,
	});

	try {
		await app.ready();
		await mkdir(dirname(outputPath), { recursive: true });
		await writeFile(outputPath, `${JSON.stringify(app.swagger(), null, 2)}\n`, "utf8");
	} finally {
		await app.close();
	}
};

void main().catch(error => {
	console.error(error);
	process.exitCode = 1;
});
