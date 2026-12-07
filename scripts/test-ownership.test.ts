import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { existsSync, readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { describe, it } from "node:test";

const root = execFileSync("git", ["rev-parse", "--show-toplevel"], { encoding: "utf8" }).trim();
const testFile = /\.(test|spec)\.[cm]?[jt]sx?$/;

function repositoryFiles(): string[] {
	const output = execFileSync("git", ["ls-files", "--cached", "--others", "--exclude-standard"], {
		cwd: root,
		encoding: "utf8",
	});
	return output.split("\n").filter(Boolean);
}

function packageScripts(manifest: string): Record<string, string> {
	return (
		(JSON.parse(readFileSync(join(root, manifest), "utf8")) as { scripts?: Record<string, string> })
			.scripts ?? {}
	);
}

const files = repositoryFiles();
const manifests = files.filter(
	file =>
		file === "package.json" || /^(apps|packages|loadtest)\/([^/]+\/)?package\.json$/.test(file),
);
const typeScriptWorkspaces = manifests
	.map(manifest => dirname(manifest))
	.filter(workspace => workspace !== "." && !existsSync(join(root, workspace, "go.mod")));

describe("test ownership", () => {
	it("keeps TypeScript workspace tests in the workspace's test/ directory", () => {
		const misplaced = files.filter(file => {
			const workspace = typeScriptWorkspaces.find(candidate => file.startsWith(`${candidate}/`));
			return (
				workspace !== undefined && testFile.test(file) && !file.startsWith(`${workspace}/test/`)
			);
		});

		assert.deepEqual(
			misplaced,
			[],
			"Move these tests into their workspace's test/ directory, organized by the feature they cover.",
		);
	});

	it("discovers test files with globs instead of listing them in package scripts", () => {
		const inventories = manifests.flatMap(manifest =>
			Object.entries(packageScripts(manifest))
				.filter(([, command]) =>
					command
						.split(/\s+/)
						.some(
							argument => testFile.test(argument.replaceAll('"', "")) && !argument.includes("*"),
						),
				)
				.map(([name, command]) => `${manifest} ${name}: ${command}`),
		);

		assert.deepEqual(
			inventories,
			[],
			'Replace explicit test files with a discovery glob such as "test/**/*.test.ts".',
		);
	});
});
