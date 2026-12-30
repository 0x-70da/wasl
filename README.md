# Wasl (وصل)

**Confirm InstaPay payments in your app — without a payment gateway.**

Wasl is a free, self-hosted payment-confirmation bridge for Egypt. A small
Android agent on the account owner's phone reads the "you received a
transfer" notification from InstaPay, signs it, and sends it to your Wasl
backend. The backend matches it against the payment you expected and fires
a signed webhook to your app: *"this order is paid."*

No Stripe, no Paymob, no Kashier, no merchant account, no fees. Wasl
**never holds funds** and never touches the money — it only confirms that
a matching payment notification arrived.

> **باختصار:** وصل بيأكدلك إن تحويل InstaPay وصلك فعلًا ويربطه بالطلب
> الصح في مشروعك، من غير بوابة دفع ومن غير رسوم. إنت بتشغّل الـ backend
> عندك، وتثبّت تطبيق صغير على موبايل صاحب الحساب، وتستخدم مكتبة
> `wasl-pay` في مشروع الـ Node/TypeScript بتاعك.

## How it works

```mermaid
sequenceDiagram
    participant App as Your app (Node/TS + wasl-pay)
    participant Wasl as Wasl backend (Go, self-hosted)
    participant Payer
    participant Phone as Owner's phone (Android agent)
    App->>Wasl: createIntent(order-123, "500.00")
    Wasl-->>App: payable "500.37", reference WSL-1A2B3C4D
    App->>Payer: "Send 500.37 EGP via InstaPay, note: WSL-1A2B3C4D"
    Payer->>Phone: InstaPay transfer, notification arrives
    Phone->>Wasl: signed notification event (Ed25519)
    Wasl->>Wasl: match tag 37 / reference (deterministic)
    Wasl->>App: webhook payment.confirmed (HMAC-signed)
    App->>App: mark order-123 paid
```

The trick that makes matching reliable: for InstaPay the backend adds a
**unique piasters tag** to each expected payment (500.00 → **500.37**).
When a notification for exactly 500.37 arrives, there is no ambiguity
about which order it pays — even if ten people pay 500 EGP at the same
time. A reference code in the transfer note is a second deterministic
signal, and anything that can't be matched confidently goes to a
**manual review queue** instead of guessing.

## The three layers

| Layer | What it is | Where |
| --- | --- | --- |
| **Backend** | Go server (stdlib only, one binary): intents API, signed-event ingestion, matching, HMAC webhooks | repo root (`cmd/wasl`) |
| **Android agent** | Kotlin app (zero third-party deps): notification listener, Ed25519 identity, offline queue | [`android/`](android/README.md) |
| **TypeScript SDK** | npm package `wasl-pay`: typed client + webhook verification, zero runtime deps | [`sdk/typescript/`](sdk/typescript/README.md) |

## Quickstart

You need all three: backend running somewhere reachable, agent paired on
the phone that receives InstaPay notifications, and the SDK (or plain
HTTP) in your app.

### 1. Run the backend

With Docker:

```sh
git clone https://github.com/0x-70da/wasl.git && cd wasl
cp .env.example .env   # set WASL_API_KEY and WASL_WEBHOOK_SECRET
docker compose up -d --build
curl http://localhost:8080/v1/health
```

Or as a plain Go binary (Go 1.24+):

```sh
go build -o wasl ./cmd/wasl
WASL_API_KEY="$(openssl rand -hex 32)" \
WASL_WEBHOOK_URL="https://your-app.example.com/wasl/webhook" \
WASL_WEBHOOK_SECRET="$(openssl rand -hex 32)" \
./wasl
```

Put it behind HTTPS (any reverse proxy) before exposing it: the phone and
your app both authenticate with the API key.

### 2. Install + pair the Android agent

Build the APK (JDK 17, Android SDK 35, Gradle 8.9):

```sh
cd android && gradle assembleDebug
# APK: app/build/outputs/apk/debug/app-debug.apk
```

Install it on the **account owner's phone**, then in the app:

1. Enter backend URL (`https://…`) and API key → **Save settings**.
2. **Pair this device** — registers the device's Ed25519 public key.
3. **Grant notification access** and allow unrestricted battery.
4. **Send test event** to verify the pipe end-to-end.

Step-by-step first test: [`docs/phone-test.md`](docs/phone-test.md).

### 3. Use the SDK in your app

```sh
npm install wasl-pay
```

> `wasl-pay@0.1.0` is launch-ready; until the first npm publish lands you
> can use it from source: `cd sdk/typescript && npm ci && npm run build`.

```ts
import { WaslClient, payableAmount, verifyWebhookFromHeaders } from "wasl-pay";

const wasl = new WaslClient({
  baseUrl: process.env.WASL_URL!,
  apiKey: process.env.WASL_API_KEY!,
});

// Amount is a decimal STRING (no floats). Retries return the same intent.
const intent = await wasl.createIntent({
  externalRef: "order-123",
  provider: "instapay",
  amount: "500.00",
  payerHint: "Ahmed Ali", // optional, improves matching
});

// Show the payer exactly this amount (tag included, e.g. "500.37") and
// ask them to put intent.reference_code in the transfer note.
const amountToSend = payableAmount(intent);
```

Receive confirmations (**raw body** required — re-serializing parsed
JSON breaks the signature):

```ts
export function handleWaslWebhook(req, res) {
  const event = verifyWebhookFromHeaders(req.body, req.headers, process.env.WASL_WEBHOOK_SECRET!);
  if (event.type === "payment.confirmed") {
    markOrderPaid(event.data.intent.external_ref);
  } else if (event.type === "review.created") {
    notifyOps(event.data); // ambiguous payment: a human decides
  }
  res.status(200).end();
}
```

Full SDK docs: [`sdk/typescript/README.md`](sdk/typescript/README.md).
No SDK? The backend is plain HTTP + JSON — see [API](#api).

## What a confirmation means (honest limits)

- A confirmation means **"a signed payment notification matching an
  intent was received"** — **not** bank settlement or funds
  availability. Wasl never holds funds and is not a payment processor.
- **InstaPay only today.** Vodafone Cash is planned; it can't send
  fractions (whole pounds only), so it will match by reference code +
  sender binding + scoring instead of amount tags.
- The InstaPay parser is calibrated on **synthetic fixtures** until real
  notification samples are collected (Phase 0). Unmatched/unparsable
  notifications land in the review queue — they never silently confirm.
- The Android agent has not yet completed a real-device verification run
  against live InstaPay notifications. Treat the first deployment as a
  supervised test with small amounts.
- Storage is a single-node JSON file (atomic writes, fsync): right for
  one shop/app self-hosting, not multi-node scaling.
- A source package name alone isn't proof of authenticity (a sideloaded
  fake can reuse it) — hence device signatures **plus** deterministic
  tag/reference matching, with everything else going to review.
- For high-value sales to strangers, keep a manual check: a notification
  is strong evidence, not a bank statement.

## Security model

- **Device identity:** Ed25519 keypair generated on-device; seed + API key
  AES-256-GCM-encrypted under an Android Keystore key. Pairing uses a
  proof-of-possession signature (`POST /v1/devices/register`).
- **Signed events:** canonical-JSON signature, fresh timestamp + nonce,
  ±5-minute window (bounded clock-offset correction), replay rejection,
  event-hash dedupe. Bad signature → 401; non-allowlisted source →
  `spoof_suspect` review, never auto-matched.
- **Allowlist only:** notifications solely from allowlisted packages
  (InstaPay Egypt `com.egyptianbanks.instapay` by default). No SMS, no
  accessibility service.
- **Webhooks:** HMAC-SHA256 over `timestamp + "." + body`, retries
  `0,1m,5m,30m,2h,6h,24h`, dead-letter log, SSRF guard.
- **Secrets in env only** — see `.env.example`. Never commit `.env`.

## Matching, briefly

1. **Deterministic** — exact tagged amount or reference code → confirm
   immediately, bind sender for next time.
2. **Scoring fallback** — amount/sender/window signals; confirm only at
   high score with clear margin.
3. **Review queue** — ambiguous, late, mismatched, duplicate, unparsed,
   or suspicious payments wait for a human. Target: <5% need review.

Tagging is **provider-capability-aware** — a provider that can't send
fractions never gets a fractional tag it can't pay:

| Provider | Fractional amounts | Identification |
| --- | --- | --- |
| InstaPay (`instapay`) | yes | unique piasters tag (01–99) + reference code |
| Vodafone Cash (`vodafone_cash`, planned) | **no — whole pounds only** | reference code + sender binding + scoring, else review |

Tested edge cases: duplicate/replayed events, spoofed notifications,
over/underpayment, expired intents (24h late grace), clock skew,
malformed text, debit notifications (ignored), concurrent same-amount
payments, tag exhaustion, double payment, webhook downtime.

## Configuration

| Env | Default | Description |
| --- | --- | --- |
| `WASL_ADDR` | `:8080` | Listen address |
| `WASL_DATA` | `./data/state.json` | JSON state file |
| `WASL_API_KEY` | **required** | Bearer API key (phone + your app) |
| `WASL_WEBHOOK_URL` | unset (disabled) | Webhook receiver URL |
| `WASL_WEBHOOK_SECRET` | unset | HMAC secret (required if URL set) |
| `WASL_ALLOW_PRIVATE_WEBHOOKS` | unset | `1` allows private/loopback webhook URLs (LAN testing) |
| `WASL_ALLOWED_SOURCE_PACKAGES` | `com.egyptianbanks.instapay` | Notification source allowlist |
| `WASL_DEVICE_PUBKEY` | unset | Optional legacy fallback device public key (base64) |
| `WASL_MAX_AMOUNT_PIASTERS` | `10000000` | Max intent amount (100,000 EGP) |
| `WASL_TAG_COOLDOWN` | `24h` | Cancelled intent's tag reservation time |
| `WASL_TAG_MAX` | `99` | Maximum tag number (1–99) |
| `WASL_LATE_GRACE` | `24h` | Grace window for expired intents |
| `WASL_WEBHOOK_RETRY_SCHEDULE` | `0,1m,5m,30m,2h,6h,24h` | Retry delays |
| `WASL_WEBHOOK_IDLE_POLL` | `1s` | Dispatcher idle poll |

## API

`GET /v1/health` is unauthenticated; other `/v1/*` routes require
`Authorization: Bearer $WASL_API_KEY`. Errors:
`{"error":{"code","message","request_id"}}`. Money is integer piasters
internally; API amounts are decimal strings (`"500.37"`).

| Method | Path | Purpose |
| --- | --- | --- |
| `GET` | `/v1/health` | Liveness |
| `POST` | `/v1/intents` | Create intent (idempotent; whole amounts get a tag) |
| `GET` | `/v1/intents/{id}` | Get intent |
| `POST` | `/v1/intents/{id}/cancel` | Cancel pending intent |
| `POST` | `/v1/events` | Ingest signed device notification (agent) |
| `POST` | `/v1/devices/register` | Pair Android agent |
| `GET` | `/v1/review-items` | List reviews (`?status=open\|confirmed\|dismissed`) |
| `POST` | `/v1/review-items/{id}/confirm` | Confirm review |
| `POST` | `/v1/review-items/{id}/dismiss` | Dismiss review |

## FAQ

**Is this a payment gateway? Do I need a merchant account?**
No. Money moves bank-to-bank via InstaPay as today; Wasl only observes
the notification on your own phone and tells your app.

**Why the weird amount (500.37)?**
The piasters are a fingerprint identifying the order deterministically.
Payers who send 500.00 anyway can match by reference/sender or land in
review.

**Phone offline / app killed?**
Events queue durably on-device and upload with backoff; queue survives
reboot. Late grace window defaults to 24h.

**Fake notifications?**
Device signature + allowlisted package + deterministic match are all
required to auto-confirm; suspicious events go to review. Keep amounts
sane, review high-value payments manually.

**Vodafone Cash?**
Planned, via reference codes + sender binding + scoring (whole pounds
only). The capability model already supports it (`reference_only`).

**Multiple shops?**
One backend instance per account owner/shop today. It's tiny — run one
per shop.

**Google Play?**
Deferred (notification-listener review is strict). Sideload the APK.

## Development

```sh
go test ./... && go vet ./...
cd sdk/typescript && npm ci && npm test
cd android && gradle testDebugUnitTest assembleDebug lintDebug
```

CI runs all three layers on every PR. Milestone plans live in `mvp/`.

## Contributing

Issues/PRs welcome — especially **real InstaPay notification samples**
(redacted) for parser calibration, and Vodafone Cash samples. Keep the
zero-runtime-dependency rule; add edge-case tests, not just happy paths.

## License

MIT — see [LICENSE](LICENSE).

---

Built with Muse Spark, at my direction.
