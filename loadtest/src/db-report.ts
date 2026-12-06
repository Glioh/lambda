/**
 * Reports the most expensive queries recorded by pg_stat_statements since the last reset.
 * `npm run db:report -- --reset` clears the statistics before a run; without it the
 * current top queries are saved to results/raw/db-<timestamp>.json.
 */

import { PrismaClient } from "@prisma/client";
import { RESULTS_DIR, timestamp, writeJson } from "./bench-data.js";
import { assertBenchEnvironment } from "./guard.js";

assertBenchEnvironment();

const prisma = new PrismaClient();

if (process.argv.includes("--reset")) {
	await prisma.$executeRawUnsafe("SELECT pg_stat_statements_reset()");
	console.log("pg_stat_statements reset.");
} else {
	const rows = await prisma.$queryRawUnsafe<
		Array<{ query: string; calls: bigint; total_ms: number; mean_ms: number; rows: bigint }>
	>(`
		SELECT left(regexp_replace(query, '\\s+', ' ', 'g'), 160) AS query,
			calls,
			round(total_exec_time::numeric, 1)::float AS total_ms,
			round(mean_exec_time::numeric, 3)::float AS mean_ms,
			rows
		FROM pg_stat_statements
		WHERE dbid = (SELECT oid FROM pg_database WHERE datname = current_database())
		ORDER BY total_exec_time DESC
		LIMIT 15
	`);
	const report = rows.map(row => ({ ...row, calls: Number(row.calls), rows: Number(row.rows) }));
	for (const row of report) {
		console.log(
			`${String(row.total_ms).padStart(10)}ms total  ${String(row.calls).padStart(8)} calls  ` +
				`${String(row.mean_ms).padStart(8)}ms mean  ${row.query}`,
		);
	}
	const file = writeJson(new URL("raw/", RESULTS_DIR), `db-${timestamp()}.json`, report);
	console.log(`Saved ${file.pathname}`);
}

await prisma.$disconnect();
