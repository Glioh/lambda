import type { AgentRun } from "./generated/types/AgentRun";
import { createClient } from "./generated/.kubb/client";
import { observeAgentRun } from "./generated/client/agent/observeAgentRun";
import { agentRunStatusEnum } from "./generated/types/AgentRun";

const eventTypes = [
	"model.recorded",
	"approval.requested",
	"approval.decided",
	"tool.started",
	"tool.completed",
	"run.terminal",
] as const;

export interface AgentRunEvent {
	version: 1;
	seq: number;
	type: (typeof eventTypes)[number];
	name: string;
	detail?: string;
}

export interface AgentObserveHandlers {
	onEvent?: (event: AgentRunEvent, lastEventId: string) => void;
	onState?: (run: AgentRun) => void;
	onReconnect?: (attempt: number) => void;
	/** The server could not honor the cursor and replays from the first event. */
	onReset?: () => void;
}

export function isAgentEventId(value: string): boolean {
	return /^[0-9]{1,16}$/.test(value) && Number.isSafeInteger(Number(value));
}

function isRecord(value: unknown): value is Record<string, unknown> {
	return !!value && typeof value === "object" && !Array.isArray(value);
}

function onlyKeys(value: Record<string, unknown>, keys: string[]): boolean {
	return Object.keys(value).every(key => keys.includes(key));
}

function isRun(value: unknown, runId: string): value is AgentRun {
	return (
		isRecord(value) &&
		onlyKeys(value, ["$schema", "id", "chatId", "status", "outcome", "reason", "result"]) &&
		value.id === runId &&
		typeof value.chatId === "string" &&
		typeof value.status === "string" &&
		Object.hasOwn(agentRunStatusEnum, value.status) &&
		(value.outcome === undefined || typeof value.outcome === "string") &&
		(value.reason === undefined ||
			(typeof value.reason === "string" && value.reason.length <= 128)) &&
		(value.result === undefined ||
			(typeof value.result === "string" && value.result.length <= 32768))
	);
}

function pause(ms: number, signal?: AbortSignal): Promise<void> {
	return new Promise(resolve => {
		const finish = () => {
			clearTimeout(timer);
			signal?.removeEventListener("abort", finish);
			resolve();
		};
		const timer = setTimeout(finish, ms);
		signal?.addEventListener("abort", finish, { once: true });
		if (signal?.aborted) finish();
	});
}

/** Observation is read-only. Only an authoritative terminal state confirms completion. */
export async function observeDurableAgentRun(
	runId: string,
	handlers: AgentObserveHandlers,
	signal?: AbortSignal,
	lastEventId = "0",
): Promise<{ stopped: boolean; unconfirmed: boolean; lastEventId: string }> {
	if (!isAgentEventId(lastEventId)) throw new Error("Invalid agent event cursor.");
	let terminal = false;
	for (let attempt = 0; attempt <= 5 && !signal?.aborted; attempt++) {
		let invalid = false;
		try {
			const response = await observeAgentRun({
				client: createClient({ baseURL: window.location.origin }),
				path: { runId },
				headers: { "Last-Event-ID": lastEventId },
				credentials: "same-origin",
				signal,
			});
			for await (const frame of response.stream) {
				if (signal?.aborted) break;
				if (frame.event === "agent.done.v1" && frame.data === "[DONE]") break;
				const data: unknown = frame.data;
				if (!isRecord(data) || data.version !== 1) {
					invalid = true;
					break;
				}
				if (frame.event === "agent.event.v1") {
					if (
						!onlyKeys(data, ["version", "seq", "type", "name", "detail"]) ||
						!frame.id ||
						!isAgentEventId(frame.id) ||
						Number(frame.id) < 1 ||
						data.seq !== Number(frame.id) ||
						!eventTypes.includes(data.type as AgentRunEvent["type"]) ||
						typeof data.name !== "string" ||
						data.name.length > 128 ||
						(data.detail !== undefined &&
							(typeof data.detail !== "string" || data.detail.length > 128))
					) {
						invalid = true;
						break;
					}
					if (Number(frame.id) <= Number(lastEventId)) continue;
					handlers.onEvent?.(data as unknown as AgentRunEvent, frame.id);
					lastEventId = frame.id;
				} else if (
					frame.event === "agent.state.v1" &&
					onlyKeys(data, ["version", "run"]) &&
					isRun(data.run, runId)
				) {
					handlers.onState?.(data.run);
					terminal = data.run.status !== "running" && data.run.status !== "created";
					if (terminal) break;
				} else if (frame.event === "agent.cursor_reset.v1" && onlyKeys(data, ["version"])) {
					lastEventId = "0";
					handlers.onReset?.();
				} else if (frame.event === "agent.error.v1" && data.code === "observation_unavailable") {
					break;
				} else {
					invalid = true;
					break;
				}
			}
		} catch (error) {
			// Auth, deleted runs and invalid/expired cursors need reconciliation, not retries.
			if (isRecord(error) && typeof error.status === "number" && error.status < 500) invalid = true;
		}
		if (invalid) throw new Error("Unable to observe agent run. Refresh to reconcile its state.");
		if (terminal || signal?.aborted) break;
		if (attempt < 5) {
			handlers.onReconnect?.(attempt + 1);
			await pause(Math.min(250 * 2 ** attempt, 4000), signal);
		}
	}
	return { stopped: !!signal?.aborted, unconfirmed: !terminal, lastEventId };
}
