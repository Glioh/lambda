import type { CompleteChatPath } from "./generated-go/types/CompleteChat";
import { parseEventStream } from "./generated-go/.kubb/client";

/** Callbacks receiving incremental chat stream events. */
export interface ChatStreamHandlers {
	/** Called for `event: status` frames (e.g. "thinking", "compacting"). */
	onStatus?: (status: string) => void;
	/** Called for each streamed content token. */
	onToken?: (token: string) => void;
	/** Called for `event: error` frames. */
	onError?: (message: string, code?: string) => void;
}

/** Controls cancellation and event handling for chat stream consumption. */
export interface ChatStreamOptions {
	/** Aborting this stops generation; the server persists whatever streamed. */
	signal?: AbortSignal;
}

/** Indicates whether the caller aborted the chat stream. */
export interface ChatStreamResult {
	/** True when the caller aborted rather than the stream finishing on its own. */
	stopped: boolean;
	unconfirmed?: boolean;
	conflict?: boolean;
}

/** Request payload accepted by chat streaming endpoint. */
export type ChatStreamInput = CompleteChatPath;

/**
 * POSTs to the Go Chat completion endpoint and parses the SSE response, invoking a handler per event.
 * Resolves once the stream ends (a `[DONE]` frame or reader completion).
 * Throws when the request cannot be started.
 *
 * @param {ChatStreamInput} input - Persisted Message and target Chat identifiers.
 * @param {ChatStreamHandlers} handlers - Per-event callbacks.
 * @param {ChatStreamOptions} [options] - Abort control for stop-generation.
 * @returns {Promise<ChatStreamResult>} Whether the caller stopped the stream.
 */
export async function streamChatCompletion(
	input: ChatStreamInput,
	handlers: ChatStreamHandlers,
	options?: ChatStreamOptions,
): Promise<ChatStreamResult> {
	let response: Response;

	try {
		response = await fetch(`/api/chats/${encodeURIComponent(input.chatId)}/completions`, {
			method: "POST",
			headers: {
				"Content-Type": "application/json",
			},
			credentials: "same-origin",
			signal: options?.signal,
		});
	} catch (error) {
		// Stopping before the response headers arrive rejects the fetch itself.
		// That's still a normal stop, not a failure to report.
		if (options?.signal?.aborted) {
			return { stopped: true };
		}

		throw error;
	}

	if (response.status === 409) {
		handlers.onError?.(
			"This generation has already been claimed. Refresh or explicitly retry.",
			"generation_claimed",
		);
		return { stopped: false, conflict: true };
	}
	if (!response.ok || !response.body) {
		throw new Error("Unable to start chat response.");
	}

	let unconfirmed = false;

	type Frame = { token?: string; error?: string; status?: string; code?: string };
	try {
		for await (const event of parseEventStream<Frame | "[DONE]">(response.body)) {
			if (event.data === "[DONE]") return { stopped: false, unconfirmed };
			const parsed = event.data;
			if (!parsed || typeof parsed !== "object") continue;
			if (event.event === "error") {
				unconfirmed ||= parsed.code === "persistence_unconfirmed";
				handlers.onError?.(parsed.error ?? "Something went wrong. Please try again.", parsed.code);
			} else if (event.event === "status") {
				if (parsed.status) handlers.onStatus?.(parsed.status);
			} else if (parsed.token) handlers.onToken?.(parsed.token);
		}
	} catch (error) {
		// A user-initiated stop is a normal exit, not a failure to report.
		if (options?.signal?.aborted) {
			return { stopped: true };
		}

		throw error;
	}

	handlers.onError?.(
		"The connection ended before saving was confirmed. Copy your answer before leaving.",
		"persistence_unconfirmed",
	);
	return { stopped: false, unconfirmed: true };
}
