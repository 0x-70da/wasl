# Wasl — first phone test (owner checklist)

Goal: prove the full pipe on a real phone with a **small** real InstaPay
transfer, and capture the real notification format for parser calibration.

## 0. Before you start

- [ ] Backend running and reachable over HTTPS (or LAN http for a first
      test — then tick "Allow plain http" in the agent).
- [ ] You know `WASL_API_KEY` and `WASL_WEBHOOK_SECRET` (from your `.env`).
- [ ] A webhook receiver you can watch (your app, or a temporary
      request-inspector you control — never a public bin with real data).
- [ ] A second InstaPay account/person to send you a small transfer
      (e.g. 10 EGP), or send from another account you own.

## 1. Install the agent

1. Copy `wasl-agent-debug.apk` to the phone that receives InstaPay
   notifications and install it (allow "install unknown apps" for your
   file manager/browser if Android asks).
2. Open **Wasl Agent (وصل)**.

## 2. Pair

1. **Backend URL**: `https://your-wasl.example.com` (no trailing path).
2. **API key**: your `WASL_API_KEY`.
3. Leave allowlisted packages empty (= InstaPay Egypt default).
4. **Save settings**, then **Pair this device** → expect "Paired ✓".
   - Pairing failed? Check URL/key, backend logs, and that the backend
     is reachable from the phone (open `https://…/v1/health` in the
     phone browser — it should return JSON).

## 3. Permissions

1. **Grant notification access** → enable Wasl Agent in Android settings.
2. **Battery: allow unrestricted** (recommended) → allow.
3. Back in the app, **Refresh status** and confirm permission + battery
   look right and the queue is empty.

## 4. Synthetic test event

1. Tap **Send test event (synthetic)**, then **Send queued events now**.
2. Expect: queue drains to 0, no last error. On the backend this creates
   an event that will not match any intent (it may appear as a review
   item — that's correct behavior for an unmatched notification).

## 5. Create a real intent

From your app/SDK, or curl:

```sh
curl -s -X POST https://your-wasl.example.com/v1/intents \
  -H "Authorization: Bearer $WASL_API_KEY" \
  -H "Idempotency-Key: intent:phone-test-1" \
  -H "Content-Type: application/json" \
  -d '{"external_ref":"phone-test-1","provider":"instapay","amount":"10.00"}'
```

Note the returned payable `amount` (piasters, tag included — e.g. `1037`
= 10.37 EGP) and `reference_code` (e.g. `WSL-1A2B3C4D`).

## 6. Small real transfer

1. Send **exactly the payable amount** (e.g. 10.37 EGP) via InstaPay to
   the owner's account, putting the reference code in the transfer note
   if InstaPay lets you add one.
2. Wait for the InstaPay notification on the owner's phone. **Screenshot
   it** (this is a Phase 0 parser sample — redact before sharing).
3. In the agent, **Refresh status**: queue should briefly show 1, then
   drain. If it doesn't drain, tap **Send queued events now** and read
   the last error.

## 7. Verify confirmation

- [ ] Webhook receiver got `payment.confirmed` with
      `intent.external_ref = "phone-test-1"` and a valid signature.
- [ ] `GET /v1/intents/{id}` shows `status: "confirmed"`.
- [ ] If instead you got `review.created`: open
      `GET /v1/review-items?status=open`, note the `reason`
      (e.g. `unparsed_notification` = parser needs the real format;
      `ambiguous_match`, `spoof_suspect`, …) and keep the screenshot +
      review item for calibration. Confirm manually via the review API
      if the payment is real.

## 8. Edge checks (optional, small amounts)

- [ ] Airplane mode during transfer → notification arrives after
      reconnect → event uploads from queue.
- [ ] Send the whole amount without the tag (10.00) with the reference
      code in the note → should match by reference or land in review.
- [ ] Kill the agent app, receive a transfer → listener should still
      capture it (Android rebinds notification listeners).

## Report back

Send: paired ✓/✗, test event ✓/✗, real transfer result
(confirmed / review + reason), the notification screenshot (redacted),
phone model + Android version, and any last-error text from the agent.
