import type { PrincipalResolver, ProPlanResolver } from "./auth-principal.js";
import type { JWTVerifyGetKey } from "jose";
import { createRemoteJWKSet, jwtVerify } from "jose";

const WORKOS_API_URL = "https://api.workos.com";

export function assertWorkOSConfigured(): string {
	const clientId = process.env.WORKOS_CLIENT_ID;
	if (!clientId) {
		throw new Error("WorkOS configuration requires WORKOS_CLIENT_ID.");
	}
	return clientId;
}

export type WorkOSPrincipalResolverOptions = {
	clientId: string;
	keys?: JWTVerifyGetKey;
};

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

export const resolveWorkOSPrincipal: PrincipalResolver = request => {
	defaultResolver ??= createWorkOSPrincipalResolver({ clientId: assertWorkOSConfigured() });
	return defaultResolver(request);
};

export const resolveWorkOSProPlan: ProPlanResolver = () => false;
