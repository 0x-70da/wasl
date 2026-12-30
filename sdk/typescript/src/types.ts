/**
 * Wire types for the Wasl backend API (v1). Field names match the backend
 * JSON exactly (snake_case) so nothing is lost in translation. Money is
 * always integer piasters (1 EGP = 100 piasters) — never floats.
 */

/** Known providers. The `(string & {})` keeps autocomplete while allowing future providers. */
export type ProviderId = "instapay" | "vodafone_cash" | (string & {});

export type IntentStatus = "pending" | "confirmed" | "cancelled";
export type TaggingMode = "amount_tag" | "reference_only";
export type ReviewStatus = "open" | "confirmed" | "dismissed";
export type MatchSignal = "tagged_amount" | "reference_exact" | "scoring" | "manual_confirm";
export type MatchTier = "deterministic" | "high" | "manual";

export interface Intent {
  id: string;
  external_ref: string;
  provider: ProviderId;
  currency: string;
  /**
   * Payer-visible amount in piasters. For `amount_tag` providers this
   * already includes the tag (create "500.00" → amount 50037, tag "37"):
   * show the payer exactly this amount. Use {@link payableAmount}.
   */
  amount: number;
  /** Whole-pound base in piasters (amount minus tag). */
  base_amount: number;
  tag?: string;
  tagging_mode: TaggingMode;
  /** Human reference code (e.g. "WSL-1A2B3C4D") to put in the transfer note. */
  reference_code: string;
  payer_hint?: string;
  status: IntentStatus;
  created_at: string;
  expires_at: string;
  confirmed_at?: string;
  cancelled_at?: string;
  match_id?: string;
  late_match: boolean;
}

export interface Match {
  id: string;
  intent_id: string;
  event_id: string;
  provider: ProviderId;
  /** Confirmed amount in piasters. */
  amount: number;
  signal: MatchSignal;
  tier: MatchTier;
  score: number;
  late_match: boolean;
  sender_bound: boolean;
  created_at: string;
}

export interface ScoredCandidate {
  intent_id: string;
  score: number;
  late?: boolean;
}

export interface ReviewItem {
  id: string;
  event_id?: string;
  intent_id?: string;
  match_id?: string;
  provider?: ProviderId;
  /** Parsed amount in piasters, when the notification could be parsed. */
  amount?: number;
  sender_hint?: string;
  /** e.g. "ambiguous_match", "spoof_suspect", "unparsed_notification". */
  reason: string;
  status: ReviewStatus;
  score?: number;
  candidates?: ScoredCandidate[];
  resolution_note?: string;
  created_at: string;
  resolved_at?: string;
}

/** Payload of the `payment.confirmed` webhook. */
export interface PaymentConfirmedPayload {
  intent: Intent;
  match: Match;
  event_id: string;
  late_match: boolean;
}

export interface Health {
  status: string;
  service: string;
  time: string;
}

export interface CreateIntentInput {
  /** Your order/payment id. 3–128 chars: letters, digits, `.` `_` `:` `-`. */
  externalRef: string;
  provider: ProviderId;
  /**
   * Decimal string in EGP, e.g. "500" or "500.00". Strings only — floats
   * cannot represent money exactly. For fractional providers the backend
   * adds a unique tag: "500.00" may become payable "500.37".
   */
  amount: string;
  /** Only "EGP" is supported today. Default "EGP". */
  currency?: string;
  /** Default: backend default (30 minutes). Bounds: 1 minute – 24 hours. */
  expiresAt?: Date | string;
  /** Expected sender name/phone hint, improves scoring matches. */
  payerHint?: string;
  /**
   * Idempotency key. Defaults to `intent:<externalRef>`, so retrying the
   * same create (even from another process) returns the same intent
   * instead of allocating a second tag.
   */
  idempotencyKey?: string;
}

export interface ConfirmReviewInput {
  /** Intent to confirm. Defaults to the review item's suggested intent. */
  intentId?: string;
  /** Bind the sender to this payer for future scoring matches. */
  bindSender?: boolean;
}

export interface ConfirmReviewResult {
  review_item: ReviewItem;
  intent: Intent;
  match: Match | null;
}
