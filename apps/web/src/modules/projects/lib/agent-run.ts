import type { AgentRun, RunSummary } from "@lambda/api-client/types";
import { cancelAgentRun, getAgentRun, getAgentSummary, startAgentRun } from "@lambda/api-client";
import { streamAgentRun } from "@lambda/api-client/agent-stream";

/** One execution POST per explicit start; stream loss only reads authoritative state. */
export async function executePreviewRun(
	chatId: string,
	task: string,
	signal: AbortSignal,
	onRun: (run: AgentRun) => void,
	onProgress: (summary: RunSummary) => void,
	dependencies = { startAgentRun, streamAgentRun, getAgentRun, getAgentSummary, cancelAgentRun },
): Promise<void> {
	const key = crypto.randomUUID();
	// Do not abort the admission response: retain its run identity so Stop can cancel it.
	const { data: run } = await dependencies.startAgentRun({
		body: { chatId, task, scenario: "batch" },
		headers: { "Idempotency-Key": key },
	});
	if (signal.aborted) {
		await dependencies.cancelAgentRun({ path: { runId: run.id } });
		return;
	}
	onRun(run);
	let streamFailed = false;
	try {
		const stream = await dependencies.streamAgentRun(
			run.id,
			key,
			{ task, scenario: "batch" },
			{ onState: onRun, onProgress },
			signal,
		);
		streamFailed = stream.unconfirmed;
	} catch {
		streamFailed = true;
	} finally {
		// Explicit Stop and unmount both cancel; a read after this never starts execution.
		if (signal.aborted)
			await dependencies.cancelAgentRun({ path: { runId: run.id } }).catch(() => undefined);
	}
	const { data: current } = await dependencies.getAgentRun({ path: { runId: run.id } });
	onRun(current);
	onProgress((await dependencies.getAgentSummary({ path: { runId: run.id } })).data);
	if (streamFailed && (current.status === "running" || current.status === "created")) {
		throw new Error("Execution outcome is unconfirmed. Check status before starting another run.");
	}
}
