/** The WorkOS user fields the account controls display. */
export interface DisplayUser {
	firstName: string | null;
	lastName: string | null;
	email: string;
}

/**
 * The user's full name, falling back to the local part of their email.
 * @param {DisplayUser | null | undefined} user - The signed-in user.
 * @returns {string} A name to show, or "Account" when there's no user.
 */
export const displayNameFor = (user: DisplayUser | null | undefined): string => {
	if (!user) {
		return "Account";
	}

	const fullName = [user.firstName, user.lastName].filter(Boolean).join(" ").trim();
	return fullName || user.email.split("@")[0] || "Account";
};

/**
 * Derives up to two initials for the avatar fallback.
 * @param {DisplayUser | null | undefined} user - The signed-in user.
 * @returns {string} One or two uppercase initials.
 */
export const initialsFor = (user: DisplayUser | null | undefined): string => {
	const source = user ? displayNameFor(user) : "";
	const parts = source.split(/[\s._-]+/).filter(Boolean);

	if (parts.length === 0) {
		return "?";
	}

	return parts
		.slice(0, 2)
		.map(part => part[0]?.toUpperCase() ?? "")
		.join("");
};
