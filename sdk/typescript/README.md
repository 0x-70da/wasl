# wasl-pay

TypeScript SDK for [Wasl (وصل)](https://github.com/0x-70da/wasl) — confirm
InstaPay / wallet payments **without a payment gateway**. A phone running
the Wasl Android agent reads the "you received a transfer" notification,
signs it, and your self-hosted Wasl backend matches it against the payment
you expected and fires a signed webhook to your app.

Zero runtime dependencies. Node >= 18. ESM + CJS with full types.

> **Honest limit:** a confirmation means *"a signed payment notification
> matching your intent was received"* — not bank settlement. Wasl never
> holds funds.

## Install

```sh
npm install wasl-pay
```

You also need a running Wasl backend (self-hosted, single Go binary) and
the Android agent paired on the account owner's phone. See the
[main repo](https://github.com/0x-70da/wasl).

## Quickstart

```ts
import { WaslClient, payableAmount } from "wasl-pay";

const wasl = new WaslClient({
  baseUrl: process.env.WASL_URL!, // e.g. https://wasl.example.com
  apiKey: process.env.WASL_API_KEY!, // server-side only
});

// 1. Create the expected payment. Amount is a decimal STRING (no floats).
const intent = await wasl.createIntent({
  externalRef: "order-123", // your order id; retries return the same intent
  provider: "instapay",
  amount: "500.00",
  payerHint: "Ahmed Ali", // optional, improves matching
});

// 2. Tell the payer exactly what to send. For InstaPay the backend adds a
//    unique piasters tag, so this may be "500.37" — that tag is how the
//    payment is identified deterministically.
const amountToSend = payableAmount(intent); // "500.37"
const note = intent.reference_code; // "WSL-1A2B3C4D" — ask payer to include it
```

For whole-pound-only providers (e.g. `vodafone_cash`, coming later) there
is no tag: `payableAmount` is the whole amount and the reference code in
the transfer note is the identifier.

## Receiving confirmations (webhooks)

Configure `WASL_WEBHOOK_URL` + `WASL_WEBHOOK_SECRET` on the backend, then
verify every delivery. **Use the raw body** — re-serializing parsed JSON
breaks the signature.

```ts
import { verifyWebhookFromHeaders, WaslWebhookError } from "wasl-pay";

// Express: app.post("/wasl/webhook", express.raw({ type: "application/json" }), ...)
export function handleWaslWebhook(req, res) {
  try {
    const event = verifyWebhookFromHeaders(
      req.body, // Buffer (raw)
      req.headers,
      process.env.WASL_WEBHOOK_SECRET!,
    );
    if (event.type === "payment.confirmed") {
      // event.data: { intent, match, event_id, late_match }
      markOrderPaid(event.data.intent.id);
    } else if (event.type === "review.created") {
      // Ambiguous/unmatched payment needs a human: event.data is a ReviewItem.
      notifyOps(event.data);
    }
    res.status(200).end();
  } catch (err) {
    if (err instanceof WaslWebhookError) return res.status(400).end();
    throw err;
  }
}
```

Next.js route handler:

```ts
import { verifyWebhook } from "wasl-pay";

export async function POST(req: Request) {
  const body = await req.text(); // raw body first
  const event = verifyWebhook({
    payload: body,
    signature: req.headers.get("x-wasl-signature") ?? undefined,
    timestamp: req.headers.get("x-wasl-timestamp") ?? undefined,
    event: req.headers.get("x-wasl-event") ?? undefined,
    deliveryId: req.headers.get("x-wasl-delivery") ?? undefined,
    secret: process.env.WASL_WEBHOOK_SECRET!,
  });
  if (event.type === "payment.confirmed") markOrderPaid(event.data.intent.id);
  return new Response("ok");
}
```

Deliveries are **at-least-once** with backend retries
(`0,1m,5m,30m,2h,6h,24h`): dedupe on `event.deliveryId`, and make your
handler idempotent. Signatures older than ±5 minutes are rejected
(replay protection) — keep your server clock synced (NTP).

## API

| Method | Description |
| --- | --- |
| `createIntent(input)` | Create expected payment; returns intent with tagged `amount` + `reference_code`. Idempotent per `externalRef`. |
| `getIntent(id)` | Fetch an intent (poll as a fallback if webhooks are down). |
| `cancelIntent(id)` | Cancel a pending intent. |
| `listReviewItems(status?)` | Manual-review queue (`"open" \| "confirmed" \| "dismissed"`). |
| `confirmReviewItem(id, { intentId?, bindSender? })` | Manually confirm a review item. |
| `dismissReviewItem(id, reason)` | Dismiss a review item. |
| `health()` | Backend liveness. |
| `verifyWebhook(...)` / `verifyWebhookFromHeaders(...)` | Verify + type a webhook delivery. |
| `payableAmount(intent)` / `formatAmount(piasters)` / `parseAmount(str)` | Exact money helpers (integer piasters). |

Errors: `WaslApiError` (with backend `code` such as `tag_exhausted`,
`idempotency_conflict`, `unauthorized`; plus `status` and `requestId`),
`WaslNetworkError`, `WaslTimeoutError`, `WaslWebhookError`. Safe
operations retry automatically on network/429/5xx with backoff;
review confirm/dismiss never auto-retry.

## Security notes

- `apiKey` and webhook `secret` are server-side only. Never expose them
  in browser or mobile code.
- Always verify webhooks against the **raw** body before trusting them.
- A confirmation is notification-based, not settlement — for high-value
  orders, keep a manual-review threshold in your own logic.
- Serve your webhook endpoint over HTTPS.

## License

MIT © Mahmoud AbdElnasser. Built with Muse Spark, at my direction.
