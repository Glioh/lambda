import assert from "node:assert/strict";
import { it } from "node:test";
import { createElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { AgentRunResult } from "@/modules/projects/ui/components/agent-panel";

it("renders an empty incomplete outcome and treats generated text as text", () => {
	const empty = renderToStaticMarkup(
		createElement(AgentRunResult, {
			run: { id: "run-1", chatId: "chat-1", status: "incomplete" },
			summary: null,
		}),
	);
	assert.match(empty, /incomplete/);
	assert.match(empty, /No answer was saved/);
	const partial = renderToStaticMarkup(
		createElement(AgentRunResult, {
			run: { id: "run-1", chatId: "chat-1", status: "failed", result: "<script>secret()</script>" },
			summary: null,
		}),
	);
	assert.match(partial, /&lt;script&gt;/);
	assert.doesNotMatch(partial, /<script>/);
});
