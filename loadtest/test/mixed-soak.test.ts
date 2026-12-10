import assert from "node:assert/strict";
import { describe, it } from "node:test";
import { distribution, memoryBytes, stability } from "../src/analyze-mixed-soak.js";

describe("mixed soak evidence gates", () => {
	it("normalizes Docker memory units without treating missing data as zero", () => {
		assert.equal(memoryBytes("1.5MiB"), 1.5 * 1024 ** 2);
		assert.equal(memoryBytes("2GiB"), 2 * 1024 ** 3);
		assert.throws(() => memoryBytes("N/A"), /unsupported memory/);
	});
	it("uses nearest rank and accepts empty distributions", () => {
		assert.equal(distribution(Array.from({ length: 100 }, (_, i) => 100 - i)).p99, 99);
		assert.equal(distribution([]).p50, null);
	});
	it("accepts stable resources, rejects sustained growth and refuses short evidence", () => {
		assert(
			stability(
				Array.from({ length: 60 }, (_, i) => 100 + (i % 4)),
				10,
			).pass,
		);
		assert(
			!stability(
				Array.from({ length: 60 }, (_, i) => 100 + i),
				10,
			).pass,
		);
		assert(
			!stability(
				Array.from({ length: 60 }, (_, i) => 100 + i / 10),
				10,
			).pass,
		);
		assert.throws(() => stability([1, 2], 10), /18 resource samples/);
	});
});
