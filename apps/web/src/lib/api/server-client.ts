import "server-only";

import { createApiClient } from "@lambda/api-client/go/client";

const apiUrl = () =>
	(process.env.API_URL ?? process.env.NEXT_PUBLIC_API_URL ?? "http://localhost:4000").replace(
		/\/$/,
		"",
	);

export async function createServerApiClient() {
	// Imported lazily: the package is ESM-only, and the CJS test runner can only reach it via import().
	const { withAuth } = await import("@workos-inc/authkit-nextjs");
	const { accessToken } = await withAuth();
	const headers: Record<string, string> = accessToken
		? { authorization: `Bearer ${accessToken}` }
		: {};

	return createApiClient({ baseURL: apiUrl(), headers });
}
