import Alert from "@mui/material/Alert";
import AlertTitle from "@mui/material/AlertTitle";
import Button from "@mui/material/Button";
import Typography from "@mui/material/Typography";
import { useEffect, useState } from "react";
import { describeError } from "../lib/problem";

/** Counts down once per second from `seconds`; restarts whenever `token` changes. */
export function useCountdown(seconds: number | null, token: unknown): number {
  const [remaining, setRemaining] = useState(seconds ?? 0);
  useEffect(() => {
    setRemaining(seconds ?? 0);
    if (!seconds) return undefined;
    const id = setInterval(() => {
      setRemaining((value) => {
        if (value <= 1) {
          clearInterval(id);
          return 0;
        }
        return value - 1;
      });
    }, 1000);
    return () => clearInterval(id);
  }, [seconds, token]);
  return remaining;
}

interface ErrorStateProps {
  error: unknown;
  /** What was being done, for the heading context, e.g. "Scene search". */
  subject?: string;
  onRetry?: () => void;
  retryLabel?: string;
}

/**
 * One consistent presentation for failed requests: permission/denied, rate limited (with the
 * server's Retry-After honoured), timeout, unavailable, not found and network errors. Only the
 * contractually safe Problem fields are shown, plus the request id for support.
 */
export function ErrorState({ error, subject, onRetry, retryLabel = "Try again" }: ErrorStateProps) {
  const info = describeError(error);
  const waitSeconds =
    info.category === "rate_limited" || info.category === "unavailable"
      ? info.retryAfterSeconds
      : null;
  const remaining = useCountdown(waitSeconds, error);
  // Retrying cannot fix a rejected request, a missing item or a conflict.
  const retryUseful = !["validation", "not_found", "conflict"].includes(info.category);

  return (
    <Alert
      severity={info.category === "rate_limited" ? "warning" : "error"}
      data-testid="error-state"
      data-error-category={info.category}
      action={
        onRetry && retryUseful ? (
          <Button color="inherit" size="small" onClick={onRetry} disabled={remaining > 0}>
            {remaining > 0 ? `${retryLabel} in ${remaining} s` : retryLabel}
          </Button>
        ) : undefined
      }
    >
      <AlertTitle>{subject ? `${subject}: ${info.title}` : info.title}</AlertTitle>
      {info.message}
      {remaining > 0 && (
        <Typography variant="body2" role="status">
          The server asked to wait {remaining} s before trying again.
        </Typography>
      )}
      {info.requestId && (
        <Typography variant="caption" component="p">
          Reference: {info.requestId}
        </Typography>
      )}
    </Alert>
  );
}
