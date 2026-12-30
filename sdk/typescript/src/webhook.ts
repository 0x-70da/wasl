import { createHmac, timingSafeEqual } from "node:crypto";
import { WaslWebhookError } from "./errors.js";
import type { PaymentConfirmedPayload, ReviewItem } from "./types.js";

/** Headers the Wasl backend sends with every webhook delivery. */
export const WEBHOOK_HEADERS = {
  signature: "x-wasl-signature",
  event: "x-wasl-event",
  delivery: "x-wasl-delivery",
  timestamp: "x-wasl-timestamp",
} as const;

export type WebhookEventName = "payment.confirmed" | "review.created" | (string & {});

/** A verified webhook with its typed payload. */
export type WaslWebhookEvent =
  | { type: "payment.confirmed"; deliveryId: string | undefined; data: PaymentConfirmedPayload }
  | { type: "review.created"; deliveryId: string | undefined; data: ReviewItem }
  | { type: string; deliveryId: string | undefined; data: unknown };

export interface VerifyWebhookOptions {
  /** Raw request body exactly as received (string or Buffer). Never re-stringify parsed JSON. */
  payload: string | Buffer;
  /** `X-Wasl-Signature` header value: `v1=<hex hmac>`. */
  signature: string | undefined;
  /** `X-Wasl-Timestamp` header value: unix seconds. */
  timestamp: string | undefined;
  /** `X-Wasl-Event` header value. */
  event: string | undefined;
  /** `X-Wasl-Delivery` header value — use it to dedupe redeliveries. */
  deliveryId?: string | undefined;
  /** Webhook secret (`WASL_WEBHOOK_SECRET`). */
  secret: string;
  /** Max clock difference in seconds. Default 300 (5 minutes). */
  toleranceSeconds?: number;
  /** Override "now" (unix seconds) for tests. */
  nowSeconds?: number;
}

/**
 * Verify a Wasl webhook and return the typed event.
 *
 * Signature scheme (matches the Go backend):
 * `X-Wasl-Signature: v1=hex(HMAC-SHA256(secret, timestamp + "." + rawBody))`
 *
 * Throws {@link WaslWebhookError} on bad signature, stale timestamp
 * (replay protection) or malformed payload. Respond 2xx only after this
 * succeeds; the backend retries with backoff otherwise. Dedupe on
 * `deliveryId` — deliveries are at-least-once.
 */
export function verifyWebhook(options: VerifyWebhookOptions): WaslWebhookEvent {
  const { payload, signature, timestamp, event, deliveryId, secret } = options;
  if (!secret) throw new TypeError("verifyWebhook: secret is required");
  if (!signature || !timestamp || !event) {
    throw new WaslWebhookError(
      "invalid_signature",
      "missing X-Wasl-Signature, X-Wasl-Timestamp or X-Wasl-Event header",
    );
  }
  const ts = Number(timestamp);
  if (!Number.isSafeInteger(ts) || ts <= 0) {
    throw new WaslWebhookError("invalid_signature", "invalid X-Wasl-Timestamp header");
  }
  const tolerance = options.toleranceSeconds ?? 300;
  const now = options.nowSeconds ?? Math.floor(Date.now() / 1000);
  if (Math.abs(now - ts) > tolerance) {
    throw new WaslWebhookError(
      "timestamp_out_of_tolerance",
      `webhook timestamp ${ts} is outside ±${tolerance}s of ${now}`,
    );
  }

  const body = typeof payload === "string" ? Buffer.from(payload, "utf8") : payload;
  const expected = `v1=${createHmac("sha256", secret).update(`${timestamp}.`).update(body).digest("hex")}`;
  const expectedBuf = Buffer.from(expected, "utf8");
  const actualBuf = Buffer.from(signature, "utf8");
  if (expectedBuf.length !== actualBuf.length || !timingSafeEqual(expectedBuf, actualBuf)) {
    throw new WaslWebhookError("invalid_signature", "webhook signature verification failed");
  }

  let data: unknown;
  try {
    data = JSON.parse(body.toString("utf8"));
  } catch {
    throw new WaslWebhookError("invalid_payload", "webhook payload is not valid JSON");
  }
  if (event === "payment.confirmed") {
    return { type: event, deliveryId, data: data as PaymentConfirmedPayload };
  }
  if (event === "review.created") {
    return { type: event, deliveryId, data: data as ReviewItem };
  }
  return { type: event, deliveryId, data };
}

/**
 * Convenience wrapper taking a headers record (Node/Express style,
 * case-insensitive keys, string or string[] values).
 */
export function verifyWebhookFromHeaders(
  payload: string | Buffer,
  headers: Record<string, string | string[] | undefined>,
  secret: string,
  options?: { toleranceSeconds?: number; nowSeconds?: number },
): WaslWebhookEvent {
  const get = (name: string): string | undefined => {
    for (const [key, value] of Object.entries(headers)) {
      if (key.toLowerCase() === name) return Array.isArray(value) ? value[0] : value;
    }
    return undefined;
  };
  return verifyWebhook({
    payload,
    signature: get(WEBHOOK_HEADERS.signature),
    timestamp: get(WEBHOOK_HEADERS.timestamp),
    event: get(WEBHOOK_HEADERS.event),
    deliveryId: get(WEBHOOK_HEADERS.delivery),
    secret,
    ...options,
  });
}
