import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { mkdir, mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { it } from "node:test";
import { fileURLToPath } from "node:url";

it("gofmt check skips dependencies, rejects unformatted and invalid Go, and --write formats", async () => {
	const cwd = await mkdtemp(join(tmpdir(), "lambda-gofmt-"));
	const script = fileURLToPath(new URL("./check-gofmt.mjs", import.meta.url));
	const check = (...args: string[]) =>
		spawnSync(process.execPath, [script, ...args], { cwd, encoding: "utf8" });
	try {
		await mkdir(join(cwd, "node_modules"));
		await mkdir(join(cwd, ".tmp"));
		await writeFile(join(cwd, "node_modules", "dep.go"), "package dep\nfunc X() {}\n");
		await writeFile(join(cwd, ".tmp", "build.go"), "package tmp\nfunc X() {}\n");
		await writeFile(join(cwd, "main.go"), "package main\nfunc main() {}\n");
		assert.equal(check().status, 1);
		assert.equal(check("--write").status, 0);
		assert.equal(await readFile(join(cwd, "main.go"), "utf8"), "package main\n\nfunc main() {}\n");
		assert.equal(
			await readFile(join(cwd, "node_modules", "dep.go"), "utf8"),
			"package dep\nfunc X() {}\n",
		);
		assert.equal(check().status, 0);
		await writeFile(join(cwd, "main.go"), "invalid Go");
		assert.notEqual(check().status, 0);
	} finally {
		await rm(cwd, { recursive: true, force: true });
	}
});
