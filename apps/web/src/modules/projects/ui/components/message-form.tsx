"use client";

import { useForm, useWatch } from "react-hook-form";
import { zodResolver } from "@hookform/resolvers/zod";
import z from "zod";
import { uploadImages } from "@/modules/attachments/lib/upload-images";
import { cn } from "@/lib/utils";
import React from "react";
import { Form, FormField } from "@/components/ui/form";
import TextareaAutosize from "react-textarea-autosize";
import { ArrowUpIcon, Loader2Icon, SquareIcon } from "lucide-react";
import { Button } from "@/components/ui/button";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { sendMessageMutationOptions, getUsageQueryKey, getUsageQueryOptions, listProjectsQueryKey, } from "@lambda/api-client/go/query";
import { getRequestErrorDetails } from "@/lib/request-error";
import { toast } from "sonner";
import { Usage } from "./usage";
import { useRouter } from "next/navigation";
import { useAttachments } from "@/modules/attachments/hooks/use-attachments";
import { AttachmentButton } from "@/modules/attachments/ui/components/attachment-button";
import { AttachmentStrip } from "@/modules/attachments/ui/components/attachment-strip";

interface Props {
	chatId: string;
	isStreaming?: boolean;
	onStopRequested: () => void;
	onMessageSent: () => void;
}

const formSchema = z.object({
	// <- this is a zod schema that defines the shape of our form data and includes validation rules
	// No min(1): an image with no caption is a complete message. Submit is gated
	// on "text OR attachments" below instead.
	value: z.string().max(10000, "Prompt is too long"),
});

/**
 * Renders the message composer and streams chat responses back into the UI.
 * @param {Props} props - The message form props.
 * @returns {JSX.Element} The rendered message composer.
 */
export const MessageForm = ({ chatId, isStreaming, onStopRequested, onMessageSent }: Props) => {
	const queryClient = useQueryClient();
	const router = useRouter();

	const {
		attachments,
		isPreparing,
		addFiles,
		removeAt,
		clear: clearAttachments,
		toInput: attachmentsToInput,
	} = useAttachments();

	const stopStreaming = onStopRequested;

	const { data: usageResponse } = useQuery(getUsageQueryOptions());
	const usage = usageResponse;

	const form = useForm<z.infer<typeof formSchema>>({
		resolver: zodResolver(formSchema),
		defaultValues: {
			value: "",
		},
	});

	// useWatch rather than form.watch(): a real hook subscription, which keeps
	// the component memoizable instead of opting it out of the compiler.
	const watchedValue = useWatch({ control: form.control, name: "value" });

	const createMessage = useMutation(sendMessageMutationOptions());

	const [isUploading, setIsUploading] = React.useState(false);
	const onSubmit = async (values: z.infer<typeof formSchema>) => {
		setIsUploading(true);
		try {
			const attachmentIds = await uploadImages(attachmentsToInput());
			await createMessage.mutateAsync({
				path: { chatId },
				headers: { "Idempotency-Key": crypto.randomUUID() },
				body: { content: values.value, attachmentIds },
			});
			form.reset();
			clearAttachments();
			void queryClient.invalidateQueries({ queryKey: getUsageQueryKey() });
			void queryClient.invalidateQueries({ queryKey: listProjectsQueryKey() });
			onMessageSent();
		} catch (error) {
			const details = getRequestErrorDetails(error);
			toast.error(details.message);
			if (details.status === 429) router.push("/pricing");
		} finally {
			setIsUploading(false);
		}
	};

	const LOW_CREDITS_THRESHOLD = 4;

	const [isFocused, setIsFocused] = React.useState(false);
	const showUsage = !!usage && usage.creditsRemaining <= LOW_CREDITS_THRESHOLD;
	const isPending = createMessage.isPending || isUploading;
	const hasText = (watchedValue ?? "").trim().length > 0;
	// Text or images is enough — an uncaptioned screenshot is a real message.
	const isButtonDisabled =
		isPending || isPreparing || !form.formState.isValid || (!hasText && attachments.length === 0);

	return (
		<Form {...form}>
			{showUsage && <Usage points={usage.creditsRemaining} windowEndsAt={usage.windowEndsAt} />}
			<form
				// Built inside the handler, not during render: handleSubmit(onSubmit)
				// at render time would invoke a closure that reaches the abort ref.
				onSubmit={event => form.handleSubmit(onSubmit)(event)}
				className={cn(
					"relative border p-4 pt-1 rounded-xl bg-sidebar dark:bg-sidebar transition-all",
					isFocused && "shadow-xs",
					showUsage && "rounded-t-none",
				)}
				onDragOver={event => event.preventDefault()}
				onDrop={event => {
					// Ignore drops once the message is being sent — the files would
					// never make it into the request that's already in flight.
					if (isPending || isPreparing) {
						return;
					}

					if (event.dataTransfer.files?.length) {
						event.preventDefault();
						addFiles(event.dataTransfer.files);
					}
				}}
			>
				<AttachmentStrip attachments={attachments} onRemove={removeAt} disabled={isPending} />
				<FormField
					control={form.control}
					name="value"
					render={({ field }) => (
						<TextareaAutosize
							{...field}
							disabled={isPending}
							onFocus={() => setIsFocused(true)}
							onBlur={() => setIsFocused(false)}
							minRows={2}
							maxRows={8}
							className="pt-4 resize-none border-none w-full outline-none bg-transparent"
							placeholder="Type your message here..."
							onKeyDown={e => {
								if (e.key === "Escape" && isStreaming) {
									e.preventDefault();
									stopStreaming();
									return;
								}

								if (e.key === "Enter" && !e.shiftKey) {
									e.preventDefault();

									// Enter bypasses the disabled submit button, so it has to
									// re-check the same conditions — otherwise a blank or
									// still-preparing composer fires a doomed request.
									if (isButtonDisabled) {
										return;
									}

									form.handleSubmit(onSubmit)(e);
								}
							}}
						/>
					)}
				/>
				<div className="flex gap-x-2 items-center justify-between pt-2">
					<div className="flex items-center gap-1">
						<AttachmentButton onFiles={addFiles} disabled={isPending} isPreparing={isPreparing} />
						<div className="text-[10px] text-muted-foreground font-mono">
							<kbd
								className="pointer-events-none inline-flex h-5 select-none items-center gap-1
                        rounded-border bg-muted px-1.5 font-mono text-[10px] font-medium text-muted-foreground"
							>
								{isStreaming ? "Esc" : "Enter"}
							</kbd>
							&nbsp;{isStreaming ? "to stop" : "to submit"}
						</div>
					</div>
					{isStreaming ? (
						<Button
							type="button"
							onClick={stopStreaming}
							aria-label="Stop generating"
							className="size-8 rounded-full"
						>
							<SquareIcon className="size-3 fill-current" />
						</Button>
					) : (
						<Button
							type="submit"
							disabled={isButtonDisabled}
							className={cn(
								"size-8 rounded-full",
								isButtonDisabled && "bg-muted-foreground border",
							)}
						>
							{isPending ? <Loader2Icon className="size-4 animate-spin" /> : <ArrowUpIcon />}
						</Button>
					)}
				</div>
			</form>
		</Form>
	);
};
