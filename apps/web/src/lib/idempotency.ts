/** Matches the contract's Idempotency-Key pattern `^[A-Za-z0-9._~-]{8,128}$`. */
export function newIdempotencyKey(): string {
  return `sw-${crypto.randomUUID()}`;
}
