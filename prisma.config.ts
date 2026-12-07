import { config } from "dotenv";
import { defineConfig, env } from "prisma/config";

// The legacy schema lives in its own database; .env.legacy wins over .env.
config({ path: [".env.legacy", ".env"] });

export default defineConfig({
	schema: "prisma/schema.prisma",
	engine: "classic",
	datasource: {
		url: env("DATABASE_URL"),
	},
});
