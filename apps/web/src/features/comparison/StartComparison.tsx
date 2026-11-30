import Alert from "@mui/material/Alert";
import Button from "@mui/material/Button";
import Stack from "@mui/material/Stack";
import Typography from "@mui/material/Typography";
import { useMutation } from "@tanstack/react-query";
import { useEffect, useRef } from "react";
import { useNavigate } from "react-router";
import { ErrorState } from "../../components/ErrorState";
import {
  createComparison,
  type ComparisonCreate,
  type JobAccepted,
  type Scene,
  type SiteDetail,
} from "../../generated/api";
import { CreateComparisonResponse } from "../../generated/zod";
import { validated } from "../../lib/api/validate";
import { formatUtc } from "../../lib/format";
import { newIdempotencyKey } from "../../lib/idempotency";
import { describeError } from "../../lib/problem";
import { selectionCleared } from "../../state/comparisonUiSlice";
import { useAppDispatch, useAppSelector } from "../../state/store";

/** Why the current selection cannot be submitted, or null when it can. */
export function selectionProblem(
  before: Scene | undefined,
  after: Scene | undefined,
): string | null {
  if (!before || !after) return "Select one scene as Before and one as After.";
  if (before.id === after.id) return "Before and After must be different scenes.";
  if (Date.parse(before.acquiredAt) >= Date.parse(after.acquiredAt)) {
    return "Before must be acquired earlier than After.";
  }
  return null;
}

export function StartComparison({ site, scenes }: { site: SiteDetail; scenes: Scene[] }) {
  const navigate = useNavigate();
  const dispatch = useAppDispatch();
  const { beforeSceneId, afterSceneId } = useAppSelector((state) => state.comparisonUi);
  const before = scenes.find((scene) => scene.id === beforeSceneId);
  const after = scenes.find((scene) => scene.id === afterSceneId);
  const problem = selectionProblem(before, after);

  // One key per distinct request. Retrying the SAME request re-sends the same key, so a lost
  // response can never create a second comparison; changing a scene starts a new attempt.
  const attempt = useRef<{ fingerprint: string; key: string } | null>(null);

  const mutation = useMutation({
    mutationFn: async (body: ComparisonCreate) => {
      const fingerprint = `${body.siteId}|${body.beforeSceneId}|${body.afterSceneId}`;
      if (attempt.current?.fingerprint !== fingerprint) {
        attempt.current = { fingerprint, key: newIdempotencyKey() };
      }
      return validated<JobAccepted>(
        CreateComparisonResponse,
        await createComparison(body, { headers: { "Idempotency-Key": attempt.current.key } }),
      );
    },
    onSuccess: (accepted) => navigate(`/comparisons/${accepted.comparisonId}`),
  });

  const { reset } = mutation;
  useEffect(() => reset(), [beforeSceneId, afterSceneId, reset]);

  const start = () => {
    if (!before || !after || problem) return;
    mutation.mutate({ siteId: site.id, beforeSceneId: before.id, afterSceneId: after.id });
  };

  const info = mutation.error ? describeError(mutation.error) : null;
  const fieldMessages = info?.category === "validation" ? info.fieldErrors : [];
  const describe = (scene: Scene | undefined, id: string | null) =>
    scene
      ? `${scene.itemId}, acquired ${formatUtc(scene.acquiredAt)}`
      : id
        ? "selected scene is not in the loaded results"
        : "not selected";

  return (
    <Stack
      spacing={2}
      component="section"
      aria-labelledby="compare-heading"
      data-testid="start-comparison"
    >
      <Typography variant="h5" component="h2" id="compare-heading">
        Compare two scenes
      </Typography>
      <Typography data-testid="selected-before">
        Before: {describe(before, beforeSceneId)}
      </Typography>
      <Typography data-testid="selected-after">After: {describe(after, afterSceneId)}</Typography>
      {problem && (beforeSceneId || afterSceneId) && (
        <Typography variant="body2" role="status">
          {problem}
        </Typography>
      )}
      {fieldMessages.length > 0 && (
        <Alert severity="error" data-testid="comparison-field-errors">
          <ul style={{ margin: 0, paddingLeft: 18 }}>
            {fieldMessages.map((issue) => (
              <li key={`${issue.pointer}-${issue.message}`}>
                {issue.message} ({issue.pointer})
              </li>
            ))}
          </ul>
        </Alert>
      )}
      {mutation.isError && fieldMessages.length === 0 && (
        <ErrorState
          error={mutation.error}
          subject="Starting the comparison"
          onRetry={start}
          retryLabel="Retry same request"
        />
      )}
      <Stack direction="row" spacing={2}>
        <Button
          variant="contained"
          onClick={start}
          disabled={problem !== null || mutation.isPending}
        >
          {mutation.isPending ? "Starting…" : "Start comparison"}
        </Button>
        <Button
          onClick={() => dispatch(selectionCleared())}
          disabled={!beforeSceneId && !afterSceneId}
        >
          Clear selection
        </Button>
      </Stack>
      <Typography variant="caption">
        A comparison renders two images in the background. It shows a visual difference only; it
        does not say what caused it.
      </Typography>
    </Stack>
  );
}
