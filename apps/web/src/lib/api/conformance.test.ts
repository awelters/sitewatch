// @vitest-environment node
//
// Schema conformance for the GENERATED Zod schemas (Orval), using tests/contract/schema-cases.json
// shared with the Go and Python tests. Valid payloads must parse to an equal value (explicit nulls
// stay null, omitted optionals stay omitted); invalid payloads must be rejected.
import { readFileSync } from "node:fs";
import { join } from "node:path";
import type { ZodType } from "zod";
import { describe, expect, it } from "vite-plus/test";
import * as schemas from "../../generated/zod";

interface Case {
  id: string;
  targets: { zod?: string };
  valid: boolean;
  payload: unknown;
}

const file = join(process.cwd(), "..", "..", "tests", "contract", "schema-cases.json");

// {"$repeat": ["x", N]} stands for a string of N copies of x (boundary-length strings).
function expand(value: unknown): unknown {
  if (Array.isArray(value)) return value.map(expand);
  if (value && typeof value === "object") {
    const entries = Object.entries(value as Record<string, unknown>);
    if (entries.length === 1 && entries[0][0] === "$repeat") {
      const [text, count] = entries[0][1] as [string, number];
      return text.repeat(count);
    }
    return Object.fromEntries(entries.map(([k, v]) => [k, expand(v)]));
  }
  return value;
}

const cases = (JSON.parse(readFileSync(file, "utf8")) as { cases: Case[] }).cases
  .filter((c) => c.targets.zod)
  .map((c) => ({ ...c, payload: expand(c.payload) }));

function schemaFor(c: Case): ZodType {
  const name = c.targets.zod as string;
  const schema = (schemas as unknown as Record<string, ZodType | undefined>)[name];
  if (!schema || typeof schema.safeParse !== "function")
    throw new Error(`no generated Zod schema named ${name}`);
  return schema;
}

describe("generated Zod schemas conform to the shared cases", () => {
  it("loaded the shared cases", () => {
    expect(cases.length).toBeGreaterThan(10);
  });

  it.each(cases.filter((c) => c.valid))("accepts and preserves: $id", (c) => {
    const result = schemaFor(c).safeParse(c.payload);
    expect(result.success, JSON.stringify(result.error?.issues)).toBe(true);
    expect(result.data).toEqual(c.payload);
  });

  it.each(cases.filter((c) => !c.valid))("rejects: $id", (c) => {
    expect(schemaFor(c).safeParse(c.payload).success).toBe(false);
  });
});
