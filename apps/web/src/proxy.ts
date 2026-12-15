import type { NextRequest } from "next/server";
import { applyResponseHeaders, authkit, AUTHKIT_REQUEST_HEADERS, handleAuthkitHeaders, partitionAuthkitHeaders, } from "@workos-inc/authkit-nextjs";
import { NextResponse } from "next/server";
import { proxyTarget } from "./lib/api/proxy-target";

const PUBLIC_PATHS = ["/", "/pricing", "/sign-in", "/sign-up", "/callback", "/api"];

const PKCE_COOKIE_PREFIX = "wos-auth-verifier";

const matches = (pathname: string, paths: string[]) =>
	paths.some(path => pathname === path || pathname.startsWith(`${path}/`));

export default async function proxy(request: NextRequest) {
	const { session, headers, authorizationUrl } = await authkit(request);
	const { pathname } = request.nextUrl;
	const owner = process.env.LAMBDA_OWNER_ID;
	if (process.env.LAMBDA_PRIVATE_STAGING === "1" && !owner) {
		return new NextResponse("Forbidden", { status: 403 });
	}
	if (owner && session.user && session.user.id !== owner) {
		return new NextResponse("Forbidden", { status: 403 });
	}

	const target = proxyTarget(pathname, request.nextUrl.search);
	if (target) {
		return forwardToApi(request, target, headers, session.accessToken);
	}

	if (!matches(pathname, PUBLIC_PATHS) && !session.user && authorizationUrl) {
		return handleAuthkitHeaders(request, headers, { redirect: authorizationUrl });
	}

	return handleAuthkitHeaders(request, headers);
}

/**
 * The API can't read the sealed `wos-session` cookie (only this app holds the
 * cookie password), so the proxy converts the session into a Bearer access
 * token on the rewritten request. The token never reaches the browser, and
 * `authkit()` has already refreshed it if it was close to expiring.
 */
function forwardToApi(
	request: NextRequest,
	target: URL,
	authkitHeaders: Headers,
	accessToken?: string,
) {
	const headers = new Headers(authkitHeaders);
	if (!accessToken) {
		// `authkit()` prepares a sign-in PKCE cookie when there's no session, but
		// an API call never redirects to sign-in, so don't set it.
		const setCookies = headers.getSetCookie();
		headers.delete("set-cookie");
		for (const cookie of setCookies) {
			if (!cookie.startsWith(PKCE_COOKIE_PREFIX)) headers.append("set-cookie", cookie);
		}
	}

	const { requestHeaders, responseHeaders } = partitionAuthkitHeaders(request, headers);
	for (const name of AUTHKIT_REQUEST_HEADERS) requestHeaders.delete(name);
	if (accessToken) {
		requestHeaders.set("authorization", `Bearer ${accessToken}`);
	} else {
		requestHeaders.delete("authorization");
	}

	return applyResponseHeaders(
		NextResponse.rewrite(target, { request: { headers: requestHeaders } }),
		responseHeaders,
	);
}

export const config = {
	matcher: [
		// Skip Next.js internals and all static files, unless found in search params
		"/((?!_next|[^?]*\\.(?:html?|css|js(?!on)|jpe?g|webp|png|gif|svg|ttf|woff2?|ico|csv|docx?|xlsx?|zip|webmanifest)).*)",
		// Always run for API routes
		"/api(.*)",
	],
};
