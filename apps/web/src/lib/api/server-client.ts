import "server-only";

import { createApiClient } from "@lambda/api-client/client";

const apiUrl = () =>
	(process.env.API_URL ?? process.env.NEXT_PUBLIC_API_URL ?? "http://localhost:4000").replace(
		/\/$/,
		"",
	);

/**
 * Creates a server-side API client authenticated as the current user with
 * their WorkOS access token.
 */
export async function createServerApiClient() {
	// Imported lazily: the package is ESM-only, and the CJS test runner can only reach it via import().
	const { withAuth } = await import("@workos-inc/authkit-nextjs");
	const { accessToken } = await withAuth();
	const headers: Record<string, string> = accessToken
		? { authorization: `Bearer ${accessToken}` }
		: {};

	return createApiClient({ baseURL: apiUrl(), headers });
}
