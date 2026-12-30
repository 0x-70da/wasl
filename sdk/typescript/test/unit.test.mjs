import assert from "node:assert/strict";
import { createHmac } from "node:crypto";
import { createRequire } from "node:module";
import { test } from "node:test";
import {
  WaslApiError,
  WaslClient,
  WaslNetworkError,
  WaslTimeoutError,
  WaslWebhookError,
  formatAmount,
  parseAmount,
  payableAmount,
  verifyWebhook,
  verifyWebhookFromHeaders,
} from "../dist/esm/index.js";

const require = createRequire(import.meta.url);

test("CJS build loads and exposes the same API", () => {
  const cjs = require("../dist/cjs/index.js");
  assert.equal(typeof cjs.WaslClient, "function");
  assert.equal(typeof cjs.verifyWebhook, "function");
  assert.equal(cjs.formatAmount(50037), "500.37");
});

test("money: exact format/parse, rejects floats and junk", () => {
  assert.equal(formatAmount(50037), "500.37");
  assert.equal(formatAmount(50000), "500.00");
  assert.equal(formatAmount(7), "0.07");
  assert.equal(parseAmount("500"), 50000);
  assert.equal(parseAmount("500.5"), 50050);
  assert.equal(parseAmount("500.37"), 50037);
  assert.throws(() => parseAmount(500.37), TypeError);
  assert.throws(() => parseAmount("500.371"), TypeError);
  assert.throws(() => parseAmount("-5"), TypeError);
  assert.throws(() => parseAmount("1,000.00"), TypeError);
  assert.throws(() => parseAmount("0"), TypeError);
  assert.equal(payableAmount({ amount: 50037 }), "500.37");
});

function sign(secret, timestamp, body) {
  return `v1=${createHmac("sha256", secret).update(`${timestamp}.`).update(body).digest("hex")}`;
}

test("webhook: valid signature verifies, typed event returned", () => {
  const secret = "test-webhook-secret";
  const body = JSON.stringify({
    intent: { id: "intent_1" },
    match: { id: "match_1", intent_id: "intent_1", amount: 50037 },
    event_id: "evt_1",
    late_match: false,
  });
  const ts = "1767000000";
  const event = verifyWebhook({
    payload: body,
    signature: sign(secret, ts, body),
    timestamp: ts,
    event: "payment.confirmed",
    deliveryId: "del_1",
    secret,
    nowSeconds: 1767000000,
  });
  assert.equal(event.type, "payment.confirmed");
  assert.equal(event.data.match.amount, 50037);
  assert.equal(event.deliveryId, "del_1");
});

test("webhook: tampered body, wrong secret, stale timestamp all rejected", () => {
  const secret = "test-webhook-secret";
  const body = JSON.stringify({ id: "match_1", amount: 50037 });
  const ts = "1767000000";
  const good = sign(secret, ts, body);
  const base = { timestamp: ts, event: "payment.confirmed", secret, nowSeconds: 1767000000 };

  assert.throws(
    () => verifyWebhook({ ...base, payload: body.replace("50037", "99999"), signature: good }),
    (e) => e instanceof WaslWebhookError && e.code === "invalid_signature",
  );
  assert.throws(
    () => verifyWebhook({ ...base, payload: body, signature: sign("other", ts, body) }),
    (e) => e instanceof WaslWebhookError && e.code === "invalid_signature",
  );
  assert.throws(
    () =>
      verifyWebhook({
        ...base,
        payload: body,
        signature: good,
        nowSeconds: 1767000000 + 301,
      }),
    (e) => e instanceof WaslWebhookError && e.code === "timestamp_out_of_tolerance",
  );
  assert.throws(
    () => verifyWebhook({ ...base, payload: body, signature: undefined }),
    WaslWebhookError,
  );
  // Re-serialized JSON (different bytes) must not verify against original signature.
  const reserialized = JSON.stringify(JSON.parse(body), null, 2);
  assert.throws(
    () => verifyWebhook({ ...base, payload: reserialized, signature: good }),
    WaslWebhookError,
  );
});

test("webhook: headers helper is case-insensitive", () => {
  const secret = "s";
  const body = JSON.stringify({ id: "rev_1", reason: "ambiguous_match", status: "open" });
  const ts = "1767000000";
  const event = verifyWebhookFromHeaders(
    Buffer.from(body),
    {
      "X-Wasl-Signature": sign(secret, ts, body),
      "X-WASL-TIMESTAMP": ts,
      "x-wasl-event": "review.created",
      "x-wasl-delivery": ["del_9"],
    },
    secret,
    { nowSeconds: 1767000000 },
  );
  assert.equal(event.type, "review.created");
  assert.equal(event.data.reason, "ambiguous_match");
  assert.equal(event.deliveryId, "del_9");
});

function fakeFetch(handler) {
  const calls = [];
  const impl = async (url, init) => {
    calls.push({ url, init });
    return handler(calls.length, url, init);
  };
  impl.calls = calls;
  return impl;
}

function jsonResponse(status, obj) {
  return new Response(JSON.stringify(obj), {
    status,
    headers: { "Content-Type": "application/json", "X-Request-ID": "req-1" },
  });
}

test("client: createIntent sends auth + deterministic idempotency key", async () => {
  const fetchImpl = fakeFetch(async () =>
    jsonResponse(201, {
      intent: { id: "intent_1", amount: 50037, tag: "37", reference_code: "WSL-AAAA" },
    }),
  );
  const client = new WaslClient({
    baseUrl: "https://wasl.example.com/",
    apiKey: "key-123",
    fetch: fetchImpl,
  });
  const intent = await client.createIntent({
    externalRef: "order-123",
    provider: "instapay",
    amount: "500.00",
  });
  assert.equal(intent.amount, 50037);
  const { url, init } = fetchImpl.calls[0];
  assert.equal(url, "https://wasl.example.com/v1/intents");
  assert.equal(init.headers.Authorization, "Bearer key-123");
  assert.equal(init.headers["Idempotency-Key"], "intent:order-123");
  assert.deepEqual(JSON.parse(init.body), {
    external_ref: "order-123",
    provider: "instapay",
    amount: "500.00",
  });
});

test("client: API errors map to WaslApiError with code/status/requestId", async () => {
  const fetchImpl = fakeFetch(async () =>
    jsonResponse(409, {
      error: { code: "tag_exhausted", message: "no free tag", request_id: "req-9" },
    }),
  );
  const client = new WaslClient({ baseUrl: "https://x.example", apiKey: "k", fetch: fetchImpl });
  await assert.rejects(
    client.createIntent({ externalRef: "order-1", provider: "instapay", amount: "10.00" }),
    (e) =>
      e instanceof WaslApiError &&
      e.status === 409 &&
      e.code === "tag_exhausted" &&
      e.requestId === "req-9" &&
      e.retryable === false,
  );
  assert.equal(fetchImpl.calls.length, 1); // 409 is not retried
});

test("client: safe ops retry on 5xx/network, then succeed", async () => {
  let n = 0;
  const fetchImpl = fakeFetch(async () => {
    n++;
    if (n === 1) return jsonResponse(503, { error: { code: "internal_error", message: "x" } });
    if (n === 2) throw new TypeError("fetch failed");
    return jsonResponse(200, { intent: { id: "intent_1", status: "pending" } });
  });
  const client = new WaslClient({ baseUrl: "https://x.example", apiKey: "k", fetch: fetchImpl });
  const intent = await client.getIntent("intent_1");
  assert.equal(intent.id, "intent_1");
  assert.equal(fetchImpl.calls.length, 3);
});

test("client: confirmReviewItem is never auto-retried", async () => {
  const fetchImpl = fakeFetch(async () =>
    jsonResponse(503, { error: { code: "internal_error", message: "x" } }),
  );
  const client = new WaslClient({ baseUrl: "https://x.example", apiKey: "k", fetch: fetchImpl });
  await assert.rejects(client.confirmReviewItem("rev_1", { bindSender: true }), WaslApiError);
  assert.equal(fetchImpl.calls.length, 1);
  assert.deepEqual(JSON.parse(fetchImpl.calls[0].init.body), { bind_sender: true });
});

test("client: network failure and timeout surface as typed errors", async () => {
  const down = new WaslClient({
    baseUrl: "https://x.example",
    apiKey: "k",
    maxRetries: 0,
    fetch: async () => {
      throw new TypeError("fetch failed");
    },
  });
  await assert.rejects(down.health(), WaslNetworkError);

  const slow = new WaslClient({
    baseUrl: "https://x.example",
    apiKey: "k",
    maxRetries: 0,
    timeoutMs: 20,
    fetch: (_url, init) =>
      new Promise((_resolve, reject) => {
        init.signal.addEventListener("abort", () => reject(new Error("aborted")));
      }),
  });
  await assert.rejects(slow.health(), WaslTimeoutError);
});

test("client: constructor validates config", () => {
  assert.throws(() => new WaslClient({ baseUrl: "", apiKey: "k" }), TypeError);
  assert.throws(() => new WaslClient({ baseUrl: "https://x.example", apiKey: "" }), TypeError);
  assert.throws(() => new WaslClient({ baseUrl: "not a url", apiKey: "k" }));
});
