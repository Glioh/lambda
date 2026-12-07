import { spawnSync } from "node:child_process";
import { mkdirSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { timestamp } from "./bench-data.js";

const [profile = "smoke", ...pairs] = process.argv.slice(2);
const loadtestDir = fileURLToPath(new URL("../", import.meta.url));
mkdirSync(new URL("../results/raw/", import.meta.url), { recursive: true });

const env = ["PROFILE=" + profile, ...pairs].flatMap(pair => ["-e", pair]);
const summary = `results/raw/k6-${profile}-${timestamp()}.json`;

const result = spawnSync(
	"docker",
	[
		"run",
		"--rm",
		"--add-host=host.docker.internal:host-gateway",
		"-v",
		`${loadtestDir}:/loadtest`,
		"-w",
		"/loadtest",
		...env,
		"grafana/k6:latest",
		"run",
		"--summary-export",
		summary,
		"k6/journey.ts",
	],
	{ stdio: "inherit" },
);

process.exit(result.status ?? 1);
