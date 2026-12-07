import assert from "node:assert/strict";
import { before, describe, it } from "node:test";
import type { PrincipalResolver } from "../../src/auth/auth-principal.js";
import type { FastifyRequest } from "fastify";
import type { JWTPayload, KeyLike } from "jose";
import { createLocalJWKSet, exportJWK, generateKeyPair, SignJWT } from "jose";
import { createWorkOSPrincipalResolver } from "../../src/auth/workos.js";

const CLIENT_ID = "client_test";
const ISSUER = `https://api.workos.com/user_management/${CLIENT_ID}`;
const KEY_ID = "key-1";

describe("WorkOS principal resolver", () => {
	let privateKey: KeyLike;
	let otherPrivateKey: KeyLike;
	let resolve: PrincipalResolver;

	before(async () => {
		const pair = await generateKeyPair("RS256");
		privateKey = pair.privateKey;
		otherPrivateKey = (await generateKeyPair("RS256")).privateKey;
		const jwk = { ...(await exportJWK(pair.publicKey)), kid: KEY_ID, alg: "RS256" };
		resolve = createWorkOSPrincipalResolver({
			clientId: CLIENT_ID,
			keys: createLocalJWKSet({ keys: [jwk] }),
		});
	});

	const sign = (
		claims: JWTPayload = {},
		options: { issuer?: string; expiresAt?: number | string; key?: KeyLike } = {},
	) =>
		new SignJWT({ sid: "session_1", client_id: CLIENT_ID, ...claims })
			.setProtectedHeader({ alg: "RS256", kid: KEY_ID })
			.setSubject("user_1")
			.setIssuer(options.issuer ?? ISSUER)
			.setIssuedAt()
			.setExpirationTime(options.expiresAt ?? "5m")
			.sign(options.key ?? privateKey);

	const requestWith = (authorization?: string) =>
		({ headers: authorization === undefined ? {} : { authorization } }) as FastifyRequest;

	it("accepts a valid access token", async () => {
		const principal = await resolve(requestWith(`Bearer ${await sign()}`));

		assert.deepEqual(principal, { userId: "user_1", sessionId: "session_1" });
	});

	it("rejects requests without a Bearer token", async () => {
		assert.equal(await resolve(requestWith()), null);
		assert.equal(await resolve(requestWith(`Basic ${await sign()}`)), null);
	});

	it("rejects a token from the wrong issuer", async () => {
		const token = await sign({}, { issuer: "https://api.workos.com/user_management/client_other" });

		assert.equal(await resolve(requestWith(`Bearer ${token}`)), null);
	});

	it("rejects a token for a different client", async () => {
		const token = await sign({ client_id: "client_other" });

		assert.equal(await resolve(requestWith(`Bearer ${token}`)), null);
	});

	it("rejects an expired token", async () => {
		const token = await sign({}, { expiresAt: Math.floor(Date.now() / 1000) - 60 });

		assert.equal(await resolve(requestWith(`Bearer ${token}`)), null);
	});

	it("rejects a token signed by an unknown key", async () => {
		const token = await sign({}, { key: otherPrivateKey });

		assert.equal(await resolve(requestWith(`Bearer ${token}`)), null);
	});

	it("rejects a token without a session id", async () => {
		const token = await sign({ sid: undefined });

		assert.equal(await resolve(requestWith(`Bearer ${token}`)), null);
	});
});
