import Box from "@mui/material/Box";
import Button from "@mui/material/Button";
import CircularProgress from "@mui/material/CircularProgress";
import Stack from "@mui/material/Stack";
import Table from "@mui/material/Table";
import TableBody from "@mui/material/TableBody";
import TableCell from "@mui/material/TableCell";
import TableContainer from "@mui/material/TableContainer";
import TableHead from "@mui/material/TableHead";
import TableRow from "@mui/material/TableRow";
import Typography from "@mui/material/Typography";
import { useInfiniteQuery } from "@tanstack/react-query";
import { Link as RouterLink } from "react-router";
import { ErrorState } from "../../components/ErrorState";
import { siteListOptions } from "../../lib/api/queries";
import { formatArea, formatUtc } from "../../lib/format";

export function SiteListPage() {
  const query = useInfiniteQuery(siteListOptions());
  const sites = query.data?.pages.flatMap((page) => page.items) ?? [];

  return (
    <Stack spacing={3}>
      <Stack direction="row" sx={{ justifyContent: "space-between", alignItems: "center" }}>
        <Typography variant="h4" component="h1">
          Sites
        </Typography>
        <Button component={RouterLink} to="/sites/new" variant="contained">
          Create site
        </Button>
      </Stack>

      {query.isPending && (
        <Box role="status" aria-label="Loading sites" sx={{ display: "flex", gap: 2 }}>
          <CircularProgress size={24} aria-hidden="true" />
          <Typography>Loading sites…</Typography>
        </Box>
      )}

      {query.isError && (
        <ErrorState
          error={query.error}
          subject="Loading sites"
          onRetry={() => void query.refetch()}
        />
      )}

      {query.isSuccess && sites.length === 0 && (
        <Typography data-testid="sites-empty">
          No sites yet. Create one to start searching for imagery.
        </Typography>
      )}

      {sites.length > 0 && (
        <TableContainer tabIndex={0} role="region" aria-label="Sites (scrollable)">
          <Table aria-label="Sites">
            <TableHead>
              <TableRow>
                <TableCell>Name</TableCell>
                <TableCell>Area</TableCell>
                <TableCell>Created</TableCell>
                <TableCell>Description</TableCell>
              </TableRow>
            </TableHead>
            <TableBody>
              {sites.map((site) => (
                <TableRow key={site.id} hover>
                  <TableCell>
                    <RouterLink to={`/sites/${site.id}`}>{site.name}</RouterLink>
                  </TableCell>
                  <TableCell>{formatArea(site.areaSquareMeters)}</TableCell>
                  <TableCell>{formatUtc(site.createdAt)}</TableCell>
                  <TableCell>{site.description ?? "No description"}</TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </TableContainer>
      )}

      {query.isSuccess && query.isFetching && !query.isFetchingNextPage && sites.length > 0 && (
        <Typography variant="caption" role="status">
          Refreshing…
        </Typography>
      )}

      {query.hasNextPage && (
        <Button
          onClick={() => void query.fetchNextPage()}
          disabled={query.isFetchingNextPage}
          sx={{ alignSelf: "flex-start" }}
        >
          {query.isFetchingNextPage ? "Loading…" : "Load more sites"}
        </Button>
      )}
    </Stack>
  );
}
