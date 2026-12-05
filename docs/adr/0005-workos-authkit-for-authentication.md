# ADR 0005: Use WorkOS AuthKit for Authentication

- Status: Accepted
- Date: 2026-12-05

## Decision

Lambda replaces Clerk with WorkOS AuthKit as part of the Go rewrite (ADR 0004). This
supersedes issue #75's plan to adopt Better Auth, which is TypeScript-only and cannot
serve a Go backend. AuthKit stays behind Lambda's own principal boundary; Lambda-owned
User identity maps to the WorkOS user rather than using the provider's ID as the
domain identity.

## Why

AuthKit has an official Go SDK with local JWT verification, is free up to 1M monthly
active users (Clerk becomes a significant cost at scale), and supports native mobile
via PKCE. Because Lambda is not deployed, switching now carries no forced re-login,
user import, or subscriber migration — the main costs of switching later.

## Consequences

- WorkOS has no per-user billing equivalent to Clerk Billing. The Free/Pro entitlement
  needs a Lambda-owned replacement, decided separately.
- WorkOS has no Expo/React Native SDK; a future mobile client uses its native iOS/Android
  SDKs or a standard PKCE flow.
- The web app integrates via `@workos-inc/authkit-nextjs` and calls the Go API with a
  Bearer access token.
