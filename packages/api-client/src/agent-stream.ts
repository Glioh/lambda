import type { ExecuteAgentRunBody } from "./generated/types/ExecuteAgentRun";
import { createClient } from "./generated/.kubb/client";
import { executeAgentRun } from "./generated/client/agent/executeAgentRun";

export interface AgentStreamHandlers {
	onState?: (run: {
		id: string;
		chatId: string;
		status: string;
		outcome?: string;
		reason?: string;
		result?: string;
	}) => void;
	onError?: (code: string) => void;
}

export async function streamAgentRun(
	runId: string,
	key: string,
	input: ExecuteAgentRunBody,
	handlers: AgentStreamHandlers,
	signal?: AbortSignal,
): Promise<{ stopped: boolean; unconfirmed: boolean }> {
	let unconfirmed = false;
	try {
		const response = await executeAgentRun({
			client: createClient({ baseURL: window.location.origin }),
			path: { runId },
			body: input,
			headers: { "Idempotency-Key": key },
			options: { credentials: "same-origin", signal },
		});
		if (!response.response.ok) throw new Error("Unable to execute agent run.");
		let terminal = false;
		for await (const event of response.stream) {
			if (event.event === "agent.done.v1" && event.data === "[DONE]") {
				break;
			}
			const data = (typeof event.data === "string" ? JSON.parse(event.data) : event.data) as {
				code?: string;
				run?: Parameters<NonNullable<AgentStreamHandlers["onState"]>>[0];
			};
			if (event.event === "agent.state.v1" && data.run) {
				handlers.onState?.(data.run);
				terminal = !["created", "running"].includes(data.run.status);
			}
			if (event.event === "agent.error.v1") {
				unconfirmed = data.code === "persistence_unconfirmed";
				handlers.onError?.(data.code ?? "execution_failed");
			}
		}
		return { stopped: false, unconfirmed: unconfirmed || !terminal };
	} catch (error) {
		if (signal?.aborted) return { stopped: true, unconfirmed: false };
		throw error;
	}
}
