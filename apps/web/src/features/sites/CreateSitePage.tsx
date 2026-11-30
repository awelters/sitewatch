import Alert from "@mui/material/Alert";
import Box from "@mui/material/Box";
import Button from "@mui/material/Button";
import FormControl from "@mui/material/FormControl";
import FormControlLabel from "@mui/material/FormControlLabel";
import FormHelperText from "@mui/material/FormHelperText";
import FormLabel from "@mui/material/FormLabel";
import MenuItem from "@mui/material/MenuItem";
import Radio from "@mui/material/Radio";
import RadioGroup from "@mui/material/RadioGroup";
import Stack from "@mui/material/Stack";
import TextField from "@mui/material/TextField";
import Typography from "@mui/material/Typography";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useId, useState, type FormEvent } from "react";
import { useNavigate } from "react-router";
import { useConfig } from "../../app/config";
import { ErrorState } from "../../components/ErrorState";
import { createSite, type Site, type SiteCreate } from "../../generated/api";
import { CreateSiteResponse } from "../../generated/zod";
import { validated, type FieldIssue } from "../../lib/api/validate";
import { describeError } from "../../lib/problem";
import { countPositions, multiPolygonCoordinates } from "../../lib/geo/geometry";
import { GeoMap } from "../map/GeoMap";
import {
  BBOX_FIELDS,
  DEMO_OUTCOMES,
  buildSiteRequest,
  emptySiteForm,
  exampleSiteForm,
  groupIssues,
  type GeometryMode,
  type SiteFormValues,
} from "./siteForm";

export function CreateSitePage() {
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const { dataMode } = useConfig();
  const geometryHelpId = useId();
  const [values, setValues] = useState<SiteFormValues>(emptySiteForm);
  const [attempted, setAttempted] = useState(false);

  const mutation = useMutation({
    mutationFn: async (body: SiteCreate) =>
      validated<Site>(CreateSiteResponse, await createSite(body)),
    onSuccess: async (site) => {
      await queryClient.invalidateQueries({ queryKey: ["sites"] });
      await navigate(`/sites/${site.id}`);
    },
  });

  const built = buildSiteRequest(values);
  const clientIssues: FieldIssue[] = attempted && !built.ok ? built.errors : [];
  const serverError = mutation.error;
  const serverInfo = serverError ? describeError(serverError) : null;
  const serverIssues = serverInfo?.category === "validation" ? serverInfo.fieldErrors : [];
  const grouped = groupIssues([...clientIssues, ...serverIssues]);

  const update = (patch: Partial<SiteFormValues>) => {
    mutation.reset();
    setValues((current) => ({ ...current, ...patch }));
  };

  const submit = (event: FormEvent) => {
    event.preventDefault();
    setAttempted(true);
    if (built.ok) mutation.mutate(built.data);
  };

  const showGenericError =
    serverError && !(serverInfo?.category === "validation" && serverIssues.length > 0);

  return (
    <Box component="form" onSubmit={submit} noValidate aria-labelledby="create-site-heading">
      <Stack spacing={3} sx={{ maxWidth: 720 }}>
        <Typography variant="h4" component="h1" id="create-site-heading">
          Create site
        </Typography>
        <Typography variant="body2">
          A site is an area of interest. Enter a bounding box or paste a GeoJSON Polygon or
          MultiPolygon (longitude, latitude; WGS84). Drawing is not needed.
        </Typography>

        <TextField
          label="Name"
          required
          value={values.name}
          onChange={(e) => update({ name: e.target.value })}
          error={grouped.name.length > 0}
          helperText={grouped.name.join(" ") || "Up to 120 characters."}
          slotProps={{ htmlInput: { "data-testid": "site-name" } }}
        />
        {dataMode === "synthetic_demo" && (
          <TextField
            select
            label="Demo outcome (fake data only)"
            value=""
            onChange={(e) => update({ name: e.target.value })}
            helperText="Fills the name with a trigger the fake provider understands. It has no effect on real data."
            slotProps={{ htmlInput: { "data-testid": "demo-outcome" } }}
          >
            {DEMO_OUTCOMES.map(([name, label]) => (
              <MenuItem key={name} value={name}>
                {label}
              </MenuItem>
            ))}
          </TextField>
        )}
        <TextField
          label="Description"
          multiline
          minRows={2}
          value={values.description}
          onChange={(e) => update({ description: e.target.value })}
          error={grouped.description.length > 0}
          helperText={grouped.description.join(" ") || "Optional, up to 1000 characters."}
        />

        <FormControl component="fieldset" error={grouped.geometry.length > 0}>
          <FormLabel component="legend">Area</FormLabel>
          <RadioGroup
            row
            value={values.mode}
            onChange={(e) => update({ mode: e.target.value as GeometryMode })}
          >
            <FormControlLabel value="bbox" control={<Radio />} label="Bounding box" />
            <FormControlLabel value="geojson" control={<Radio />} label="Paste GeoJSON" />
          </RadioGroup>

          {values.mode === "bbox" ? (
            <Stack direction="row" spacing={2} useFlexGap sx={{ flexWrap: "wrap", mt: 1 }}>
              {BBOX_FIELDS.map((field) => (
                <TextField
                  key={field}
                  label={field[0].toUpperCase() + field.slice(1)}
                  size="small"
                  value={values.bbox[field]}
                  onChange={(e) => update({ bbox: { ...values.bbox, [field]: e.target.value } })}
                  error={grouped.bbox[field] !== undefined}
                  helperText={
                    grouped.bbox[field] ??
                    (field === "west" || field === "east" ? "Longitude" : "Latitude")
                  }
                  slotProps={{ htmlInput: { inputMode: "decimal" } }}
                />
              ))}
            </Stack>
          ) : (
            <TextField
              label="GeoJSON geometry"
              multiline
              minRows={5}
              fullWidth
              sx={{ mt: 1 }}
              value={values.geojson}
              onChange={(e) => update({ geojson: e.target.value })}
              error={grouped.geometry.length > 0}
              slotProps={{
                htmlInput: { "aria-describedby": geometryHelpId, spellCheck: false },
              }}
            />
          )}
          <FormHelperText id={geometryHelpId} component="div" data-testid="geometry-errors">
            {grouped.geometry.length > 0 ? (
              <ul style={{ margin: 0, paddingLeft: 18 }} role="alert">
                {grouped.geometry.map((message) => (
                  <li key={message}>{message}</li>
                ))}
              </ul>
            ) : (
              "Closed rings, longitude -180..180, latitude -90..90, at most 5,000 positions."
            )}
          </FormHelperText>
        </FormControl>

        {grouped.other.length > 0 && (
          <Alert severity="error">
            <ul style={{ margin: 0, paddingLeft: 18 }}>
              {grouped.other.map((message) => (
                <li key={message}>{message}</li>
              ))}
            </ul>
          </Alert>
        )}

        {built.ok && (
          <Box>
            <Typography variant="subtitle2" component="h2">
              Preview ({countPositions(built.data.geometry)} positions)
            </Typography>
            <GeoMap
              label="Preview of the entered area"
              layers={[
                {
                  id: "preview",
                  label: values.name.trim() || "New site",
                  kind: "site",
                  polygons: multiPolygonCoordinates(built.data.geometry),
                },
              ]}
            />
          </Box>
        )}

        {attempted && !built.ok && (
          <Alert severity="warning" role="alert">
            Fix the highlighted fields before saving.
          </Alert>
        )}
        {showGenericError && (
          <ErrorState
            error={serverError}
            subject="Saving the site"
            onRetry={() => built.ok && mutation.mutate(built.data)}
          />
        )}

        <Stack direction="row" spacing={2}>
          <Button type="submit" variant="contained" disabled={mutation.isPending}>
            {mutation.isPending ? "Saving…" : "Save site"}
          </Button>
          <Button type="button" onClick={() => update({ ...exampleSiteForm })}>
            Fill in example
          </Button>
        </Stack>
      </Stack>
    </Box>
  );
}
