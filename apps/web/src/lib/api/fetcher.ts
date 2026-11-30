import type { Problem } from "../../generated/api";

/**
 * The Fetch mutator used by every generated Orval call (see tools/codegen/orval.config.mjs).
 *
 * Orval's default Fetch client resolves non-2xx responses as ordinary values, which would never
 * put a TanStack Query into its error state. This adapter instead:
 *  - rejects every non-2xx response with an `ApiError` carrying the parsed Problem Details;
 *  - forwards `AbortSignal` unchanged (cancellation reaches the network request) and rethrows an
 *    abort as-is so TanStack Query treats it as a cancellation, not a failure;
 *  - handles empty bodies (204/205/304 or a zero-length body) without trying to parse them;
 *  - returns binary responses (such as artifacts) as a `Blob`.
 */

export type ApiErrorKind =
  /** The server answered with a non-2xx status. */
  | "http"
  /** The request never produced a response (offline, DNS, connection reset). */
  | "network"
  /** A 2xx response whose body could not be parsed. */
  | "invalid_response";

export class ApiError extends Error {
  readonly kind: ApiErrorKind;
  readonly status: number | null;
  /** Parsed `application/problem+json` body, when the server sent a well-formed one. */
  readonly problem: Problem | null;

  constructor(init: {
    kind: ApiErrorKind;
    status: number | null;
    problem: Problem | null;
    message: string;
    cause?: unknown;
  }) {
    super(init.message, { cause: init.cause });
    this.name = "ApiError";
    this.kind = init.kind;
    this.status = init.status;
    this.problem = init.problem;
  }

  /** Stable application error code (`not_found`, `validation_failed`, ...), when known. */
  get code(): string | null {
    return this.problem?.code ?? null;
  }

  get requestId(): string | null {
    return this.problem?.requestId ?? null;
  }

  /** Seconds to wait before retrying, from the Problem body or the `Retry-After` header. */
  retryAfterSeconds: number | null = null;
}

export function isAbortError(error: unknown): boolean {
  return error instanceof DOMException
    ? error.name === "AbortError"
    : (error as { name?: string })?.name === "AbortError";
}

function isProblem(value: unknown): value is Problem {
  if (typeof value !== "object" || value === null) return false;
  const v = value as Record<string, unknown>;
  return (
    typeof v.title === "string" &&
    typeof v.status === "number" &&
    typeof v.code === "string" &&
    typeof v.requestId === "string"
  );
}

const EMPTY_STATUSES = new Set([204, 205, 304]);

async function readBody(res: Response): Promise<unknown> {
  if (EMPTY_STATUSES.has(res.status)) return undefined;
  const type = res.headers.get("content-type") ?? "";
  if (type.startsWith("image/") || type === "application/octet-stream") return res.blob();
  const text = await res.text();
  if (text === "") return undefined;
  if (type.includes("json")) return JSON.parse(text) as unknown;
  return text;
}

export async function apiFetch<T>(url: string, options?: RequestInit): Promise<T> {
  let res: Response;
  try {
    res = await fetch(url, options);
  } catch (error) {
    if (isAbortError(error)) throw error;
    throw new ApiError({
      kind: "network",
      status: null,
      problem: null,
      message: "The server could not be reached.",
      cause: error,
    });
  }

  if (!res.ok) {
    let problem: Problem | null = null;
    try {
      const body = await readBody(res);
      if (isProblem(body)) problem = body;
    } catch (error) {
      if (isAbortError(error)) throw error;
      // A malformed error body still yields an ApiError with the status.
    }
    const err = new ApiError({
      kind: "http",
      status: res.status,
      problem,
      message: problem?.title ?? `Request failed with HTTP ${res.status}`,
    });
    const header = Number(res.headers.get("retry-after"));
    err.retryAfterSeconds =
      problem?.retryAfterSeconds ??
      (Number.isFinite(header) && res.headers.has("retry-after") ? header : null);
    throw err;
  }

  try {
    const data = await readBody(res);
    return { data, status: res.status, headers: res.headers } as T;
  } catch (error) {
    if (isAbortError(error)) throw error;
    throw new ApiError({
      kind: "invalid_response",
      status: res.status,
      problem: null,
      message: "The response body could not be read.",
      cause: error,
    });
  }
}
