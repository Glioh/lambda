export interface DisplayUser {
	firstName: string | null;
	lastName: string | null;
	email: string;
}

export const displayNameFor = (user: DisplayUser | null | undefined): string => {
	if (!user) {
		return "Account";
	}

	const fullName = [user.firstName, user.lastName].filter(Boolean).join(" ").trim();
	return fullName || user.email.split("@")[0] || "Account";
};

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
