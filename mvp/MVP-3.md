# MVP-3 — npm package (TypeScript SDK)

Status: in progress (2026-12-30). Approved by Mahmoud to start in parallel
with the pending on-device Android test. **Not published** — Mahmoud
publishes to npm when ready.

## Scope

- `sdk/typescript/` — publish-ready package **`wasl-pay`** (checked
  2026-12-30: unscoped `wasl` is taken on npm by an unrelated project;
  `wasl-pay` and `@0x-70da/wasl` were both free; `wasl-pay` chosen for a
  short unscoped install name — rename before first publish if preferred).
- Typed client: `createIntent` / `getIntent` / `cancelIntent` /
  `listReviewItems` / `confirmReviewItem` / `dismissReviewItem` / `health`.
  Bearer API key, deterministic default idempotency key
  (`intent:<externalRef>`), timeout, retry with backoff only on safe ops
  (GETs, idempotent create, cancel) — never on review confirm/dismiss.
- Webhook helper: `verifyWebhook` / `verifyWebhookFromHeaders` —
  HMAC-SHA256 `v1=` signature over `timestamp + "." + rawBody`,
  timing-safe compare, ±5 min timestamp tolerance (replay protection),
  typed `payment.confirmed` (Match) / `review.created` (ReviewItem).
- Money helpers: `formatAmount` / `parseAmount` / `payableAmount`
  (integer piasters, decimal strings, no floats).
- Dual ESM + CJS build with `.d.ts`, zero runtime dependencies
  (global `fetch`, `node:crypto`), Node >= 18, `exports` map,
  `files` whitelist, `sideEffects: false`.
- Tests: `node:test` unit suite against the built artifact (signature
  tamper/expiry, error mapping, retry policy, CJS+ESM load) plus an
  env-gated integration test against the real Go backend
  (create intent → register simulated device → signed event →
  `payment.confirmed` webhook verified by the SDK).
- Tooling justification: `tsc` only for build (no bundler), Biome for
  lint/format (single light dev dependency), `node:test` (built-in).
  Dev dependencies only; published package has none.

## Backend fixes found by this milestone

1. **Tag not applied to amount** (below).
2. **Webhook dispatcher died on first wake**: `Dispatcher.Run` returned
   the wake-cancel `context.Canceled` error, so enqueued deliveries were
   never sent (found by the SDK integration test: match succeeded,
   delivery stuck `pending`, 0 attempts). Fixed to loop on wake-cancel;
   regression test `TestRunDeliversAfterWake`.
3. **Manual-confirm webhook payload shape** differed from automatic
   matches (raw Match vs `{intent, match, event_id, late_match}`).
   Unified to the latter; SDK types it as `PaymentConfirmedPayload`.

Intent creation allocated a tag but did not apply it to the intent
amount: creating `"500.00"` returned `amount: 50000, tag: "37"`, so a
payer sending 500.37 would **not** deterministically match
(`findTaggedIntent` compares parsed amount to `intent.amount`).
Fixed: whole-pound amounts become base+tag; a pre-tagged fraction
(e.g. `"700.07"`) is respected as the tag and conflicts (409
`tag_exhausted`) if another intent holds that fraction for the same
base. Regression test `TestWholeAmountGetsTagApplied`.

## Checks

- Go: `gofmt -l .`, `go vet ./...`, `go test ./...`, `go build ./...`
- SDK: `tsc --noEmit` (strict), Biome check, build, `node --test`,
  integration test vs real backend, `npm pack --dry-run` contents.

## Honest gaps

- Package **not published**; name availability was checked, not reserved.
- Real-device Android behaviour and real InstaPay notification format
  still unverified (Phase 0 samples owed) — the SDK integration test
  uses a simulated device and synthetic notification text.
- `payment.confirmed` payload is `{intent, match, event_id, late_match}`;
  `review.created` payload is the ReviewItem. Dedupe redeliveries on
  `X-Wasl-Delivery`.
