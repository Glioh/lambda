/** Pushes the legacy Prisma schema to the benchmark database and enables pg_stat_statements. */

import { spawnSync } from "node:child_process";
import { fileURLToPath } from "node:url";
import { PrismaClient } from "@prisma/client";
import { assertBenchEnvironment } from "./guard.js";

assertBenchEnvironment();

const root = fileURLToPath(new URL("../../", import.meta.url));
const prismaCli = fileURLToPath(
	new URL("../../node_modules/prisma/build/index.js", import.meta.url),
);

const migrate = spawnSync(process.execPath, [prismaCli, "db", "push", "--skip-generate"], {
	cwd: root,
	stdio: "inherit",
	env: process.env,
});
if (migrate.status !== 0) {
	process.exit(migrate.status ?? 1);
}

const prisma = new PrismaClient();
await prisma.$executeRawUnsafe("CREATE EXTENSION IF NOT EXISTS pg_stat_statements");
await prisma.$disconnect();
console.log("Benchmark database schema pushed; pg_stat_statements enabled.");
