import type { ZodType } from "zod";
import { ApiError } from "./fetcher";

/**
 * Runtime validation at selected boundaries. Orval's Zod output only generates schemas; nothing
 * validates a response or a form unless it is parsed explicitly with one of these helpers.
 *
 *   const site = parseResponse(GetSiteResponse, await getSite(id));   // server -> app
 *   const check = validateInput(CreateSiteBody, formValues);          // form/import -> app
 *
 * Geographic rules JSON Schema cannot express (coordinate ranges, ring closure, validity,
 * antimeridian, area limits) are checked server-side and by handwritten domain code, not here.
 */

export interface FieldIssue {
  /** JSON Pointer into the validated value, like the `errors[].pointer` of a Problem response. */
  pointer: string;
  message: string;
}

function pointer(path: ReadonlyArray<PropertyKey>): string {
  return path.length === 0
    ? ""
    : "/" + path.map((p) => String(p).replace(/~/g, "~0").replace(/\//g, "~1")).join("/");
}

function issues(error: {
  issues: ReadonlyArray<{ path: ReadonlyArray<PropertyKey>; message: string }>;
}): FieldIssue[] {
  return error.issues.map((i) => ({ pointer: pointer(i.path), message: i.message }));
}

/** Validates the `data` of a generated call's response; a mismatch rejects with `invalid_response`. */
export function parseResponse<T>(schema: ZodType<T>, response: { data: unknown }): T {
  const result = schema.safeParse(response.data);
  if (result.success) return result.data;
  const first = issues(result.error)[0];
  throw new ApiError({
    kind: "invalid_response",
    status: null,
    problem: null,
    message: `The server response did not match the API contract${first ? ` at ${first.pointer || "/"}: ${first.message}` : ""}.`,
    cause: result.error,
  });
}

/**
 * Validates a response against its generated Zod schema but hands back the original payload typed
 * as the generated transport interface (Zod's output type differs slightly, e.g. stripped keys).
 */
export function validated<T>(schema: ZodType, response: { data: unknown }): T {
  parseResponse(schema, response);
  return response.data as T;
}

export type ValidationResult<T> = { ok: true; data: T } | { ok: false; errors: FieldIssue[] };

/** Validates user or imported input before it is sent; returns field-level issues for display. */
export function validateInput<T>(schema: ZodType<T>, input: unknown): ValidationResult<T> {
  const result = schema.safeParse(input);
  return result.success
    ? { ok: true, data: result.data }
    : { ok: false, errors: issues(result.error) };
}
