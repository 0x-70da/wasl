# Wasl (وصل)

Status: **in progress** (2026-12-30). MVP-1 backend and MVP-2 Android
agent (`android/`) merged; MVP-3 TypeScript SDK (`sdk/typescript/`, npm
package `wasl-pay`, not yet published) in review. Backend is Go stdlib
only, no external modules; the agent is Kotlin with zero
AndroidX/third-party runtime dependencies; the SDK has zero runtime
dependencies (Node >= 18).
MIT, self-host first, no SMS in v1, **InstaPay only** in v1 (Vodafone Cash later).

## Honest limits

- A confirmation means **"a signed payment notification matching an intent was received"** —
  **not** bank settlement or funds availability. Wasl **never holds funds**.
- All InstaPay parser fixtures under `internal/parser/testdata/*.json` are
  **SYNTHETIC** (`"synthetic": true`) until Mahmoud supplies real samples in
  Phase 0. The parser makes **no real-format claim** and will need calibration
  against real notifications.
- Devices pair via `POST /v1/devices/register` (proof-of-possession
  signature); `WASL_DEVICE_PUBKEY` remains an optional legacy fallback for a
  single unregistered device. The default allowlist package
  `com.egyptianbanks.instapay` is the real InstaPay Egypt app; a package name
  alone is not proof of authenticity (a sideloaded fake can reuse it), which
  is why amount tagging/reference/scoring and manual review still apply.
- The Android agent has **not yet been verified on a real device** against
  real InstaPay notifications (Phase 0 samples still owed).
- Storage is a single-node embedded JSON file. It is suitable for MVP-1
  self-hosting, not for multi-node horizontal scaling.

## Architecture

```
cmd/wasl              env config, HTTP server, graceful shutdown, webhook worker
internal/model        domain types, provider capability registry, exact money
internal/store        Store interface + JSONFileStore (mutex, clone, atomic rename)
internal/parser       InstaPay notification parser + synthetic fixture tests
internal/matching     tag allocation, deterministic signals, scoring, review flags
internal/webhook      HMAC-SHA256 delivery, retry schedule, delivery log, SSRF guard
internal/api          net/http handlers, Ed25519 ingestion, consistent error JSON
internal/testutil     deterministic clock/sleeper helpers for tests
android/              Kotlin agent: notification listener, Keystore-wrapped
                      Ed25519 identity, SQLite offline queue, JobScheduler
                      upload with backoff (see android/README.md)
sdk/typescript/       npm package `wasl-pay`: typed client (intents, review
                      queue), webhook signature verification, money helpers
                      (see sdk/typescript/README.md)
```

**Storage justification (stdlib-only):** `internal/store` defines a `Store`
interface (`View` / `Update`) and ships `JSONFileStore`. All reads and writes
are guarded by a mutex; every `Update` clones state, applies the transition to
the clone, writes it to a temporary file, fsyncs, and atomically renames it
over `WASL_DATA`. A failed mutation or failed disk write leaves both memory and
disk unchanged. The interface keeps a later Postgres implementation a drop-in
replacement without changing API/matching logic.

**Money:** `int64` minor units (piasters) everywhere internally. API boundary
uses decimal strings (`"100.07"`) parsed with exact integer arithmetic — never
floats.

### Device signature protocol

`POST /v1/events` sends the event fields plus `timestamp` and `nonce`. The
device signs canonical compact JSON of `model.SignedEnvelope` (fields in
alphabetical order: `clock_offset_seconds`, `device_id`, `event_id`, `nonce`,
`notification_text`, `occurred_at`, `source_package`, `timestamp`) with Ed25519
and sends the signature as base64 in `signature`. The server verifies against
the registered device key (or the `WASL_DEVICE_PUBKEY` fallback), enforces a ±5 minute timestamp window (adjusted by
`clock_offset_seconds`, bounded to ±15 minutes), rejects replayed nonces, and
dedupes by `event_hash` (SHA-256 of device, package, occurred_at, text).

### Matching design

1. **Deterministic** (confirms once):
   - `tagged_amount`: exact fractional amount matching a unique active tag
     (only for providers with `supports_fractional_amounts=true`).
   - `reference_exact`: exact parsed reference matching a unique intent.
   - Deterministic match creates a **sender binding** when a sender hint exists.
2. **Scoring fallback** (pending intents only): amount equal `+40` / differs
   `-30`, known sender `+35`, sender resembles payer hint `+15`, in-window
   `+10`, single candidate `+10`, sender bound to a different payer `-50`.
   Score `>= 80` and margin `>= 20` over runner-up → high-tier confirm;
   **no sender binding** is created from scoring.
3. Everything else → `review_item` (`ambiguous_match`, `low_confidence`,
   `confirmed_amount_mismatch`, `possible_duplicate_payment`,
   `unparsed_notification`, `spoof_suspect`, `late_match`, etc.).

### Provider capability note

| Provider | `supports_fractional_amounts` | Tagging mode | Parser in MVP-1 |
| --- | --- | --- | --- |
| `instapay` | `true` | `amount_tag` (random free `01`–`99` per provider + whole-pound base) | shipped (synthetic fixtures) |
| `vodafone_cash` | `false` | `reference_only` (whole pounds) | **not shipped** |

### Webhooks

`X-Wasl-Signature: v1=hex(hmac_sha256(secret, timestamp + "." + body))`,
`X-Wasl-Timestamp`, `X-Wasl-Event`, `X-Wasl-Delivery`. Default retry schedule:
`0,1m,5m,30m,2h,6h,24h`; exhausted deliveries become `dead` in the delivery
log. Non-http(s) and private-IP targets are rejected unless
`WASL_ALLOW_PRIVATE_WEBHOOKS=1`.

## How to run

```sh
export PATH=$PATH:/usr/local/go/bin
go test ./...
go build ./...

export WASL_API_KEY="replace-me"
# optional legacy fallback; normally devices pair via /v1/devices/register
# export WASL_DEVICE_PUBKEY="$(base64 -w0 /path/to/device.pub)"
export WASL_ADDR=":8080"
export WASL_DATA="./data/state.json"
export WASL_WEBHOOK_SECRET="replace-me"
export WASL_WEBHOOK_URL="https://merchant.example.com/wasl/webhook"
./wasl
```

`GET /v1/health` is unauthenticated; all other `/v1/*` routes require
`Authorization: Bearer $WASL_API_KEY`. Errors return
`{"error":{"code","message","request_id"}}`.

### Config

| Env | Default | Description |
| --- | --- | --- |
| `WASL_ADDR` | `:8080` | Listen address |
| `WASL_DATA` | `./data/state.json` | JSON state file |
| `WASL_API_KEY` | required | Bearer API key |
| `WASL_DEVICE_PUBKEY` | unset | optional legacy fallback: base64 32-byte Ed25519 device public key |
| `WASL_WEBHOOK_URL` | unset (disabled) | Webhook receiver URL |
| `WASL_WEBHOOK_SECRET` | unset | HMAC secret (required if URL set) |
| `WASL_ALLOW_PRIVATE_WEBHOOKS` | unset | set `1` to allow private/loopback webhook URLs |
| `WASL_WEBHOOK_RETRY_SCHEDULE` | `0,1m,5m,30m,2h,6h,24h` | comma-separated delays, first must be `0` |
| `WASL_WEBHOOK_IDLE_POLL` | `1s` | Dispatcher idle poll |
| `WASL_ALLOWED_SOURCE_PACKAGES` | `com.egyptianbanks.instapay` | comma-separated package allowlist |
| `WASL_MAX_AMOUNT_PIASTERS` | `10000000` | Max intent amount (100,000 EGP) |
| `WASL_TAG_COOLDOWN` | `24h` | Time a cancelled intent's tag stays reserved |
| `WASL_TAG_MAX` | `99` | Maximum tag number (1..99) |
| `WASL_LATE_GRACE` | `24h` | Grace window for events on expired intents |

### Endpoints

| Method | Path | Purpose |
| --- | --- | --- |
| `GET` | `/v1/health` | Liveness |
| `POST` | `/v1/intents` | Create intent (`Idempotency-Key` + `external_ref`); whole-pound amounts get a tag applied (`"500.00"` → payable 500.37), a pre-tagged fraction is respected as the tag |
| `GET` | `/v1/intents/{id}` | Get intent |
| `POST` | `/v1/intents/{id}/cancel` | Cancel pending intent (starts tag cooldown) |
| `POST` | `/v1/events` | Ingest signed device notification |
| `POST` | `/v1/devices/register` | Pair Android agent (proof-of-possession) |
| `GET` | `/v1/review-items` | List reviews (`?status=open\|confirmed\|dismissed`) |
| `POST` | `/v1/review-items/{id}/confirm` | Confirm review (`{intent_id, bind_sender}`) |
| `POST` | `/v1/review-items/{id}/dismiss` | Dismiss review (`{reason}`) |

## Edge-case coverage

| Edge case | Handling | Tests |
| --- | --- | --- |
| Duplicate / replayed events | nonce replay store + `event_hash` dedupe | `TestNonceReplayAndHashDedupe`, `TestEventIngestionSecurity` |
| Spoofed notification (wrong package / bad signature) | wrong package → `spoof_suspect` review, no match; bad signature → 401 | `TestEventIngestionSecurity` |
| Amount mismatch (over/underpayment) | deterministic signal + wrong amount → `confirmed_amount_mismatch`; scoring penalised | matching & API tests |
| Expired intent + late-event grace | 24h grace confirms with `late_match: true` + review flag | `TestDeterministicAndEdgeCases/expired_intent_within_24h_grace` |
| Clock skew | `clock_offset_seconds` (bounded) + ±5m window | `TestEventIngestionSecurity/clock_offset_accepted` |
| Malformed notification text | `parse_status: unparsed`, event persisted + review | parser fixtures, `TestEventIngestionSecurity` |
| Debit notification | `ignored_direction`, never matched | parser fixtures, `TestEventIngestionSecurity` |
| Concurrent same-amount payments | unique tags for InstaPay; margin rule → review when indistinguishable | `TestScoring/ambiguous_same_amount_concurrent` |
| Payer ignoring tag/reference | known-sender scoring can confirm; otherwise manual review | `TestScoring/high_confidence_known_sender_ignoring_reference` |
| Whole-pound-only provider | `vodafone_cash` → `reference_only`, no tag | `TestAllocateTag`, `TestIdempotentIntentCreation` |
| Tag exhaustion | error `tag_exhausted` (409) | `TestAllocateTag`, `TestCancelReleasesTagAfterCooldown` |
| Double payment of confirmed intent | `possible_duplicate_payment` review, no second confirm | `TestDeterministicAndEdgeCases` |
| Webhook receiver down | retry schedule → `dead` after exhaustion, delivery log persisted | `TestRetryThenSuccess`, `TestDeadAfterExhaustion` |

## Synthetic-fixture warning

Every JSON fixture in `internal/parser/testdata/` is marked `"synthetic": true`
and is hand-written for development only. Do not treat these strings as real
InstaPay notification formats. Replace/calibrate them with Phase 0 samples.
