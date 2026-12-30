import { WaslApiError, WaslNetworkError, WaslTimeoutError } from "./errors.js";
import { parseAmount } from "./money.js";
import type {
  ConfirmReviewInput,
  ConfirmReviewResult,
  CreateIntentInput,
  Health,
  Intent,
  ReviewItem,
  ReviewStatus,
} from "./types.js";

export interface WaslClientOptions {
  /** Base URL of your self-hosted Wasl backend, e.g. "https://wasl.example.com". */
  baseUrl: string;
  /** Backend API key (`WASL_API_KEY`). Server-side only — never ship to browsers/mobile. */
  apiKey: string;
  /** Per-request timeout in ms. Default 10_000. */
  timeoutMs?: number;
  /**
   * Max retries for safe operations (GETs, idempotent intent creation,
   * cancel) on network errors, timeouts, 429 and 5xx. Default 2.
   * Non-idempotent review confirm/dismiss are never auto-retried.
   */
  maxRetries?: number;
  /** Custom fetch implementation (tests, proxies). Default: global fetch. */
  fetch?: typeof fetch;
}

export interface RequestOptions {
  signal?: AbortSignal;
  timeoutMs?: number;
}

const DEFAULT_TIMEOUT_MS = 10_000;
const DEFAULT_MAX_RETRIES = 2;

/**
 * Client for a self-hosted Wasl backend.
 *
 * ```ts
 * import { WaslClient, payableAmount } from "wasl-pay";
 *
 * const wasl = new WaslClient({
 *   baseUrl: process.env.WASL_URL!,
 *   apiKey: process.env.WASL_API_KEY!,
 * });
 * const intent = await wasl.createIntent({
 *   externalRef: "order-123",
 *   provider: "instapay",
 *   amount: "500.00",
 * });
 * // Show the payer: transfer exactly payableAmount(intent) (e.g. "500.37")
 * // and put intent.reference_code in the note.
 * ```
 */
export class WaslClient {
  readonly #baseUrl: string;
  readonly #apiKey: string;
  readonly #timeoutMs: number;
  readonly #maxRetries: number;
  readonly #fetch: typeof fetch;

  constructor(options: WaslClientOptions) {
    if (!options.baseUrl) throw new TypeError("WaslClient: baseUrl is required");
    if (!options.apiKey) throw new TypeError("WaslClient: apiKey is required");
    // Validate URL shape early; strip trailing slashes for path joining.
    this.#baseUrl = new URL(options.baseUrl).toString().replace(/\/+$/, "");
    this.#apiKey = options.apiKey;
    this.#timeoutMs = options.timeoutMs ?? DEFAULT_TIMEOUT_MS;
    this.#maxRetries = options.maxRetries ?? DEFAULT_MAX_RETRIES;
    const fetchImpl = options.fetch ?? globalThis.fetch;
    if (typeof fetchImpl !== "function") {
      throw new TypeError("WaslClient: global fetch unavailable — use Node >= 18 or pass fetch");
    }
    this.#fetch = fetchImpl;
  }

  /** Liveness check (unauthenticated on the backend). */
  async health(options?: RequestOptions): Promise<Health> {
    return this.#request<Health>("GET", "/v1/health", { retry: true, ...options });
  }

  /**
   * Create a payment intent. Safe to retry: the idempotency key defaults
   * to `intent:<externalRef>`, so a repeated create returns the original
   * intent (same tag/reference) instead of allocating a new one.
   */
  async createIntent(input: CreateIntentInput, options?: RequestOptions): Promise<Intent> {
    parseAmount(input.amount); // fail fast client-side on float-ish input
    const body: Record<string, string> = {
      external_ref: input.externalRef,
      provider: input.provider,
      amount: input.amount.trim(),
    };
    if (input.currency !== undefined) body.currency = input.currency;
    if (input.expiresAt !== undefined) {
      body.expires_at =
        input.expiresAt instanceof Date ? input.expiresAt.toISOString() : input.expiresAt;
    }
    if (input.payerHint !== undefined) body.payer_hint = input.payerHint;
    const idempotencyKey = input.idempotencyKey ?? `intent:${input.externalRef}`;
    const res = await this.#request<{ intent: Intent }>("POST", "/v1/intents", {
      body,
      headers: { "Idempotency-Key": idempotencyKey },
      retry: true,
      ...options,
    });
    return res.intent;
  }

  async getIntent(id: string, options?: RequestOptions): Promise<Intent> {
    const res = await this.#request<{ intent: Intent }>(
      "GET",
      `/v1/intents/${encodeURIComponent(id)}`,
      { retry: true, ...options },
    );
    return res.intent;
  }

  /** Cancel a pending intent. Cancelling twice is a no-op on the backend. */
  async cancelIntent(id: string, options?: RequestOptions): Promise<Intent> {
    const res = await this.#request<{ intent: Intent }>(
      "POST",
      `/v1/intents/${encodeURIComponent(id)}/cancel`,
      { retry: true, ...options },
    );
    return res.intent;
  }

  /** List manual-review items, newest first. */
  async listReviewItems(status?: ReviewStatus, options?: RequestOptions): Promise<ReviewItem[]> {
    const query = status === undefined ? "" : `?status=${encodeURIComponent(status)}`;
    const res = await this.#request<{ review_items: ReviewItem[] }>(
      "GET",
      `/v1/review-items${query}`,
      { retry: true, ...options },
    );
    return res.review_items;
  }

  /**
   * Manually confirm a review item against an intent. Not auto-retried:
   * if the response is lost, check the item/intent state before retrying
   * (a second confirm returns 409 `review_already_resolved`).
   */
  async confirmReviewItem(
    id: string,
    input: ConfirmReviewInput = {},
    options?: RequestOptions,
  ): Promise<ConfirmReviewResult> {
    const body: Record<string, string | boolean> = {};
    if (input.intentId !== undefined) body.intent_id = input.intentId;
    if (input.bindSender !== undefined) body.bind_sender = input.bindSender;
    return this.#request<ConfirmReviewResult>(
      "POST",
      `/v1/review-items/${encodeURIComponent(id)}/confirm`,
      { body, retry: false, ...options },
    );
  }

  /** Dismiss a review item with a reason. Not auto-retried (see above). */
  async dismissReviewItem(
    id: string,
    reason: string,
    options?: RequestOptions,
  ): Promise<ReviewItem> {
    const res = await this.#request<{ review_item: ReviewItem }>(
      "POST",
      `/v1/review-items/${encodeURIComponent(id)}/dismiss`,
      { body: { reason }, retry: false, ...options },
    );
    return res.review_item;
  }

  async #request<T>(
    method: string,
    path: string,
    opts: {
      body?: unknown;
      headers?: Record<string, string>;
      retry: boolean;
      signal?: AbortSignal;
      timeoutMs?: number;
    },
  ): Promise<T> {
    const maxAttempts = opts.retry ? this.#maxRetries + 1 : 1;
    let lastError: unknown;
    for (let attempt = 0; attempt < maxAttempts; attempt++) {
      if (attempt > 0) await sleep(backoffMs(attempt), opts.signal);
      try {
        return await this.#attempt<T>(method, path, opts);
      } catch (err) {
        lastError = err;
        if (!isRetryable(err) || opts.signal?.aborted) throw err;
      }
    }
    throw lastError;
  }

  async #attempt<T>(
    method: string,
    path: string,
    opts: {
      body?: unknown;
      headers?: Record<string, string>;
      signal?: AbortSignal;
      timeoutMs?: number;
    },
  ): Promise<T> {
    const timeoutMs = opts.timeoutMs ?? this.#timeoutMs;
    const controller = new AbortController();
    let timedOut = false;
    const timer = setTimeout(() => {
      timedOut = true;
      controller.abort();
    }, timeoutMs);
    const onCallerAbort = () => controller.abort(opts.signal?.reason);
    if (opts.signal) {
      if (opts.signal.aborted) controller.abort(opts.signal.reason);
      else opts.signal.addEventListener("abort", onCallerAbort, { once: true });
    }
    let response: Response;
    try {
      response = await this.#fetch(`${this.#baseUrl}${path}`, {
        method,
        headers: {
          Authorization: `Bearer ${this.#apiKey}`,
          Accept: "application/json",
          ...(opts.body !== undefined ? { "Content-Type": "application/json" } : {}),
          ...opts.headers,
        },
        ...(opts.body !== undefined ? { body: JSON.stringify(opts.body) } : {}),
        signal: controller.signal,
      });
    } catch (err) {
      if (timedOut) {
        throw new WaslTimeoutError(
          `Wasl request ${method} ${path} timed out after ${timeoutMs}ms`,
          {
            cause: err,
          },
        );
      }
      if (opts.signal?.aborted) throw err;
      throw new WaslNetworkError(`Wasl request ${method} ${path} failed`, { cause: err });
    } finally {
      clearTimeout(timer);
      opts.signal?.removeEventListener("abort", onCallerAbort);
    }

    const text = await response.text();
    let data: unknown;
    try {
      data = text === "" ? undefined : JSON.parse(text);
    } catch {
      data = undefined;
    }
    if (!response.ok) {
      const apiError = extractApiError(data);
      throw new WaslApiError(
        response.status,
        apiError?.code ?? "unknown_error",
        apiError?.message ?? `unexpected response: ${text.slice(0, 200)}`,
        apiError?.request_id ?? response.headers.get("x-request-id") ?? undefined,
      );
    }
    return data as T;
  }
}

function extractApiError(
  data: unknown,
): { code: string; message: string; request_id?: string } | undefined {
  if (typeof data !== "object" || data === null) return undefined;
  const error = (data as { error?: unknown }).error;
  if (typeof error !== "object" || error === null) return undefined;
  const { code, message, request_id } = error as Record<string, unknown>;
  if (typeof code !== "string" || typeof message !== "string") return undefined;
  return {
    code,
    message,
    ...(typeof request_id === "string" ? { request_id } : {}),
  };
}

function isRetryable(err: unknown): boolean {
  if (err instanceof WaslApiError) return err.retryable;
  return err instanceof WaslNetworkError || err instanceof WaslTimeoutError;
}

/** Exponential backoff with jitter: ~200ms, ~400ms, ~800ms, capped at 5s. */
function backoffMs(attempt: number): number {
  const base = Math.min(200 * 2 ** (attempt - 1), 5000);
  return base + Math.random() * 100;
}

function sleep(ms: number, signal?: AbortSignal): Promise<void> {
  return new Promise((resolve, reject) => {
    const timer = setTimeout(resolve, ms);
    signal?.addEventListener(
      "abort",
      () => {
        clearTimeout(timer);
        reject(signal.reason);
      },
      { once: true },
    );
  });
}
