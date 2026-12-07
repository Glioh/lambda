import type { PrincipalResolver, ProPlanResolver } from "./auth-principal.js";
import type { JWTVerifyGetKey } from "jose";
import { createRemoteJWKSet, jwtVerify } from "jose";

const WORKOS_API_URL = "https://api.workos.com";

/** Returns the WorkOS client id, throwing when it isn't configured. */
export function assertWorkOSConfigured(): string {
	const clientId = process.env.WORKOS_CLIENT_ID;
	if (!clientId) {
		throw new Error("WorkOS configuration requires WORKOS_CLIENT_ID.");
	}
	return clientId;
}

export type WorkOSPrincipalResolverOptions = {
	clientId: string;
	/** Signing keys; defaults to the client's WorkOS JWKS endpoint. */
	keys?: JWTVerifyGetKey;
};

/**
 * Resolves Lambda's principal from a WorkOS AuthKit access token sent as
 * `Authorization: Bearer <token>`. The web proxy converts its session cookie
 * into that header, so this never reads cookies.
 */
export function createWorkOSPrincipalResolver(
	options: WorkOSPrincipalResolverOptions,
): PrincipalResolver {
	const { clientId } = options;
	const issuer = `${WORKOS_API_URL}/user_management/${clientId}`;
	const keys =
		options.keys ?? createRemoteJWKSet(new URL(`${WORKOS_API_URL}/sso/jwks/${clientId}`));

	return async request => {
		const token = bearerToken(request.headers.authorization);
		if (!token) {
			return null;
		}

		try {
			// WorkOS access tokens carry no `aud`; `client_id` binds them to this application.
			const { payload } = await jwtVerify(token, keys, { issuer, algorithms: ["RS256"] });
			const { sub, sid } = payload;
			if (payload.client_id !== clientId || typeof sub !== "string" || !sub) {
				return null;
			}
			if (typeof sid !== "string" || !sid) {
				return null;
			}

			return { userId: sub, sessionId: sid };
		} catch {
			return null;
		}
	};
}

function bearerToken(header: string | undefined): string | null {
	const match = header?.match(/^Bearer\s+(\S+)\s*$/i);
	return match?.[1] ?? null;
}

let defaultResolver: PrincipalResolver | undefined;

/** Resolves the principal against the configured WorkOS client, sharing one JWKS cache. */
export const resolveWorkOSPrincipal: PrincipalResolver = request => {
	defaultResolver ??= createWorkOSPrincipalResolver({ clientId: assertWorkOSConfigured() });
	return defaultResolver(request);
};

/**
 * WorkOS has no per-user billing (ADR 0005), so nobody is Pro until Lambda owns
 * Plan state. The Go API replaces this resolver.
 */
export const resolveWorkOSProPlan: ProPlanResolver = () => false;
