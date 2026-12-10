import type { AgentRun } from "./generated/types/AgentRun";
import type { ExecuteAgentRunBody } from "./generated/types/ExecuteAgentRun";
import type { RunSummary } from "./generated/types/RunSummary";
import { isRunSummary } from "./agent-summary";
import { createClient } from "./generated/.kubb/client";
import { executeAgentRun } from "./generated/client/agent/executeAgentRun";
import { agentRunStatusEnum } from "./generated/types/AgentRun";

const terminalStatuses = new Set<AgentRun["status"]>([
	"succeeded",
	"failed",
	"budget_exhausted",
	"cancelled",
	"incomplete",
	"superseded",
]);

function hasOnlyKeys(value: Record<string, unknown>, allowed: string[]): boolean {
	return Object.keys(value).every(key => allowed.includes(key));
}

export interface AgentStreamHandlers {
	onState?: (run: AgentRun) => void;
	onProgress?: (summary: RunSummary) => void;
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
	let terminal = false;
	try {
		const response = await executeAgentRun({
			client: createClient({ baseURL: window.location.origin }),
			path: { runId },
			body: input,
			headers: { "Idempotency-Key": key },
			options: { credentials: "same-origin", signal },
		});
		if (!response.response.ok) throw new Error("Unable to execute agent run.");
		for await (const event of response.stream) {
			if (event.event === "agent.done.v1" && event.data === "[DONE]") {
				break;
			}
			if (
				event.event !== "agent.state.v1" &&
				event.event !== "agent.error.v1" &&
				event.event !== "agent.progress.v1"
			) {
				unconfirmed = true;
				handlers.onError?.("invalid_agent_stream");
				break;
			}
			let data: unknown;
			try {
				data = typeof event.data === "string" ? JSON.parse(event.data) : event.data;
			} catch {
				unconfirmed = true;
				handlers.onError?.("invalid_agent_stream");
				break;
			}
			if (
				!data ||
				typeof data !== "object" ||
				Array.isArray(data) ||
				(data as { version?: unknown }).version !== 1
			) {
				unconfirmed = true;
				handlers.onError?.("invalid_agent_stream");
				break;
			}
			if (event.event === "agent.progress.v1") {
				const progress = data as Record<string, unknown>;
				if (
					!hasOnlyKeys(progress, ["version", "runId", "summary"]) ||
					progress.runId !== runId ||
					!isRunSummary(progress.summary)
				) {
					unconfirmed = true;
					handlers.onError?.("invalid_agent_stream");
					break;
				}
				handlers.onProgress?.(progress.summary);
			} else if (event.event === "agent.state.v1") {
				const eventData = data as Record<string, unknown>;
				const run = eventData.run as AgentRun | undefined;
				const runData = run as Record<string, unknown> | undefined;
				if (
					!hasOnlyKeys(eventData, ["version", "run"]) ||
					!run ||
					typeof run !== "object" ||
					Array.isArray(run) ||
					!hasOnlyKeys(runData ?? {}, [
						"id",
						"chatId",
						"status",
						"outcome",
						"reason",
						"result",
						"$schema",
					]) ||
					run.id !== runId ||
					typeof run.chatId !== "string" ||
					!Object.hasOwn(agentRunStatusEnum, run.status) ||
					(run.outcome !== undefined && typeof run.outcome !== "string") ||
					(run.reason !== undefined &&
						(typeof run.reason !== "string" || run.reason.length > 128)) ||
					(run.result !== undefined &&
						(typeof run.result !== "string" || run.result.length > 32768)) ||
					(run.status !== "created" &&
						run.status !== "running" &&
						!terminalStatuses.has(run.status))
				) {
					unconfirmed = true;
					handlers.onError?.("invalid_agent_stream");
					break;
				}
				handlers.onState?.(run);
				terminal ||= terminalStatuses.has(run.status);
			} else {
				const eventData = data as Record<string, unknown>;
				const code = eventData.code;
				if (!hasOnlyKeys(eventData, ["version", "code"])) {
					unconfirmed = true;
					handlers.onError?.("invalid_agent_stream");
					break;
				}
				if (code !== "execution_failed" && code !== "persistence_unconfirmed") {
					unconfirmed = true;
					handlers.onError?.("invalid_agent_stream");
					break;
				}
				unconfirmed ||= code === "persistence_unconfirmed";
				handlers.onError?.(code);
			}
		}
		if (signal?.aborted) return { stopped: true, unconfirmed: unconfirmed || !terminal };
		return { stopped: false, unconfirmed: unconfirmed || !terminal };
	} catch (error) {
		if (signal?.aborted) return { stopped: true, unconfirmed: unconfirmed || !terminal };
		if (terminal) return { stopped: false, unconfirmed };
		throw error;
	}
}
