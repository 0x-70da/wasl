import type { Intent } from "./types.js";

/**
 * Format integer piasters as a decimal string with exactly 2 decimals:
 * `formatAmount(50037) === "500.37"`. Exact integer arithmetic, no floats.
 */
export function formatAmount(piasters: number): string {
  if (!Number.isSafeInteger(piasters)) {
    throw new TypeError(`formatAmount: expected integer piasters, got ${piasters}`);
  }
  const sign = piasters < 0 ? "-" : "";
  const abs = Math.abs(piasters);
  const whole = Math.floor(abs / 100);
  const frac = String(abs % 100).padStart(2, "0");
  return `${sign}${whole}.${frac}`;
}

/**
 * Parse a decimal string ("500", "500.5", "500.37") into integer piasters.
 * Rejects floats-as-numbers, signs, thousands separators and >2 decimals —
 * the same rules the backend applies.
 */
export function parseAmount(amount: string): number {
  if (typeof amount !== "string") {
    throw new TypeError("parseAmount: amount must be a decimal string, not a number");
  }
  const match = /^(\d+)(?:\.(\d{1,2}))?$/.exec(amount.trim());
  if (!match) {
    throw new TypeError(`parseAmount: invalid decimal amount ${JSON.stringify(amount)}`);
  }
  const whole = Number(match[1]);
  const frac = match[2] === undefined ? 0 : Number(match[2].padEnd(2, "0"));
  const total = whole * 100 + frac;
  if (!Number.isSafeInteger(total) || total <= 0) {
    throw new TypeError(`parseAmount: amount out of range ${JSON.stringify(amount)}`);
  }
  return total;
}

/**
 * The exact amount string to show the payer for an intent, e.g. "500.37".
 * For `reference_only` providers (whole pounds only, e.g. Vodafone Cash)
 * this is the whole amount and the payer must include
 * `intent.reference_code` in the transfer note instead.
 */
export function payableAmount(intent: Intent): string {
  return formatAmount(intent.amount);
}
