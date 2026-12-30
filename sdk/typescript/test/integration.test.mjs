// End-to-end against a real Wasl backend. Skipped unless WASL_INTEGRATION=1
// and WASL_URL / WASL_API_KEY / WASL_WEBHOOK_SECRET are set, with the
// backend's WASL_WEBHOOK_URL pointing at this test's receiver
// (WASL_WEBHOOK_PORT, default 18099) and WASL_ALLOW_PRIVATE_WEBHOOKS=1.
//
// Flow: SDK creates intent "500.00" -> backend applies tag -> a simulated
// Android device registers (Ed25519 proof-of-possession) and posts a signed
// InstaPay notification for the tagged amount -> backend matches and fires
// payment.confirmed -> SDK verifyWebhook validates it.
import assert from "node:assert/strict";
import { generateKeyPairSync, randomUUID, sign } from "node:crypto";
import { createServer } from "node:http";
import { test } from "node:test";
import { WaslClient, payableAmount, verifyWebhookFromHeaders } from "../dist/esm/index.js";

const enabled = process.env.WASL_INTEGRATION === "1";

test("integration: intent -> signed event -> verified webhook", { skip: !enabled }, async () => {
  const baseUrl = process.env.WASL_URL;
  const apiKey = process.env.WASL_API_KEY;
  const webhookSecret = process.env.WASL_WEBHOOK_SECRET;
  const webhookPort = Number(process.env.WASL_WEBHOOK_PORT ?? 18099);
  assert.ok(baseUrl && apiKey && webhookSecret, "integration env vars required");

  let resolveWebhook;
  const webhookReceived = new Promise((resolve) => {
    resolveWebhook = resolve;
  });
  const receiver = createServer((req, res) => {
    const chunks = [];
    req.on("data", (c) => chunks.push(c));
    req.on("end", () => {
      res.writeHead(200).end("ok");
      resolveWebhook({ headers: req.headers, body: Buffer.concat(chunks) });
    });
  });
  await new Promise((resolve) => receiver.listen(webhookPort, "127.0.0.1", resolve));

  try {
    const client = new WaslClient({ baseUrl, apiKey });
    const health = await client.health();
    assert.equal(health.status, "ok");

    const externalRef = `sdk-it-${randomUUID().slice(0, 8)}`;
    const intent = await client.createIntent({
      externalRef,
      provider: "instapay",
      amount: "500.00",
      payerHint: "Ahmed Ali",
    });
    assert.equal(intent.status, "pending");
    assert.equal(intent.tagging_mode, "amount_tag");
    assert.ok(intent.tag, "tag allocated");
    // Payer-visible amount carries the tag (regression: MVP-3 backend fix).
    assert.equal(intent.amount, intent.base_amount + Number(intent.tag));
    const payable = payableAmount(intent);
    assert.match(payable, /^500\.\d{2}$/);
    assert.notEqual(payable, "500.00");

    // Idempotent replay returns the same intent/tag.
    const replay = await client.createIntent({
      externalRef,
      provider: "instapay",
      amount: "500.00",
    });
    assert.equal(replay.id, intent.id);
    assert.equal(replay.amount, intent.amount);

    // Simulated Android device: register + signed notification event.
    const { publicKey, privateKey } = generateKeyPairSync("ed25519");
    const pubB64 = publicKey
      .export({ format: "der", type: "spki" })
      .subarray(-32)
      .toString("base64");
    const deviceId = `sdk-it-device-${randomUUID().slice(0, 8)}`;
    const regEnvelope = {
      device_id: deviceId,
      label: "sdk integration",
      public_key: pubB64,
      timestamp: Math.floor(Date.now() / 1000),
    };
    const regSig = sign(null, Buffer.from(JSON.stringify(regEnvelope)), privateKey).toString(
      "base64",
    );
    const regRes = await fetch(`${baseUrl}/v1/devices/register`, {
      method: "POST",
      headers: { Authorization: `Bearer ${apiKey}`, "Content-Type": "application/json" },
      body: JSON.stringify({ ...regEnvelope, signature: regSig }),
    });
    assert.equal(regRes.status, 201, await regRes.text());

    // +2s: second-precision occurred_at must not predate intent creation
    // (backend flags that as event_before_intent review).
    const now = new Date(Date.now() + 2000);
    const envelope = {
      clock_offset_seconds: 0,
      device_id: deviceId,
      event_id: randomUUID(),
      nonce: randomUUID(),
      notification_text: `You received ${payable} EGP from Ahmed Ali`,
      occurred_at: now.toISOString().replace(/\.\d{3}Z$/, "Z"),
      source_package: "com.egyptianbanks.instapay",
      timestamp: Math.floor(Date.now() / 1000),
    };
    const eventSig = sign(null, Buffer.from(JSON.stringify(envelope)), privateKey).toString(
      "base64",
    );
    const eventRes = await fetch(`${baseUrl}/v1/events`, {
      method: "POST",
      headers: { Authorization: `Bearer ${apiKey}`, "Content-Type": "application/json" },
      body: JSON.stringify({ ...envelope, signature: eventSig }),
    });
    const eventBody = await eventRes.json();
    assert.equal(eventRes.status, 200, JSON.stringify(eventBody));
    assert.ok(eventBody.match, `expected deterministic match, got ${JSON.stringify(eventBody)}`);
    assert.equal(eventBody.match.intent_id, intent.id);
    assert.equal(eventBody.match.signal, "tagged_amount");

    // Webhook arrives and verifies with the SDK helper.
    const { headers, body } = await Promise.race([
      webhookReceived,
      new Promise((_r, reject) => setTimeout(() => reject(new Error("webhook timeout")), 10000)),
    ]);
    const event = verifyWebhookFromHeaders(body, headers, webhookSecret);
    assert.equal(event.type, "payment.confirmed");
    assert.equal(event.data.intent.id, intent.id);
    assert.equal(event.data.match.intent_id, intent.id);
    assert.equal(event.data.match.amount, intent.amount);
    assert.ok(event.deliveryId);

    const confirmed = await client.getIntent(intent.id);
    assert.equal(confirmed.status, "confirmed");
  } finally {
    receiver.close();
  }
});
