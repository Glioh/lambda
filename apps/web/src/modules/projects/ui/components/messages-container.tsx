"use client";

import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { useMutation, useQueryClient, useSuspenseQuery } from "@tanstack/react-query";
import { editAndResendMessageMutationOptions, getProjectQueryKey, getProjectQueryOptions, getUsageQueryKey, listMessagesQueryKey, listMessagesQueryOptions, listProjectsQueryKey, retryMessageMutationOptions, } from "@lambda/api-client/query";
import { streamChatCompletion } from "@lambda/api-client/stream";
import { getRequestErrorDetails } from "@/lib/request-error";
import { useStickToBottom } from "@/hooks/use-stick-to-bottom";
import { scheduleAutoStartResponse } from "@/modules/projects/lib/auto-start";
import { toast } from "sonner";
import { MessageCard } from "./message-card";
import { MessageForm } from "./message-form";
import { ScrollToBottomButton } from "./scroll-to-bottom-button";
import { AgentPanel } from "./agent-panel";
import { DurableAgentPanel } from "./durable-agent-panel";

type Preview = { content: string; isStreaming: boolean; status?: string; unconfirmed?: boolean };

/** One request owner for start, send, edit and retry; only explicit actions spend Credits. */
export function MessagesContainer({ projectId }: { projectId: string }) {
	const cache = useQueryClient();
	const { data: workspace } = useSuspenseQuery(getProjectQueryOptions({ path: { projectId } }));
	const chatId = workspace.chatId;
	const [preview, setPreview] = useState<Preview | null>(null);
	const { data: messageRows } = useSuspenseQuery({
		...listMessagesQueryOptions({ path: { chatId } }),
		refetchInterval: preview ? 1500 : false,
	});
	const messages = useMemo(() => messageRows ?? [], [messageRows]);

	const [editing, setEditing] = useState<string | null>(null);
	const controller = useRef<AbortController | null>(null);
	const initialized = useRef(false);
	const retry = useMutation(retryMessageMutationOptions());
	const edit = useMutation(editAndResendMessageMutationOptions());
	const { scrollRef, handleScroll, isAtBottom, scrollToBottom } = useStickToBottom<HTMLDivElement>([
		messages.length,
		preview?.content,
	]);

	const refresh = useCallback(async () => {
		await Promise.all([
			cache.invalidateQueries({ queryKey: listMessagesQueryKey({ path: { chatId } }) }),
			cache.invalidateQueries({ queryKey: getProjectQueryKey({ path: { projectId } }) }),
			cache.invalidateQueries({ queryKey: listProjectsQueryKey() }),
			cache.invalidateQueries({ queryKey: getUsageQueryKey() }),
		]);
	}, [cache, chatId, projectId]);

	const start = useCallback(async () => {
		if (controller.current) return;
		initialized.current = true;
		const abort = new AbortController();
		controller.current = abort;
		setPreview({ content: "", isStreaming: true });
		let text = "";
		let unconfirmed = false;
		try {
			const result = await streamChatCompletion(
				{ chatId },
				{
					onToken: token => {
						text += token;
						setPreview({ content: text, isStreaming: true });
					},
					onStatus: status => setPreview({ content: text, isStreaming: true, status }),
					onError: (message, code) => {
						unconfirmed ||= code === "persistence_unconfirmed";
						toast.error(message);
						setPreview({
							content: text || message,
							isStreaming: false,
							unconfirmed,
							status: unconfirmed ? "Save unconfirmed — copy this answer before leaving." : message,
						});
					},
				},
				{ signal: abort.signal },
			);
			if (result.unconfirmed) return;
			if (result.stopped) {
				setPreview(
					text
						? {
								content: text,
								isStreaming: false,
								unconfirmed: true,
								status: "Incomplete · stopped; saving is unconfirmed.",
							}
						: null,
				);
				await refresh();
				return;
			}
			await refresh();
			setPreview(null);
		} catch (error) {
			toast.error(getRequestErrorDetails(error).message);
			setPreview({
				content: text,
				isStreaming: false,
				unconfirmed: true,
				status: "Save unconfirmed — copy this answer before leaving.",
			});
		} finally {
			if (controller.current === abort) controller.current = null;
		}
	}, [chatId, refresh]);

	useEffect(() => {
		const last = messages.findLast(message => message.type !== "summary");
		if (initialized.current || last?.role !== "user") return;
		return scheduleAutoStartResponse(() => {
			void start();
		});
	}, [messages, start]);
	useEffect(
		() => () => {
			controller.current?.abort();
		},
		[],
	);

	const mutateHistory = async (messageId: string, content?: string) => {
		try {
			const headers = { "Idempotency-Key": crypto.randomUUID() };
			if (content === undefined) await retry.mutateAsync({ path: { chatId, messageId }, headers });
			else await edit.mutateAsync({ path: { chatId, messageId }, headers, body: { content } });
			setEditing(null);
			await refresh();
			await start();
		} catch (error) {
			toast.error(getRequestErrorDetails(error).message);
		}
	};
	const busy = preview?.isStreaming || retry.isPending || edit.isPending;
	const lastPersisted = messages.findLast(message => message.type !== "summary");
	const savedPreview =
		preview &&
		!preview.isStreaming &&
		lastPersisted?.role === "assistant" &&
		lastPersisted.content === preview.content;
	if (savedPreview) setPreview(null);
	return (
		<div className="flex min-h-0 flex-1 flex-col">
			<div
				ref={scrollRef}
				onScroll={handleScroll}
				className="min-h-0 flex-1 overflow-y-auto overscroll-contain"
			>
				<div className="mx-auto w-full max-w-3xl px-4 py-6">
					{messages.map((message, index) => (
						<MessageCard
							key={message.id}
							{...message}
							attachments={message.attachments ?? []}
							createdAt={new Date(message.createdAt)}
							isLast={index === messages.length - 1 && !preview}
							onRetry={() => void mutateHistory(message.id)}
							canRetry={!busy}
							isEditing={editing === message.id}
							isEditPending={edit.isPending}
							onStartEdit={busy ? undefined : () => setEditing(message.id)}
							onCancelEdit={() => setEditing(null)}
							onSubmitEdit={content => void mutateHistory(message.id, content)}
						/>
					))}
					{preview && !savedPreview && (
						<>
							<MessageCard
								content={preview.content}
								role="assistant"
								type="result"
								createdAt={new Date()}
								isStreaming={preview.isStreaming}
								statusLabel={preview.status === "compacting" ? "Compacting chat…" : preview.status}
							/>
							{!preview.isStreaming && preview.status && (
								<p role="status" className="pb-4 text-sm text-muted-foreground">
									{preview.status}
								</p>
							)}
						</>
					)}
				</div>
			</div>
			<div className="relative mx-auto w-full max-w-3xl px-4 pb-3">
				<AgentPanel key={chatId} chatId={chatId} onComplete={refresh} disabled={!!busy} />
				<DurableAgentPanel
					key={`durable:${chatId}`}
					chatId={chatId}
					onComplete={refresh}
					disabled={!!busy}
				/>
				{!isAtBottom && (
					<ScrollToBottomButton
						onClick={scrollToBottom}
						className="absolute -top-11 left-1/2 -translate-x-1/2"
					/>
				)}
				<MessageForm
					chatId={chatId}
					isStreaming={!!busy}
					onStopRequested={() => controller.current?.abort()}
					onMessageSent={() => {
						void start();
						void refresh();
					}}
				/>
			</div>
		</div>
	);
}
