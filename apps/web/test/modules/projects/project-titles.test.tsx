import assert from "node:assert/strict";
import { after, before, it, mock } from "node:test";
import type { ReactNode } from "react";
import { getProjectQueryKey, listMessagesQueryKey, listProjectsQueryKey, } from "@lambda/api-client/go/query";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createElement, Fragment } from "react";
import { renderToStaticMarkup } from "react-dom/server";

const passthrough = ({ children }: { children?: ReactNode }) =>
	createElement(Fragment, null, children);
const empty = () => null;
let streamEnded: (() => void) | undefined;
mock.module("next/navigation", {
	namedExports: { useRouter: () => ({}), usePathname: () => "/projects/project-1" },
});
mock.module("@/components/user-control", { namedExports: { UserControl: empty } });
mock.module("@/components/ui/sidebar", {
	namedExports: {
		SidebarTrigger: empty,
		SidebarMenuItem: passthrough,
		SidebarMenuButton: passthrough,
		SidebarMenuAction: passthrough,
		useSidebar: () => ({ isMobile: false }),
	},
});
mock.module("@/components/ui/dropdown-menu", {
	namedExports: {
		DropdownMenu: passthrough,
		DropdownMenuContent: passthrough,
		DropdownMenuTrigger: passthrough,
		DropdownMenuItem: ({ children, disabled }: { children?: ReactNode; disabled?: boolean }) =>
			createElement("button", { disabled }, children),
	},
});
mock.module("@/modules/shell/ui/components/rename-chat-dialog", {
	namedExports: { RenameChatDialog: empty },
});
mock.module("@/modules/shell/ui/components/delete-chat-dialog", {
	namedExports: { DeleteChatDialog: empty },
});
mock.module("@/modules/projects/ui/components/message-form", {
	namedExports: {
		MessageForm: ({ onMessageSent }: { onMessageSent: () => void }) => {
			streamEnded = onMessageSent;
			return null;
		},
	},
});

let ChatHeader: typeof import("@/modules/projects/ui/components/chat-header").ChatHeader;
let ChatListItem: typeof import("@/modules/shell/ui/components/chat-list-item").ChatListItem;
let MessagesContainer: typeof import("@/modules/projects/ui/components/messages-container").MessagesContainer;
before(async () => {
	({ ChatHeader } = await import("@/modules/projects/ui/components/chat-header"));
	({ ChatListItem } = await import("@/modules/shell/ui/components/chat-list-item"));
	({ MessagesContainer } = await import("@/modules/projects/ui/components/messages-container"));
});
after(() => mock.restoreAll());

const detailKey = getProjectQueryKey({ path: { projectId: "project-1" } });
const listKey = listProjectsQueryKey();
const name = "Can you help me understand binary search trees in Java";

function setup(titleFinalized: boolean) {
	const queryClient = new QueryClient({
		defaultOptions: {
			queries: { retry: false, staleTime: Infinity, gcTime: Infinity },
			mutations: { retry: false, gcTime: Infinity },
		},
	});
	const project = {
		id: "project-1",
		name,
		nameSource: titleFinalized ? "generated" : "default",
		chatId: "chat-1",
		createdAt: "2026-09-18T00:00:00.000Z",
		updatedAt: "2026-09-18T00:00:00.000Z",
	};
	queryClient.setQueryData(detailKey, project);
	queryClient.setQueryData(listKey, [project]);
	queryClient.setQueryData(listMessagesQueryKey({ path: { chatId: project.chatId } }), []);
	const render = (child: ReactNode) =>
		renderToStaticMarkup(<QueryClientProvider client={queryClient}>{child}</QueryClientProvider>);
	return { queryClient, project, render };
}

for (const titleFinalized of [false, true]) {
	it(`header and sidebar preserve the full title and enable rename (generated: ${titleFinalized})`, () => {
		const { queryClient, project, render } = setup(titleFinalized);
		try {
			for (const component of [
				createElement(ChatHeader, { projectId: project.id }),
				createElement(ChatListItem, {
					chat: { ...project, updatedAt: new Date(project.updatedAt) },
				}),
			]) {
				const markup = render(component);
				assert.ok(markup.includes(`title="${name}"`));
				assert.ok(markup.includes(`>${name}</span>`));
				assert.match(markup, /<button><svg[^]*?Rename<\/button>/);
			}
		} finally {
			queryClient.clear();
		}
	});
}

it("does not request automatic titles from the browser", () => {
	const { queryClient, render } = setup(false);
	try {
		render(createElement(MessagesContainer, { projectId: "project-1" }));
		assert.equal(queryClient.getMutationCache().getAll().length, 0);
		assert.ok(streamEnded, "composer delegates stream ownership to the container");
	} finally {
		queryClient.clear();
	}
});
