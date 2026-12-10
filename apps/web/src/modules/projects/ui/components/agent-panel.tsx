"use client";

import { useEffect, useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { getAgentArtifact } from "@lambda/api-client";
import { getAgentCapabilitiesQueryOptions } from "@lambda/api-client/query";
import type { AgentRun, Quantity, RunSummary } from "@lambda/api-client/types";
import { Button } from "@/components/ui/button";
import { executePreviewRun } from "../../lib/agent-run";

function observed(quantity: Quantity) {
	return quantity.observed === undefined
		? "unknown"
		: `${quantity.observed}${quantity.certainty === "final" ? "" : "+ (partial)"}`;
}

export function AgentRunResult({ run, summary }: { run: AgentRun; summary: RunSummary | null }) {
	const [downloadError, setDownloadError] = useState("");
	async function download(id: string, name: string) {
		setDownloadError("");
		try {
			const response = await getAgentArtifact({
				path: { runId: run.id, artifactId: id },
				responseType: "blob",
			});
			const data: unknown = response.data;
			if (!(data instanceof Blob)) throw new Error("Invalid artifact response");
			const url = URL.createObjectURL(data);
			const link = document.createElement("a");
			link.href = url;
			link.download = name;
			link.click();
			setTimeout(() => URL.revokeObjectURL(url), 1000);
		} catch {
			setDownloadError("Artifact unavailable. It may have been deleted.");
		}
	}
	return (
		<div className="space-y-2 text-sm">
			{downloadError && <p role="alert">{downloadError}</p>}
			<p role="status">
				Agent run: {run.status}
				{run.reason ? ` · ${run.reason}` : ""}
			</p>
			{run.result ? (
				<pre className="max-h-64 overflow-auto whitespace-pre-wrap">{run.result}</pre>
			) : (
				run.status !== "running" && run.status !== "created" && <p>No answer was saved.</p>
			)}
			{summary && (
				<>
					<p>
						Model calls {summary.modelCalls}/{summary.maxModelCalls} · Tools{" "}
						{summary.toolsCompleted}/{summary.toolCalls} completed · {summary.maxSeconds}s limit
					</p>
					<p>
						Input tokens: {observed(summary.inputTokens)} · Output tokens:{" "}
						{observed(summary.outputTokens)}
					</p>
					<p>
						Charge: ${(summary.chargeMicroUsd / 1_000_000).toFixed(6)} · Maximum: $
						{(summary.ceilingMicroUsd / 1_000_000).toFixed(6)} · {summary.billingStatus}
					</p>
					{summary.actions?.map((action, index) => (
						<details key={index}>
							<summary>
								{action.name}: {action.state}
							</summary>
							{action.result && (
								<pre className="max-h-32 overflow-auto whitespace-pre-wrap">
									{action.result}
									{action.truncated ? "\nResult preview truncated." : ""}
								</pre>
							)}
						</details>
					))}
					{summary.artifacts?.map(artifact => (
						<p key={artifact.id}>
							<Button
								type="button"
								variant="link"
								size="sm"
								onClick={() => void download(artifact.id, artifact.name)}
							>
								{artifact.name}
							</Button>{" "}
							({artifact.byteSize} bytes)
						</p>
					))}
				</>
			)}
		</div>
	);
}

export function AgentPanel({
	chatId,
	onComplete,
	disabled = false,
}: {
	chatId: string;
	onComplete: () => Promise<void>;
	disabled?: boolean;
}) {
	const { data: capabilities } = useQuery(getAgentCapabilitiesQueryOptions());
	const [task, setTask] = useState("");
	const [run, setRun] = useState<AgentRun | null>(null);
	const [summary, setSummary] = useState<RunSummary | null>(null);
	const [error, setError] = useState("");
	const [busy, setBusy] = useState(false);
	const active = useRef<AbortController | null>(null);
	useEffect(
		() => () => {
			active.current?.abort();
		},
		[chatId],
	);
	if (!capabilities?.enabled) return null;
	async function start() {
		if (active.current || disabled || !task.trim()) return;
		const abort = new AbortController();
		active.current = abort;
		setBusy(true);
		setError("");
		setRun(null);
		setSummary(null);
		try {
			await executePreviewRun(chatId, task, abort.signal, setRun, setSummary);
			await onComplete();
		} catch {
			setError(
				"Run outcome could not be confirmed. Refresh the Chat to reconcile before starting another run.",
			);
		} finally {
			active.current = null;
			setBusy(false);
		}
	}
	return (
		<section aria-label="Agent preview" className="mb-3 space-y-2 rounded-lg border p-3">
			<details>
				<summary>Agent preview · $0 deterministic demo</summary>
				<p className="py-2 text-sm text-muted-foreground">
					This preview reads fixed demo resources. Leaving or disconnecting stops execution. Chat
					edits, retries and new messages supersede an active run.
				</p>
				<form
					onSubmit={event => {
						event.preventDefault();
						void start();
					}}
					className="space-y-2"
				>
					<label className="block text-sm">
						Task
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
						Run demo
					</Button>
					{busy && (
						<Button
							type="button"
							size="sm"
							variant="outline"
							onClick={() => active.current?.abort()}
						>
							Stop agent
						</Button>
					)}
				</form>
			</details>
			{error && <p role="alert">{error}</p>}
			{run && <AgentRunResult run={run} summary={summary} />}
		</section>
	);
}
