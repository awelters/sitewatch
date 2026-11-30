import Alert from "@mui/material/Alert";
import AlertTitle from "@mui/material/AlertTitle";
import Chip from "@mui/material/Chip";
import LinearProgress from "@mui/material/LinearProgress";
import Stack from "@mui/material/Stack";
import Typography from "@mui/material/Typography";
import type { UseQueryResult } from "@tanstack/react-query";
import { ErrorState } from "../../components/ErrorState";
import type { Job } from "../../generated/api";
import { isTerminalJobState } from "../../lib/api/queries";
import { formatUtc } from "../../lib/format";
import { describeJobFailure } from "../../lib/problem";

const stateText: Record<Job["state"], string> = {
  queued: "Queued",
  running: "Running",
  succeeded: "Succeeded",
  failed: "Failed",
};

/** Job state for a comparison. Polling itself is owned by the query (see `jobOptions`). */
export function JobProgress({
  query,
  pollIntervalMs,
}: {
  query: UseQueryResult<Job>;
  pollIntervalMs: number;
}) {
  if (query.isPending) {
    return (
      <Typography role="status" data-testid="job-loading">
        Loading job status…
      </Typography>
    );
  }
  if (query.isError && !query.data) {
    return (
      <ErrorState error={query.error} subject="Job status" onRetry={() => void query.refetch()} />
    );
  }
  const job = query.data;
  if (!job) return null;

  const terminal = isTerminalJobState(job.state);
  const failure = job.failure ? describeJobFailure(job.failure) : null;
  const retryWait = job.state === "queued" && job.attempts > 0;

  return (
    <Stack spacing={1} component="section" aria-labelledby="job-heading" data-testid="job-progress">
      <Typography variant="h5" component="h2" id="job-heading">
        Comparison job
      </Typography>
      <Stack direction="row" spacing={1} sx={{ alignItems: "center" }}>
        <Chip
          label={stateText[job.state]}
          color={
            job.state === "succeeded" ? "success" : job.state === "failed" ? "error" : "default"
          }
          data-testid="job-state"
          data-job-state={job.state}
        />
        <Typography variant="body2" data-testid="job-attempts">
          Attempt {job.attempts} of {job.maxAttempts}
        </Typography>
      </Stack>

      {!terminal && (
        <>
          <LinearProgress aria-label="Comparison in progress" />
          <Typography variant="body2" role="status">
            {retryWait
              ? `Waiting to retry${job.nextAttemptAt ? ` (next attempt ${formatUtc(job.nextAttemptAt)})` : ""}. `
              : "Rendering the two images. "}
            Checking every {Math.round(pollIntervalMs / 100) / 10} s until it finishes.
          </Typography>
        </>
      )}
      {query.isError && (
        <ErrorState
          error={query.error}
          subject="Refreshing job status"
          onRetry={() => void query.refetch()}
        />
      )}

      {job.state === "failed" && failure && (
        <Alert severity="error" data-testid="job-failure" data-failure-code={job.failure?.code}>
          <AlertTitle>{failure.title}</AlertTitle>
          {failure.message}
          <Typography variant="body2">{failure.advice}</Typography>
        </Alert>
      )}
      <Typography variant="caption">
        Created {formatUtc(job.createdAt)}
        {job.startedAt ? `; started ${formatUtc(job.startedAt)}` : ""}
        {job.finishedAt ? `; finished ${formatUtc(job.finishedAt)}` : ""}.
      </Typography>
    </Stack>
  );
}
