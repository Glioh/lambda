import { getSignInUrl } from "@workos-inc/authkit-nextjs";
import { redirect } from "next/navigation";

/**
 * Starts AuthKit sign-in. A route handler rather than a page because
 * `getSignInUrl()` sets a PKCE cookie. Also the WorkOS "Initiate login URI".
 */
export async function GET() {
	redirect(await getSignInUrl());
}
