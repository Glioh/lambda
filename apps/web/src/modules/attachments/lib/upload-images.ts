import type { AttachmentInput } from "../constants";
import { completeAttachment, requestAttachmentUpload } from "@lambda/api-client/go";

/** Upload validated image candidates before the paid history mutation. */
export async function uploadImages(images: AttachmentInput[]): Promise<string[]> {
	const ids: string[] = [];
	for (const image of images) {
		if (image.mimeType === "image/gif")
			throw new Error("Please convert GIF images to PNG, JPEG or WebP.");
		const bytes = Uint8Array.from(atob(image.data), char => char.charCodeAt(0));
		const { data: upload } = await requestAttachmentUpload({
			body: { mimeType: image.mimeType, byteSize: bytes.length },
		});
		const headers = Object.fromEntries(
			Object.entries(upload.headers).map(([key, values]) => [key, values.join(", ")]),
		);
		// Fetch supplies the signed Content-Length from the bytes; browsers forbid setting it.
		for (const key of Object.keys(headers))
			if (key.toLowerCase() === "content-length") delete headers[key];
		const response = await fetch(upload.url, { method: "PUT", headers, body: bytes });
		if (!response.ok) throw new Error("Image upload failed. Please try again.");
		await completeAttachment({ path: { attachmentId: upload.id } });
		ids.push(upload.id);
	}
	return ids;
}
