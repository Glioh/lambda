import assert from "node:assert/strict";
import { describe, it } from "node:test";
import { assertBenchEnvironment } from "../src/guard.js";

const local = {
	DATABASE_URL: "postgresql://bench:bench@localhost:55432/lambda_bench",
	OPENAI_BASE_URL: "http://localhost:4200/v1",
};

describe("assertBenchEnvironment", () => {
	it("accepts a local database and a mock model endpoint", () => {
		assert.doesNotThrow(() => assertBenchEnvironment(local));
	});

	it("rejects a remote database unless explicitly allowed", () => {
		const remote = { ...local, DATABASE_URL: "postgresql://u:p@ep-1.neon.tech/db" };
		assert.throws(() => assertBenchEnvironment(remote), /non-local database/);
		assert.doesNotThrow(() => assertBenchEnvironment({ ...remote, BENCH_ALLOW_REMOTE_DB: "1" }));
	});

	it("rejects the real OpenAI API unless explicitly allowed", () => {
		const real = { ...local, OPENAI_BASE_URL: "https://api.openai.com/v1" };
		assert.throws(() => assertBenchEnvironment(real), /real OpenAI API/);
		assert.doesNotThrow(() => assertBenchEnvironment({ ...real, BENCH_ALLOW_REAL_OPENAI: "1" }));
	});

	it("requires both URLs", () => {
		assert.throws(() => assertBenchEnvironment({ ...local, DATABASE_URL: "" }), /DATABASE_URL/);
		assert.throws(
			() => assertBenchEnvironment({ ...local, OPENAI_BASE_URL: undefined }),
			/OPENAI_BASE_URL/,
		);
	});
});
