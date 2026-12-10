import type { AgentApproval } from "@lambda/api-client/types";
import { decideAgentApproval, detachAgentRun, startAgentRun } from "@lambda/api-client";
import { isAgentEventId } from "@lambda/api-client/agent-observe";

export function durableRunsAvailable(capabilities: unknown): boolean {
	return (
		!!capabilities &&
		typeof capabilities === "object" &&
		"enabled" in capabilities &&
		capabilities.enabled === true &&
		"durable" in capabilities &&
		capabilities.durable === true
	);
}

export function storedDurableRun(chatId: string): string {
	try {
		return sessionStorage.getItem(`agent-durable:${chatId}`) ?? "";
	} catch {
		return "";
	}
}

export function storedEventId(runId: string): string {
	try {
		const cursor = sessionStorage.getItem(`agent-cursor:${runId}`) ?? "0";
		return isAgentEventId(cursor) ? cursor : "0";
	} catch {
		return "0";
	}
}

export function rememberDurableRun(chatId: string, runId: string): boolean {
	try {
		sessionStorage.setItem(`agent-durable:${chatId}`, runId);
		return true;
	} catch {
		return false;
	}
}

export function rememberEventId(runId: string, cursor: string): boolean {
	try {
		sessionStorage.setItem(`agent-cursor:${runId}`, cursor);
		return true;
	} catch {
		return false;
	}
}

/** Retain admission identity before detach; never automatically repeat either mutation. */
export async function startDurableRun(
	chatId: string,
	task: string,
	onAdmitted: (runId: string) => void,
	dependencies = { startAgentRun, detachAgentRun },
): Promise<void> {
	const key = crypto.randomUUID();
	const body = { task, scenario: "batch" as const };
	const { data: run } = await dependencies.startAgentRun({
		body: { chatId, ...body },
		headers: { "Idempotency-Key": key },
	});
	onAdmitted(run.id);
	await dependencies.detachAgentRun({
		path: { runId: run.id },
		body,
		headers: { "Idempotency-Key": key },
	});
}

export async function decideDurableApproval(
	runId: string,
	approval: AgentApproval,
	decision: "approve" | "deny",
	decide = decideAgentApproval,
) {
	return decide({
		path: { runId, approvalId: approval.id },
		body: { decision, argumentDigest: approval.argumentDigest },
	});
}
