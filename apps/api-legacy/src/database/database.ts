import type { Repositories, TransactionRepositories, } from "./repositories/repositories.generated.js";
import type { PrismaClient } from "@prisma/client";
import { prisma } from "./client.js";
import { createRepositories, createTransactionRepositories, } from "./repositories/repositories.generated.js";

export type Database = Repositories & {
	transaction<T>(work: (repositories: TransactionRepositories) => Promise<T>): Promise<T>;
};

/**
 * Usage is excluded from application database transactions because
 * RateLimiterPrisma requires the root PrismaClient and manages its own Prisma
 * transaction.
 */
export function createDatabase(client: PrismaClient): Database {
	return {
		...createRepositories(client),
		transaction<T>(work: (repositories: TransactionRepositories) => Promise<T>) {
			return client.$transaction(transactionClient => {
				return work(createTransactionRepositories(transactionClient));
			});
		},
	};
}

export const database = createDatabase(prisma);
