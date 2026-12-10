import assert from "node:assert/strict";
import { it } from "node:test";
import type { AgentApproval } from "@lambda/api-client/types";
import { getAgentCapabilitiesQueryKey } from "@lambda/api-client/query";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { AgentApprovals, DurableAgentPanel, } from "@/modules/projects/ui/components/durable-agent-panel";

const pending: AgentApproval = {
	id: "approval-1",
	action: "Create <issue>",
	target: "Glioh/lambda",
	impact: "Public write",
	toolName: "github.create_issue",
	toolVersion: "v1",
	argumentDigest: "a".repeat(64),
	expiresAt: "2099-01-01T00:00:00Z",
	state: "pending",
};

it("shows exact action, target, impact, tool version, expiry and digest with both decision buttons", () => {
	const html = renderToStaticMarkup(
		createElement(AgentApprovals, {
			approvals: [pending],
			busy: false,
			disabled: false,
			onDecide: () => {},
		}),
	);
	for (const text of [
		"Create &lt;issue&gt;",
		pending.target,
		pending.impact,
		pending.toolName,
		pending.toolVersion,
		pending.expiresAt,
		pending.argumentDigest,
		"Approve",
		"Deny",
	]) {
		assert.ok(html.includes(text), text);
	}
	assert.doesNotMatch(html, /disabled=""/);
});

it("hides resolved approvals and disables expired, busy or unavailable decisions", () => {
	for (const props of [
		{
			approvals: [{ ...pending, expiresAt: "2000-01-01T00:00:00Z" }],
			busy: false,
			disabled: false,
		},
		{ approvals: [pending], busy: true, disabled: false },
		{ approvals: [pending], busy: false, disabled: true },
	]) {
		const html = renderToStaticMarkup(
			createElement(AgentApprovals, { ...props, onDecide: () => {} }),
		);
		assert.equal((html.match(/disabled=""/g) ?? []).length, 2);
	}
	assert.equal(
		renderToStaticMarkup(
			createElement(AgentApprovals, {
				approvals: [{ ...pending, state: "consumed" }],
				busy: false,
				disabled: false,
				onDecide: () => {},
			}),
		),
		"",
	);
});

it("does not expose durable start for the current capabilities response; explicit durable enables it", () => {
	for (const available of [false, true]) {
		const cache = new QueryClient({
			defaultOptions: { queries: { retry: false, staleTime: Infinity, gcTime: Infinity } },
		});
		cache.setQueryData(getAgentCapabilitiesQueryKey(), {
			enabled: true,
			paid: false,
			requestOwned: true,
			...(available ? { durable: true } : {}),
		});
		const html = renderToStaticMarkup(
			createElement(
				QueryClientProvider,
				{ client: cache },
				createElement(DurableAgentPanel, {
					chatId: "chat-1",
					onComplete: async () => {},
				}),
			),
		);
		assert.equal(html.includes("Run durably"), available);
		cache.clear();
	}
});
