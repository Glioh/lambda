const resources = ["/api/projects", "/api/chats", "/api/attachments"];

// Resolve at request time so one standalone image works with different private API origins.
export function proxyTarget(pathname: string, search: string) {
	if (
		pathname !== "/api/usage" &&
		!resources.some(path => pathname === path || pathname.startsWith(`${path}/`))
	)
		return null;

	const target = new URL(process.env.API_URL ?? "http://localhost:4000");
	target.pathname = pathname;
	target.search = search;
	return target;
}
