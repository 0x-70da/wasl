# Wasl Android agent

Kotlin app (`com.wasl.agent`, minSdk 26) that runs on the account owner's
phone, reads payment notifications from allowlisted apps (InstaPay Egypt,
`com.egyptianbanks.instapay`, by default), signs them with a device Ed25519
key, queues them durably offline, and submits them to the Wasl backend.

**No SMS reading, no accessibility service, no AndroidX/third-party runtime
dependencies** — framework `NotificationListenerService`, SQLite queue,
`JobScheduler` upload with exponential backoff, Android Keystore-wrapped
secrets.

## How it works

1. Owner enters backend URL + API key in the app (never hardcoded; HTTPS
   enforced unless the explicit LAN/dev http opt-in is checked). Secrets are
   stored AES-256-GCM-encrypted under an Android Keystore key.
2. "Pair this device" generates the Ed25519 identity on-device and registers
   the public key via `POST /v1/devices/register` with a
   proof-of-possession signature.
3. Owner grants notification access and (recommended) unrestricted battery.
4. Allowlisted notifications are extracted (title/text/bigText), deduped by
   content hash, and queued in SQLite **unsigned**. At submission the agent
   signs with a fresh timestamp+nonce (backend ±5m window + replay
   protection), estimating clock offset from `GET /v1/health`.
5. Network/5xx failures retry with backoff (30s → 1h cap); permanent 4xx
   rejections dead-letter so one poison event cannot block the queue. The
   queue survives process death and reboot (persisted job + boot receiver).

Fake-message defenses: non-allowlisted packages, group summaries, ongoing
and empty/digit-less notifications are dropped on-device; the backend
additionally verifies the device signature and flags non-allowlisted sources
as `spoof_suspect` for manual review, never auto-matching them.

Ed25519 signing is a self-contained RFC 8032 implementation
(`core/Ed25519.kt`, verified against RFC test vectors) because Keystore
Ed25519 keys are unavailable across the supported Android range; the seed is
Keystore-encrypted at rest and exists in memory only while signing.

## Build

Requires JDK 17, Android SDK 35, Gradle 8.9 (pinned; no wrapper jar is
committed — run `gradle wrapper` once to generate it locally).

```sh
cd android
gradle testDebugUnitTest assembleDebug lintDebug
# APK: app/build/outputs/apk/debug/app-debug.apk
```

## Honest limits

- Not yet verified on a real device against real InstaPay notifications;
  parser fixtures remain synthetic until Phase 0 samples are supplied.
- A package name is not proof of authenticity against a sideloaded fake app
  reusing it; tagging/reference/scoring/manual review remain the defense.
- OEM battery killers can delay uploads; the status screen surfaces
  permission/battery state, queue size, last sent, and last error.
- Confirmation means "a signed payment notification matching an intent was
  received", not bank settlement. Wasl never holds funds.
