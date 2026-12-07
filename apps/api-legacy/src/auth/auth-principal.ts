import type { FastifyRequest } from "fastify";

export type AuthPrincipal = {
	userId: string;
	sessionId: string | null;
};

export type PrincipalResolver = (
	request: FastifyRequest,
) => AuthPrincipal | null | Promise<AuthPrincipal | null>;

export type ProPlanResolver = (request: FastifyRequest) => boolean | Promise<boolean>;
