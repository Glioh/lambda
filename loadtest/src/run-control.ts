import { mkdirSync, writeFileSync } from "node:fs";
import { apiUrl, DATA_DIR, RESULTS_DIR, timestamp, writeJson } from "./bench-data.js";

const action = process.argv[2] ?? "fixture";
if (action === "fixture") {
	const users = await (await fetch(`${apiUrl()}/__bench/fixture`)).json();
	mkdirSync(DATA_DIR, { recursive: true });
	writeFileSync(new URL("users.json", DATA_DIR), JSON.stringify(users));
	console.log(`Saved ${users.length} Users`);
} else if (action === "db") {
	const rows = await (await fetch(`${apiUrl()}/__bench/db`)).json();
	console.log(writeJson(new URL("raw/", RESULTS_DIR), `go-db-${timestamp()}.json`, rows).pathname);
} else {
	const paths: Record<string, string> = { reset: "reset", stop: "stop", "db-reset": "db/reset" };
	const path = paths[action];
	if (!path) throw new Error(`Unknown action ${action}`);
	const response = await fetch(`${apiUrl()}/__bench/${path}`, { method: "POST" });
	if (!response.ok) throw new Error(await response.text());
	console.log(action, response.status);
}
