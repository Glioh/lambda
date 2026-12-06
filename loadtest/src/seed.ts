/**
 * Resets the benchmark database and seeds simulated Users with Project Workspaces of
 * varied history length, then writes `.data/users.json` and `.data/image.json` for the
 * load generators.
 *
 * SEED_USERS (default 500), SEED_PROJECTS_MAX (default 12), SEED_MESSAGES_MAX (default 40),
 * SEED_PRO_RATIO (default 1: every User is Pro so Credits rarely run out mid-run).
 */

import { randomBytes, randomUUID } from "node:crypto";
import type { BenchUser } from "./bench-data.js";
import type { Prisma } from "@prisma/client";
import { PrismaClient } from "@prisma/client";
import { DATA_DIR, writeJson } from "./bench-data.js";
import { assertBenchEnvironment } from "./guard.js";

assertBenchEnvironment();

const USERS = Number(process.env.SEED_USERS ?? 500);
const PROJECTS_MAX = Number(process.env.SEED_PROJECTS_MAX ?? 12);
const MESSAGES_MAX = Number(process.env.SEED_MESSAGES_MAX ?? 40);
const PRO_RATIO = Number(process.env.SEED_PRO_RATIO ?? 1);
const BATCH = 5_000;

const SENTENCE =
	"Lambda keeps each chat isolated so the context window only carries messages from this conversation. ";

const between = (min: number, max: number) => min + Math.floor(Math.random() * (max - min + 1));
const text = (minChars: number, maxChars: number) => {
	const length = between(minChars, maxChars);
	return SENTENCE.repeat(Math.ceil(length / SENTENCE.length)).slice(0, length);
};

const prisma = new PrismaClient();

await prisma.$executeRawUnsafe(
	'TRUNCATE "Attachment", "Message", "Project", "Usage" RESTART IDENTITY CASCADE',
);

const users: BenchUser[] = [];
const projects: Prisma.ProjectCreateManyInput[] = [];
const messages: Prisma.MessageCreateManyInput[] = [];
const now = Date.now();

for (let userIndex = 0; userIndex < USERS; userIndex += 1) {
	const user: BenchUser = {
		userId: `bench_user_${String(userIndex).padStart(5, "0")}`,
		plan: Math.random() < PRO_RATIO ? "pro" : "free",
		projectIds: [],
	};

	const projectCount = between(1, PROJECTS_MAX);
	for (let projectIndex = 0; projectIndex < projectCount; projectIndex += 1) {
		const projectId = randomUUID();
		const startedAt = now - between(1, 60) * 86_400_000;
		const messageCount = between(1, Math.max(1, Math.floor(MESSAGES_MAX / 2))) * 2;

		for (let messageIndex = 0; messageIndex < messageCount; messageIndex += 1) {
			const isUser = messageIndex % 2 === 0;
			messages.push({
				id: randomUUID(),
				projectId,
				role: isUser ? "USER" : "ASSISTANT",
				type: "RESULT",
				content: isUser ? text(20, 600) : text(200, 3_000),
				createdAt: new Date(startedAt + messageIndex * 60_000),
			});
		}

		projects.push({
			id: projectId,
			userId: user.userId,
			name: `Seeded chat ${projectIndex + 1}`,
			titleFinalized: true,
			createdAt: new Date(startedAt),
			updatedAt: new Date(startedAt + messageCount * 60_000),
		});
		user.projectIds.push(projectId);
	}

	users.push(user);
}

for (let index = 0; index < projects.length; index += BATCH) {
	await prisma.project.createMany({ data: projects.slice(index, index + BATCH) });
}
for (let index = 0; index < messages.length; index += BATCH) {
	await prisma.message.createMany({ data: messages.slice(index, index + BATCH) });
}
await prisma.$executeRawUnsafe('ANALYZE "Project", "Message"');
await prisma.$disconnect();

// A PNG-signed payload (~150 KB) that passes the API's magic-byte attachment validation.
const pngSignature = Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]);
const image = {
	mimeType: "image/png",
	data: Buffer.concat([pngSignature, randomBytes(150_000)]).toString("base64"),
	width: 1024,
	height: 768,
};

writeJson(DATA_DIR, "users.json", users);
writeJson(DATA_DIR, "image.json", image);

console.log(
	`Seeded ${users.length} users, ${projects.length} projects, ${messages.length} messages.`,
);
