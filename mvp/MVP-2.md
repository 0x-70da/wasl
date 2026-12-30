# MVP-2 — Android agent

Status: in progress (2026-12-30). Builds on MVP-1 backend (merged, `b204d12`).

## Goal

A Kotlin Android app (`android/`, package `com.wasl.agent`) that runs on the
account owner's phone, reads payment notifications from allowlisted apps
(InstaPay first), signs them with a device Ed25519 key, queues them durably
offline, and submits them to the Wasl backend exactly per the MVP-1 contract.
No SMS reading (v1 rule). No funds held; a confirmation still means "a signed
payment notification matching an intent was received", not settlement.

## Backend contract (from MVP-1, verified in code)

- `POST /v1/events`, `Authorization: Bearer <WASL_API_KEY>`.
- Body fields: `event_id`, `device_id`, `source_package`, `occurred_at`
  (RFC3339), `notification_text` (≤4096 bytes), `timestamp` (unix seconds),
  `nonce` (≤128 chars, replay-rejected for 1h), `clock_offset_seconds`
  (bounded ±15m), `signature` (base64 Ed25519, 64 bytes).
- Signed bytes: canonical compact JSON of the envelope, fields alphabetical
  (`clock_offset_seconds`, `device_id`, `event_id`, `nonce`,
  `notification_text`, `occurred_at`, `source_package`, `timestamp`), Go
  `encoding/json` escaping with HTML escaping **off**, `occurred_at`
  normalized to UTC RFC3339Nano. The agent reproduces this byte-for-byte
  (`core/CanonicalJson.kt`, tested).
- Freshness: `timestamp - clock_offset_seconds` must be within ±5 minutes of
  server time. Therefore the agent signs **at submission time** with a fresh
  timestamp+nonce; the offline queue stores unsigned events. `event_id` is
  stable across retries; server dedupes by event hash.
- Clock offset is estimated from `GET /v1/health` (`time` field) before
  sending and persisted for offline use.
- Allowlist: MVP-1 default `com.instapay.android` was a synthetic placeholder.
  The real InstaPay Egypt package is `com.egyptianbanks.instapay` (Play
  listing, Egyptian Banks Company). MVP-2 fixes the backend/provider defaults
  to the real package; `WASL_ALLOWED_SOURCE_PACKAGES` still overrides.
- MVP-1 had **no device registration endpoint** — the single device public
  key came from `WASL_DEVICE_PUBKEY`. MVP-2 adds minimal registration (below).

## Backend addition in this milestone

- `POST /v1/devices/register` (Bearer auth): `{device_id, public_key
  (base64 32-byte Ed25519), label, timestamp, signature}` where signature is
  Ed25519 over canonical JSON `{device_id,label,public_key,timestamp}`
  (alphabetical) — proof of possession of the private key. Timestamp window
  ±5m. Idempotent for same device_id+key; `409 device_key_conflict` if the
  device_id exists with a different key; max 16 devices.
- Event verification uses the registered key for `device_id` when present;
  the legacy `WASL_DEVICE_PUBKEY` (now optional) is only a fallback for
  unregistered devices, so registration cannot be bypassed by the env key.
- Devices persist in the JSON store (`devices` map); `last_seen_at` updates
  on accepted events.

## Android agent design

- **Listener**: `NotificationListenerService`, allowlisted packages only
  (config-driven list, default InstaPay). Extracts title/text/bigText/subText,
  `postTime` as `occurred_at`. Skips group summaries, empty/malformed text;
  truncates to 4096 UTF-8 bytes on a code-point boundary.
- **Identity**: Ed25519 seed generated on device; seed and API key are
  encrypted with an AES-256-GCM key held in Android Keystore (hardware-backed
  where the device supports it). Signing is a self-contained RFC 8032
  implementation (`core/Ed25519.kt`, BigInteger-based, RFC test vectors) so it
  works on every supported Android version without third-party crypto deps —
  Android Keystore Ed25519 keys are not available across the supported range,
  hence key-wrapping instead of in-Keystore signing (honest tradeoff: the
  seed exists in app memory briefly while signing).
- **Queue**: SQLite (`SQLiteOpenHelper`) durable queue — chosen over Room to
  keep the dependency surface at zero AndroidX libraries; schema is one table
  plus a sent-hash table for on-device dedupe (7-day retention). Unique
  content hash prevents duplicate enqueue; rapid bursts and notification
  updates collapse by hash.
- **Upload**: framework `JobScheduler` (persisted, any-network constraint,
  exponential backoff) instead of WorkManager, same zero-AndroidX reasoning;
  survives reboot/kill. Also an immediate attempt on enqueue. 4xx (except
  408/429) marks the event dead with the server error recorded; 5xx/network
  retries with backoff. Queue capped (oldest dead dropped first, then oldest
  pending flagged) so a broken backend cannot fill the phone.
- **UI**: single-activity programmatic UI — backend URL + API key entry
  (never hardcoded; HTTPS required except explicit LAN/dev opt-in checkbox),
  pairing (register device) button + public key display, listener-permission
  status + deep link to settings, battery-optimization guidance + deep link,
  queue size / last sent / last error, test-event button (synthetic text,
  clearly labelled), allowlist display.
- **No SMS**, no accessibility service, no other permissions beyond
  `INTERNET`, `POST_NOTIFICATIONS` not requested, boot receiver only to
  re-schedule the upload job.

## Verification

- JVM unit tests (`android/app/src/test`): Ed25519 RFC 8032 vectors,
  canonical JSON byte-equality cases (Arabic, quotes, newlines, `<>&`
  unescaped, U+2028), payload building, extractor edge cases (group summary,
  bigText preference, empty, truncation), dedupe hash, backoff policy,
  allowlist.
- Go: `gofmt`, `go vet`, `go test ./...`, `go build ./...` including new
  registration tests.
- Android: `gradle testDebugUnitTest assembleDebug` in the wasl-dev sandbox
  (JDK 17 + Android SDK 35 installed there). No Gradle wrapper jar is
  committed (binary; the push path is text-only) — CI and docs use a pinned
  Gradle 8.9; `gradle wrapper` regenerates it locally.
- **Not verified here**: real-device behaviour (listener delivery, OEM
  battery killers, InstaPay notification format). That is Mahmoud's on-device
  test with real InstaPay samples (Phase 0), then the npm SDK milestone.

## Exit criteria

- [ ] PR open, not merged; CI updated (android job in PR body for manual
      paste — connector cannot push workflow files).
- [ ] Backend + Android checks green in sandbox; APK assembles.
- [ ] README updated in the same pass (status, agent setup, registration).
