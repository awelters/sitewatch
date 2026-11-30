import type { JobFailure } from "../generated/api";
import { ApiError } from "./api/fetcher";
import type { FieldIssue } from "./api/validate";

export type ErrorCategory =
  | "denied"
  | "rate_limited"
  | "timeout"
  | "unavailable"
  | "not_found"
  | "validation"
  | "conflict"
  | "network"
  | "invalid_response"
  | "unknown";

export interface ErrorInfo {
  category: ErrorCategory;
  title: string;
  message: string;
  /** Seconds the server asked us to wait before retrying, when known. */
  retryAfterSeconds: number | null;
  /** Whether trying the same request again can plausibly help. */
  retryable: boolean;
  requestId: string | null;
  fieldErrors: FieldIssue[];
}

const defaults: Record<ErrorCategory, { title: string; message: string; retryable: boolean }> = {
  denied: {
    title: "Imagery access denied",
    message:
      "The imagery provider denied access, or this account is not entitled to that imagery. Retrying will not help until access is fixed.",
    retryable: false,
  },
  rate_limited: {
    title: "Provider rate limit reached",
    message: "The imagery provider is rate limiting this application. Wait, then try again.",
    retryable: true,
  },
  timeout: {
    title: "Imagery provider timed out",
    message: "The imagery provider did not answer in time. Trying again may work.",
    retryable: true,
  },
  unavailable: {
    title: "Service temporarily unavailable",
    message: "A dependency is temporarily unavailable. Try again shortly.",
    retryable: true,
  },
  not_found: {
    title: "Not found",
    message: "The requested item does not exist.",
    retryable: false,
  },
  validation: {
    title: "The request was rejected",
    message: "The server rejected the request. Check the highlighted fields.",
    retryable: false,
  },
  conflict: {
    title: "Conflicting request",
    message: "This request conflicts with an earlier one. Start a new request.",
    retryable: false,
  },
  network: {
    title: "Could not reach the server",
    message: "Check your connection and try again.",
    retryable: true,
  },
  invalid_response: {
    title: "Unexpected server response",
    message: "The server's answer did not match the API contract, so it was not used.",
    retryable: true,
  },
  unknown: {
    title: "Something went wrong",
    message: "The request failed unexpectedly. Try again.",
    retryable: true,
  },
};

const byCode: Record<string, ErrorCategory> = {
  validation_failed: "validation",
  not_found: "not_found",
  conflict: "conflict",
  idempotency_conflict: "conflict",
  upstream_denied: "denied",
  upstream_rate_limited: "rate_limited",
  upstream_timeout: "timeout",
  upstream_unavailable: "unavailable",
  unavailable: "unavailable",
  internal_error: "unknown",
};

function byStatus(status: number | null): ErrorCategory {
  switch (status) {
    case 400:
      return "validation";
    case 401:
    case 403:
      return "denied";
    case 404:
      return "not_found";
    case 409:
      return "conflict";
    case 429:
      return "rate_limited";
    case 502:
      return "denied";
    case 503:
      return "unavailable";
    case 504:
      return "timeout";
    default:
      return "unknown";
  }
}

/** Turns anything a failed query or mutation can throw into safe, displayable text. */
export function describeError(error: unknown): ErrorInfo {
  if (!(error instanceof ApiError)) {
    return {
      ...defaults.unknown,
      category: "unknown",
      retryAfterSeconds: null,
      requestId: null,
      fieldErrors: [],
    };
  }
  let category: ErrorCategory;
  if (error.kind === "network") category = "network";
  else if (error.kind === "invalid_response") category = "invalid_response";
  else category = (error.code && byCode[error.code]) || byStatus(error.status);

  const base = defaults[category];
  const detail = error.problem?.detail;
  return {
    category,
    title: base.title,
    // Problem.detail is contractually safe to display (no credentials or upstream bodies).
    message: detail && detail.length > 0 ? detail : base.message,
    retryAfterSeconds: error.retryAfterSeconds,
    retryable: base.retryable,
    requestId: error.requestId,
    fieldErrors: error.problem?.errors ?? [],
  };
}

const failureTitles: Record<string, string> = {
  upstream_denied: "The imagery provider denied access",
  upstream_rate_limited: "The imagery provider rate limited the render",
  upstream_timeout: "The imagery provider timed out",
  upstream_unavailable: "The imagery provider was unavailable",
  no_imagery: "No imagery was available for this pair",
  processing_failed: "Image processing failed",
  artifact_failed: "The rendered images could not be stored",
  internal_error: "An internal error stopped the job",
};

export function describeJobFailure(failure: JobFailure): {
  title: string;
  message: string;
  advice: string;
} {
  return {
    title: failureTitles[failure.code] ?? "The comparison failed",
    message: failure.message,
    advice: failure.retryable
      ? "This kind of failure may be temporary. Start a new comparison to try again."
      : "Retrying the same request is unlikely to help.",
  };
}
