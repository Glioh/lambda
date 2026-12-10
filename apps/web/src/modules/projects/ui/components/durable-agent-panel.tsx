"use client";

import { useEffect, useMemo, useRef, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import type { AgentApproval } from "@lambda/api-client/types";
import { cancelAgentRun } from "@lambda/api-client";
import { observeDurableAgentRun } from "@lambda/api-client/agent-observe";
import type { AgentRunEvent } from "@lambda/api-client/agent-observe";
import { getAgentCapabilitiesQueryOptions, getAgentRunQueryOptions, getAgentSummaryQueryOptions, listAgentApprovalsQueryOptions, } from "@lambda/api-client/query";
import { Button } from "@/components/ui/button";
import { decideDurableApproval, durableRunsAvailable, rememberDurableRun, rememberEventId, startDurableRun, storedDurableRun, storedEventId, } from "../../lib/durable-run";
import { AgentRunResult } from "./agent-panel";

export function AgentApprovals({
	approvals,
	busy,
	disabled,
	onDecide,
}: {
	approvals: AgentApproval[];
	busy: boolean;
	disabled: boolean;
	onDecide: (approval: AgentApproval, decision: "approve" | "deny") => void;
}) {
	return approvals
		.filter(approval => approval.state === "pending")
		.map(approval => (
			<section
				key={approval.id}
				aria-label="Pending approval"
				className="space-y-1 rounded border p-2 text-sm"
			>
				<p>Action: {approval.action}</p>
				<p>Target: {approval.target}</p>
				<p>Impact: {approval.impact}</p>
				<p>
					Tool: {approval.toolName} · Version: {approval.toolVersion}
				</p>
				<p>Expires: {approval.expiresAt}</p>
				<p className="break-all">Argument digest: {approval.argumentDigest}</p>
				{(["approve", "deny"] as const).map(decision => (
					<Button
						key={decision}
						type="button"
						size="sm"
						variant="outline"
						disabled={
							busy ||
							disabled ||
							!Number.isFinite(Date.parse(approval.expiresAt)) ||
							Date.parse(approval.expiresAt) <= Date.now()
						}
						onClick={() => onDecide(approval, decision)}
					>
						{decision === "approve" ? "Approve" : "Deny"}
					</Button>
				))}
			</section>
		));
}

export function DurableAgentPanel({
	chatId,
	onComplete,
	disabled = false,
}: {
	chatId: string;
	onComplete: () => Promise<void>;
	disabled?: boolean;
}) {
	const cache = useQueryClient();
	const { data: capabilities } = useQuery(getAgentCapabilitiesQueryOptions());
	const [runId, setRunId] = useState("");
	const [task, setTask] = useState("");
	const [busy, setBusy] = useState(false);
	const mutation = useRef(false);
	const [error, setError] = useState("");
	const [warning, setWarning] = useState("");
	const [connection, setConnection] = useState("");
	const [events, setEvents] = useState<AgentRunEvent[]>([]);
	const [observer, setObserver] = useState(0);
	const completed = useRef("");
	const cursor = useRef({ runId: "", value: "0" });
	const runOptions = useMemo(() => getAgentRunQueryOptions({ path: { runId } }), [runId]);
	const summaryOptions = useMemo(() => getAgentSummaryQueryOptions({ path: { runId } }), [runId]);
	const approvalOptions = useMemo(
		() => listAgentApprovalsQueryOptions({ path: { runId } }),
		[runId],
	);
	const { data: run, isError: runError } = useQuery({
		...runOptions,
		enabled: !!runId,
		retry: false,
		refetchInterval: query =>
			query.state.data && !["running", "created"].includes(query.state.data.status) ? false : 2000,
	});
	const terminal = !!run && run.status !== "running" && run.status !== "created";
	const { data: summary } = useQuery({
		...summaryOptions,
		enabled: !!runId,
		retry: false,
		refetchInterval: terminal ? false : 2000,
	});
	const {
		data: approvalData,
		isError: approvalError,
		refetch: refreshApprovals,
	} = useQuery({
		...approvalOptions,
		enabled: !!runId,
		retry: false,
		refetchInterval: terminal ? false : 2000,
	});

	useEffect(() => {
		let disposed = false;
		// Restore after hydration; storage can be disabled by the browser.
		void Promise.resolve().then(() => {
			if (!disposed) setRunId(storedDurableRun(chatId));
		});
		return () => {
			disposed = true;
		};
	}, [chatId]);

	useEffect(() => {
		if (!runId || busy) return;
		const abort = new AbortController();
		if (cursor.current.runId !== runId) cursor.current = { runId, value: storedEventId(runId) };
		void observeDurableAgentRun(
			runId,
			{
				onReset: () => {
					cursor.current = { runId, value: "0" };
					rememberEventId(runId, "0");
					setEvents([]);
				},
				onEvent: (event, eventId) => {
					cursor.current = { runId, value: eventId };
					if (!rememberEventId(runId, eventId))
						setWarning("Session storage unavailable. Reopening may replay progress.");
					setEvents(previous =>
						[...previous.filter(item => item.seq !== event.seq), event].slice(-50),
					);
					setConnection("Observing progress");
					if (event.type.startsWith("approval."))
						void cache.invalidateQueries({ queryKey: approvalOptions.queryKey });
				},
				onState: current => {
					cache.setQueryData(runOptions.queryKey, current);
				},
				onReconnect: attempt => setConnection(`Reconnecting observer (${attempt}/5)`),
			},
			abort.signal,
			cursor.current.value,
		)
			.then(result => {
				if (abort.signal.aborted) return;
				cursor.current = { runId, value: result.lastEventId };
				setConnection(
					result.unconfirmed
						? "Observation interrupted. Refresh status or reconnect."
						: "Observation complete",
				);
			})
			.catch(() => {
				if (!abort.signal.aborted)
					setConnection("Observation unavailable. Refresh status or reconnect.");
			});
		// Leaving closes observation only. Cancellation always requires the explicit action below.
		return () => abort.abort();
	}, [runId, busy, observer, cache, runOptions.queryKey, approvalOptions.queryKey]);

	useEffect(() => {
		if (!terminal || completed.current === runId) return;
		completed.current = runId;
		void Promise.all([
			cache.invalidateQueries({ queryKey: summaryOptions.queryKey }),
			cache.invalidateQueries({ queryKey: approvalOptions.queryKey }),
			onComplete(),
		]).catch(() => setError("Run finished. Refresh the Chat to load the saved result."));
	}, [terminal, runId, cache, onComplete, summaryOptions.queryKey, approvalOptions.queryKey]);

	async function act(action: () => Promise<void>) {
		if (mutation.current) return;
		mutation.current = true;
		setBusy(true);
		setError("");
		try {
			await action();
		} catch {
			setError("Request could not be confirmed. Refresh status before taking another action.");
		} finally {
			await Promise.all([
				cache.invalidateQueries({ queryKey: runOptions.queryKey }),
				cache.invalidateQueries({ queryKey: approvalOptions.queryKey }),
			]);
			mutation.current = false;
			setBusy(false);
		}
	}

	if (!durableRunsAvailable(capabilities) && !runId) return null;
	return (
		<section aria-label="Durable agent run" className="mb-3 space-y-2 rounded-lg border p-3">
			<p className="text-sm">
				Durable demo · $0. Leaving this page keeps the run running. Chat edits, retries and new
				messages supersede it.
			</p>
			{durableRunsAvailable(capabilities) && (!runId || terminal) && (
				<form
					className="space-y-2"
					onSubmit={event => {
						event.preventDefault();
						if (disabled || !task.trim() || error) return;
						void act(async () => {
							setEvents([]);
							await startDurableRun(chatId, task, id => {
								if (!rememberDurableRun(chatId, id))
									setWarning(`Session storage unavailable. Keep this run ID to resume: ${id}`);
								setRunId(id);
							});
						});
					}}
				>
					<label className="block text-sm">
						Durable task
						<textarea
							className="mt-1 w-full rounded border p-2"
							value={task}
							onChange={event => setTask(event.target.value)}
							maxLength={32768}
							required
							disabled={busy || disabled}
						/>
					</label>
					<Button type="submit" size="sm" disabled={busy || disabled || !task.trim() || !!error}>
						Run durably
					</Button>
				</form>
			)}
			{warning && <p role="status">{warning}</p>}
			{error && <p role="alert">{error}</p>}
			{runId && (
				<>
					<p className="break-all text-sm">Run: {runId}</p>
					<p role="status">{connection}</p>
					{runError && (
						<p role="alert">Run unavailable. It may have been deleted or access revoked.</p>
					)}
					{approvalError && <p role="alert">Approvals unavailable. Refresh before deciding.</p>}
					<Button
						type="button"
						size="sm"
						variant="outline"
						disabled={busy}
						onClick={() => {
							setObserver(value => value + 1);
							void cache.invalidateQueries({ queryKey: runOptions.queryKey });
							void refreshApprovals();
						}}
					>
						Refresh status / reconnect
					</Button>
					{!terminal && (
						<Button
							type="button"
							size="sm"
							variant="outline"
							disabled={busy}
							onClick={() =>
								void act(async () => {
									await cancelAgentRun({ path: { runId } });
								})
							}
						>
							Cancel durable run
						</Button>
					)}
					{run && <AgentRunResult run={run} summary={summary ?? null} />}
					<ol aria-label="Observed progress" className="text-sm">
						{events.map(event => (
							<li key={event.seq}>
								{event.type}: {event.name}
								{event.detail ? ` · ${event.detail}` : ""}
							</li>
						))}
					</ol>
					<AgentApprovals
						approvals={approvalData?.approvals ?? []}
						busy={busy}
						disabled={terminal || approvalError || runError}
						onDecide={(approval, decision) =>
							void act(async () => {
								await decideDurableApproval(runId, approval, decision);
							})
						}
					/>
				</>
			)}
		</section>
	);
}
