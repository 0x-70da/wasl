# MVP-1 — Wasl backend slice (InstaPay only)

Status: in progress (2026-12-30). Defaults: name Wasl (وصل), MIT, self-host
first, no SMS in v1, InstaPay only in v1 (Vodafone Cash later).

## Scope
Go backend only. Android agent is a later milestone.
- Payment intents API (create/get/cancel), idempotency via external_ref.
- Event ingestion: Ed25519 device signature verification, timestamp window,
  nonce replay protection, event-hash dedupe.
- InstaPay notification parser with fixture tests. Fixtures are SYNTHETIC
  until Mahmoud supplies real samples (Phase 0) — no real-format claim.
- Matching engine: amount tagging only where provider supports fractions
  (provider capability flag `supports_fractional_amounts`; Vodafone Cash =
  whole pounds only, so it will use reference + sender binding + scoring),
  reference code, sender binding, scoring tiers, manual-review state.
- HMAC-signed webhook delivery with retries + delivery log.
- Storage: SQLite via modernc.org/sqlite? NO — keep zero external deps if
  possible: use an embedded store behind an interface; justify in README.
  (Coordinator decision: stdlib-only, JSON-file-backed store with mutex +
  atomic rename for MVP-1 self-host; interface allows Postgres later.)
- Checks: gofmt, go vet, go test ./... must pass. Light CI workflow file.

## Edge cases (must be handled + tested)
Duplicate/replayed events; fake/spoofed notifications (wrong source
package, bad signature, amount mismatch); over/underpayment; expired
intents + late-event grace; clock skew; malformed notification text;
concurrent payments with same amount; payer ignoring tag/reference;
whole-pound-only provider capability; tag exhaustion; double payment of
confirmed intent; webhook receiver down (retry then dead-letter).

## Honest limits
Confirms "payment notification received", not bank settlement. Never holds
funds. Parser fixtures synthetic until real samples arrive.
