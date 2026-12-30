# Wasl MVP-1 — Implementation Summary

Implemented the stdlib-only Go backend exactly as briefed in `.mvp1-brief.md` and
`mvp/MVP-1.md`. Module: `github.com/0x-70da/wasl` (Go 1.24, zero external deps).

## What was built

- **Intents API** (`POST/GET /v1/intents`, `POST /v1/intents/{id}/cancel`):
  decimal-string amount validation in exact piasters, provider/expires_at bounds,
  `Idempotency-Key` + `external_ref` dedupe, random tag allocation (`01`–`99`)
  with 24h cancel cooldown, and `reference_only` tagging mode for whole-pound
  providers.
- **Signed event ingestion** (`POST /v1/events`): Ed25519 verification over
  canonical JSON of event fields + timestamp + nonce using
  `WASL_DEVICE_PUBKEY`, ±5m window with bounded reported clock offset, nonce
  replay store, `event_hash` dedupe, source-package allowlist with
  `spoof_suspect` review (never matched), and unparsed/debit preservation.
- **InstaPay parser** (`internal/parser`): credit/debit direction, exact amount
  parsing (Arabic-Indic digits, thousand separators, decimal comma, Arabic
  separators), currency, sender hint, reference candidate; 12 fixture files all
  marked `"synthetic": true`.
- **Matching engine** (`internal/matching`): deterministic tagged-amount and
  reference-exact confirmation, designed scoring weights/thresholds, sender
  bindings only from deterministic matches or manual confirm, late-event 24h
  grace flagged as `late_match`, over/underpayment, duplicate-payment, tag
  exhaustion and tag-collision guards, manual-review states.
- **Webhook delivery** (`internal/webhook`): HMAC-SHA256
  `X-Wasl-Signature: v1=...` headers, configurable retry schedule with
  injectable clock/sleeper, persisted delivery log with dead-letter state, and
  SSRF guard rejecting non-http(s)/private IPs unless
  `WASL_ALLOW_PRIVATE_WEBHOOKS=1`.
- **Review API & health**: `GET /v1/review-items`, confirm (with `bind_sender`)
  and dismiss, `GET /v1/health`, consistent
  `{"error":{"code","message","request_id"}}` JSON, bearer API key on `/v1/*`.
- **Embedded store** (`internal/store`): `Store` interface with mutex-guarded,
  clone-on-update, fsync + atomic-rename JSON file persistence; all state
  transitions transactional.
- **Entrypoint & project files**: `cmd/wasl/main.go` with env config and
  graceful shutdown, `README.md`, `LICENSE` (MIT, Mahmoud AbdElnasser),
  `.gitignore`, `.github/workflows/ci.yml`, preserved `mvp/MVP-1.md`.

## Files

`go.mod`, `cmd/wasl/main.go`, `internal/{model,store,parser,matching,webhook,api,testutil}/*`,
`internal/parser/testdata/*.json` (12 synthetic fixtures), `README.md`, `LICENSE`,
`.gitignore`, `.github/workflows/ci.yml`, `SUMMARY.md`.

## Tests

27 top-level test functions / **95 passing test cases** including subtests,
covering parser fixtures, matching edge cases, ingestion security, webhook
retries/SSRF, store atomicity/concurrency, and HTTP API flows.

## Check results

All run locally with Go 1.24.5:

- `gofmt -l .` → empty (clean)
- `go vet ./...` → clean
- `go test ./...` → all packages pass
- `go build ./...` → clean
- Smoke-tested compiled binary: `/v1/health` 200, unauthenticated `/v1/intents` 401, clean SIGTERM shutdown.
- `go test -race` could not be run locally (`CGO_ENABLED=0`, no gcc); CI
  workflow runs `go test ./...`.

## Known gaps

- Parser fixtures and the allowed package name (`com.egyptianbanks.instapay`) are
  synthetic until real Phase 0 samples arrive.
- Single-device Ed25519 key only; no key rotation or multi-device registry.
- Vodafone Cash is registered with `supports_fractional_amounts=false` but
  ships no parser and is not matched end-to-end yet.
- Embedded single-node JSON store (no Postgres backend yet); no SMS, no Android
  agent, no bank-settlement verification.
- CI workflow file may need manual paste by the repository owner.
