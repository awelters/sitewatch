import { act, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import { ApiError } from "../lib/api/fetcher";
import { ErrorState } from "./ErrorState";

function httpError(
  status: number,
  code: string,
  extra: { retryAfter?: number; detail?: string } = {},
) {
  const error = new ApiError({
    kind: "http",
    status,
    problem: {
      type: "about:blank",
      title: "t",
      status,
      code: code as never,
      requestId: "unit-test-1",
      ...(extra.detail ? { detail: extra.detail } : {}),
    },
    message: "t",
  });
  error.retryAfterSeconds = extra.retryAfter ?? null;
  return error;
}

afterEach(() => vi.useRealTimers());

describe("ErrorState", () => {
  it("counts down the server's Retry-After and then enables the retry button", () => {
    vi.useFakeTimers();
    render(
      <ErrorState
        error={httpError(429, "upstream_rate_limited", { retryAfter: 2 })}
        onRetry={() => undefined}
      />,
    );
    expect(screen.getByRole("button", { name: "Try again in 2 s" })).toBeDisabled();
    act(() => {
      vi.advanceTimersByTime(1000);
    });
    expect(screen.getByRole("button", { name: "Try again in 1 s" })).toBeDisabled();
    act(() => {
      vi.advanceTimersByTime(1000);
    });
    expect(screen.getByRole("button", { name: "Try again" })).toBeEnabled();
  });

  it("shows only safe problem fields and the request id", () => {
    render(
      <ErrorState
        error={httpError(502, "upstream_denied", { detail: "The provider denied access." })}
      />,
    );
    const alert = screen.getByTestId("error-state");
    expect(alert).toHaveAttribute("data-error-category", "denied");
    expect(alert).toHaveTextContent("The provider denied access.");
    expect(alert).toHaveTextContent("Reference: unit-test-1");
  });

  it("describes a network failure without a status and offers retry", () => {
    const error = new ApiError({ kind: "network", status: null, problem: null, message: "x" });
    render(<ErrorState error={error} onRetry={() => undefined} />);
    expect(screen.getByTestId("error-state")).toHaveAttribute("data-error-category", "network");
    expect(screen.getByRole("button", { name: "Try again" })).toBeEnabled();
  });

  it("falls back to a generic message for an unknown error", () => {
    render(<ErrorState error={new Error("secret internals")} />);
    expect(screen.getByTestId("error-state")).not.toHaveTextContent("secret internals");
  });
});
