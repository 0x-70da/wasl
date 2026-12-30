/** Base class for every error this SDK throws. */
export class WaslError extends Error {
  constructor(message: string, options?: { cause?: unknown }) {
    super(message, options);
    this.name = new.target.name;
  }
}

/**
 * The backend answered with an error:
 * `{"error":{"code","message","request_id"}}`.
 * Branch on {@link WaslApiError.code} (e.g. "tag_exhausted",
 * "idempotency_conflict", "unauthorized", "not_found").
 */
export class WaslApiError extends WaslError {
  readonly status: number;
  readonly code: string;
  readonly requestId: string | undefined;

  constructor(status: number, code: string, message: string, requestId?: string) {
    super(`Wasl API error ${status} (${code}): ${message}`);
    this.status = status;
    this.code = code;
    this.requestId = requestId;
  }

  /** True for 429/5xx — the request may succeed if retried later. */
  get retryable(): boolean {
    return this.status === 429 || this.status >= 500;
  }
}

/** The request never reached the backend (DNS, connection, abort by caller). */
export class WaslNetworkError extends WaslError {}

/** The request exceeded the configured timeout. */
export class WaslTimeoutError extends WaslError {}

/** Webhook signature/timestamp/payload verification failed. */
export class WaslWebhookError extends WaslError {
  readonly code: "invalid_signature" | "timestamp_out_of_tolerance" | "invalid_payload";

  constructor(
    code: "invalid_signature" | "timestamp_out_of_tolerance" | "invalid_payload",
    message: string,
  ) {
    super(message);
    this.code = code;
  }
}
