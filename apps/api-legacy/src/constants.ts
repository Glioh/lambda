import { MAX_TOTAL_ATTACHMENT_BYTES } from "./attachments.js";

export const ATTACHMENT_REQUEST_BODY_LIMIT =
	Math.ceil((MAX_TOTAL_ATTACHMENT_BYTES * 4) / 3) + 64 * 1024;

export const MAX_VALUE_CHARS = 10_000;
