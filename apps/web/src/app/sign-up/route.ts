import { getSignUpUrl } from "@workos-inc/authkit-nextjs";
import { redirect } from "next/navigation";

/** Starts AuthKit sign-up. A route handler because `getSignUpUrl()` sets a PKCE cookie. */
export async function GET() {
	redirect(await getSignUpUrl());
}
