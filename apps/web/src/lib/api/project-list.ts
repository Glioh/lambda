import type { ProjectWorkspace } from "@lambda/api-client/go/types";
import { listProjects } from "@lambda/api-client/go";
import { listProjectsQueryOptions as pageOptions } from "@lambda/api-client/go/query";

/** Preserve the existing full sidebar while Go serves cursor-based pages. */
export function allProjectsQueryOptions(config: Parameters<typeof pageOptions>[1] = {}) {
	return {
		...pageOptions({}, config),
		queryFn: async ({ signal }: { signal: AbortSignal }) => {
			const items: ProjectWorkspace[] = [];
			let cursor: string | undefined;
			do {
				const { data } = await listProjects({
					...config,
					query: { cursor },
					signal: config.signal ?? signal,
					throwOnError: true,
				});
				items.push(...(data.items ?? []));
				cursor = data.nextCursor ?? undefined;
			} while (cursor);
			return { items, nextCursor: null };
		},
	};
}
