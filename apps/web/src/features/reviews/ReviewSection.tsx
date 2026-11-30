import Alert from "@mui/material/Alert";
import Box from "@mui/material/Box";
import Button from "@mui/material/Button";
import Chip from "@mui/material/Chip";
import FormControl from "@mui/material/FormControl";
import FormControlLabel from "@mui/material/FormControlLabel";
import FormHelperText from "@mui/material/FormHelperText";
import FormLabel from "@mui/material/FormLabel";
import Radio from "@mui/material/Radio";
import RadioGroup from "@mui/material/RadioGroup";
import Stack from "@mui/material/Stack";
import TextField from "@mui/material/TextField";
import Typography from "@mui/material/Typography";
import { useInfiniteQuery, useMutation, useQueryClient } from "@tanstack/react-query";
import { useState, type FormEvent } from "react";
import { ErrorState } from "../../components/ErrorState";
import {
  createComparisonReview,
  getGetComparisonQueryKey,
  type Comparison,
  type Review,
  type ReviewCreate,
  type ReviewDecision,
} from "../../generated/api";
import { CreateComparisonReviewResponse } from "../../generated/zod";
import { reviewListOptions, reviewsKey } from "../../lib/api/queries";
import { validated } from "../../lib/api/validate";
import { formatUtc } from "../../lib/format";
import { describeError } from "../../lib/problem";

export const decisionLabels: Record<ReviewDecision, string> = {
  change_observed: "Change observed",
  no_change: "No change",
  uncertain: "Uncertain",
};
const decisions = Object.keys(decisionLabels) as ReviewDecision[];
const MAX_NOTE = 2000;

export function ReviewSection({ comparison }: { comparison: Comparison }) {
  return (
    <Stack spacing={3} component="section" aria-labelledby="review-heading">
      <Typography variant="h5" component="h2" id="review-heading">
        Review
      </Typography>
      <ReviewForm comparisonId={comparison.id} />
      <ReviewHistory comparisonId={comparison.id} reviewCount={comparison.reviewCount} />
    </Stack>
  );
}

function ReviewForm({ comparisonId }: { comparisonId: string }) {
  const queryClient = useQueryClient();
  const [decision, setDecision] = useState<ReviewDecision | "">("");
  const [note, setNote] = useState("");
  const [decisionError, setDecisionError] = useState<string | null>(null);

  const mutation = useMutation({
    mutationFn: async (body: ReviewCreate) =>
      validated<Review>(
        CreateComparisonReviewResponse,
        await createComparisonReview(comparisonId, body),
      ),
    onSuccess: async () => {
      setDecision("");
      setNote("");
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: reviewsKey(comparisonId) }),
        queryClient.invalidateQueries({ queryKey: getGetComparisonQueryKey(comparisonId) }),
      ]);
    },
  });

  const info = mutation.error ? describeError(mutation.error) : null;
  const serverErrors = info?.category === "validation" ? info.fieldErrors : [];
  const noteErrors = [
    ...(note.length > MAX_NOTE ? [`The note may have at most ${MAX_NOTE} characters.`] : []),
    ...serverErrors.filter((e) => e.pointer === "/note").map((e) => e.message),
  ];
  const decisionErrors = [
    ...(decisionError ? [decisionError] : []),
    ...serverErrors.filter((e) => e.pointer === "/decision").map((e) => e.message),
  ];

  const submit = (event: FormEvent) => {
    event.preventDefault();
    if (decision === "") {
      setDecisionError("Choose a decision.");
      return;
    }
    if (note.length > MAX_NOTE) return;
    setDecisionError(null);
    // An empty note is omitted: the contract stores "no note" as null.
    mutation.mutate(note.trim() === "" ? { decision } : { decision, note });
  };

  return (
    <Box component="form" onSubmit={submit} noValidate aria-label="Add a review">
      <Stack spacing={2}>
        <Alert severity="info" icon={false}>
          A review is your own observation of the two images. A visual difference alone does not
          establish what changed or why, and this is not an automated detection.
        </Alert>
        <FormControl component="fieldset" error={decisionErrors.length > 0}>
          <FormLabel component="legend">Decision</FormLabel>
          <RadioGroup
            row
            value={decision}
            onChange={(e) => {
              setDecision(e.target.value as ReviewDecision);
              setDecisionError(null);
              mutation.reset();
            }}
          >
            {decisions.map((value) => (
              <FormControlLabel
                key={value}
                value={value}
                control={<Radio />}
                label={decisionLabels[value]}
              />
            ))}
          </RadioGroup>
          {decisionErrors.length > 0 && (
            <FormHelperText role="alert">{decisionErrors.join(" ")}</FormHelperText>
          )}
        </FormControl>
        <TextField
          label="Note (optional)"
          multiline
          minRows={2}
          value={note}
          onChange={(e) => {
            setNote(e.target.value);
            mutation.reset();
          }}
          error={noteErrors.length > 0}
          helperText={noteErrors.join(" ") || `${note.length} / ${MAX_NOTE}`}
        />
        {mutation.isError && serverErrors.length === 0 && (
          <ErrorState
            error={mutation.error}
            subject="Saving the review"
            onRetry={() =>
              decision !== "" &&
              mutation.mutate(note.trim() === "" ? { decision } : { decision, note })
            }
          />
        )}
        {mutation.isSuccess && (
          <Alert severity="success" role="status">
            Review added. Earlier reviews are kept.
          </Alert>
        )}
        <Typography variant="caption">
          Reviews are append-only: they are never edited or deleted. The recorded reviewer is a
          local demo label, not a verified identity.
        </Typography>
        <Button
          type="submit"
          variant="contained"
          disabled={mutation.isPending}
          sx={{ alignSelf: "flex-start" }}
        >
          {mutation.isPending ? "Saving…" : "Add review"}
        </Button>
      </Stack>
    </Box>
  );
}

function ReviewHistory({
  comparisonId,
  reviewCount,
}: {
  comparisonId: string;
  reviewCount: number;
}) {
  const query = useInfiniteQuery(reviewListOptions(comparisonId));
  const reviews = query.data?.pages.flatMap((page) => page.items) ?? [];

  return (
    <Box component="section" aria-labelledby="history-heading">
      <Typography variant="h6" component="h3" id="history-heading">
        Review history
      </Typography>
      {query.isPending && (
        <Typography role="status" variant="body2">
          Loading reviews…
        </Typography>
      )}
      {query.isError && (
        <ErrorState
          error={query.error}
          subject="Review history"
          onRetry={() => void query.refetch()}
        />
      )}
      {query.isSuccess && reviews.length === 0 && (
        <Typography data-testid="reviews-empty">No reviews yet.</Typography>
      )}
      {reviews.length > 0 && (
        <>
          <Typography variant="body2" role="status" data-testid="review-count">
            Showing {reviews.length} of {Math.max(reviewCount, reviews.length)} reviews, newest
            first.
          </Typography>
          <ol data-testid="review-list" style={{ paddingLeft: 20 }}>
            {reviews.map((review) => (
              <li key={review.id} data-testid="review-item">
                <Stack direction="row" spacing={1} sx={{ alignItems: "center" }}>
                  <Chip size="small" label={decisionLabels[review.decision]} />
                  <time dateTime={review.createdAt}>{formatUtc(review.createdAt)}</time>
                </Stack>
                <Typography variant="body2">{review.note ?? "No note"}</Typography>
                <Typography variant="caption">
                  Reviewer: {review.actorLabel} (a local demo label, not a verified identity)
                </Typography>
              </li>
            ))}
          </ol>
        </>
      )}
      {query.hasNextPage && (
        <Button onClick={() => void query.fetchNextPage()} disabled={query.isFetchingNextPage}>
          {query.isFetchingNextPage ? "Loading…" : "Load older reviews"}
        </Button>
      )}
    </Box>
  );
}
