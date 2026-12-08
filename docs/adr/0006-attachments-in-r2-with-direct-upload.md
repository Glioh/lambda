# ADR 0006: Store Attachments in R2 with Direct Browser Upload

- Status: Accepted
- Date: 2026-12-05

## Decision

Attachment payloads move out of PostgreSQL into a private Cloudflare R2 bucket. The
browser uploads directly to R2 with a short-lived presigned PUT (Content-Type and
Content-Length signed); the API never proxies upload bytes. An Attachment is `pending`
until the API fully decodes the object and checks its type, size, and dimensions, then
`ready`; sending a Message links only ready, owned, unattached Attachments in one
transaction. Owners view images through presigned GET URLs signed in hourly buckets so
URLs stay stable and browser-cacheable. Completion reads objects from R2 and inlines them
to the model as base64. Accepted types narrow to WebP, PNG, and JPEG.

## Considered Options

- **Presigned POST policy** — R2 does not support it.
- **Proxy uploads through the Go API** — puts upload bandwidth on the API with no safety
  gain once the API fully decodes each object.
- **Public bucket with unguessable keys** — any leaked URL is readable forever.
- **Give the model a presigned URL instead of base64** — adds a provider-side fetch
  before the first token, causes intermittent provider download timeouts, and hands a
  live URL to a third party.
- **Custom domain with Worker/WAF token auth, or Cloudflare Images** — more moving
  parts for little gain; private per-user images rarely hit an edge cache. Revisit if
  image delivery becomes a bottleneck.

## Consequences

- Animated GIFs are no longer accepted as GIFs; the browser re-encodes them to a still
  image.
- Orphaned objects (failed deletes, never-sent pending uploads) are removed by the
  temporary sweep recorded in ADR 0004 until a job queue exists.
- The Go S3 client must use region `auto` and `WhenRequired` checksum settings for R2.

### Finalization safety

A presigned PUT can be reused until it expires. Keeping that key after validation would
allow replacement with unvalidated bytes. Pending keys therefore retain the required
`u/{userId}/{attachmentId}` shape, while finalization publishes the exact validated bytes
to a fresh `u/{userId}/{attachmentId}/ready/{attemptId}` key. Each concurrent attempt has
its own key and only one conditional database update wins. Losing copies and staging
objects are deleted best-effort and covered by the orphan sweep. Upload bytes still travel
directly from the browser to R2; the API reads them only for validation and inference.
