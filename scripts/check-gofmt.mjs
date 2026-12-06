// Runs gofmt over the Go files in the current directory, skipping node_modules and
// dot-directories such as Air's .tmp. Pass --write to format; otherwise list and fail.

import { spawnSync } from "node:child_process";
import { readdirSync } from "node:fs";
import { join } from "node:path";

const goFiles = directory =>
	readdirSync(directory, { withFileTypes: true }).flatMap(entry => {
		if (entry.name.startsWith(".") || entry.name === "node_modules") return [];
		const path = join(directory, entry.name);
		if (entry.isDirectory()) return goFiles(path);
		return entry.name.endsWith(".go") ? [path] : [];
	});

const write = process.argv.includes("--write");
const files = goFiles(".");
if (files.length > 0) {
	const result = spawnSync("gofmt", [write ? "-w" : "-l", ...files], { encoding: "utf8" });
	if (result.error) throw result.error;
	process.stdout.write(result.stdout);
	process.stderr.write(result.stderr);
	process.exitCode = result.status ?? 1;
	if (!write && result.stdout.trim()) process.exitCode = 1;
}
