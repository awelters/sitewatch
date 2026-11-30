#!/usr/bin/env node
// Regenerates every derived artifact from the authoritative contracts, deterministically.
//
//   node tools/codegen/generate.mjs           lint + bundle the contract, run every generator
//   node tools/codegen/generate.mjs --check   same, then FAIL if any generated file changed
//                                             (run it on a clean checkout: regeneration must be a no-op)
//
// Authoritative inputs:  contracts/api/**  (OpenAPI 3.1)   contracts/db/**  (Goose SQL + named queries)
// Derived outputs (never hand-edit):
//   contracts/api/dist/                           bundled contract (Redocly)
//   apps/web/src/generated/                       Orval: Fetch client, TanStack Query hooks, MSW, Zod
//   services/api-go/internal/httpapi/apigen/      oapi-codegen: models + Chi strict server
//   services/api-go/internal/db/dbgen/            sqlc (pgx/v5)
//   services/api-python/src/sitewatch/generated/  datamodel-code-generator models + sqlc-gen-better-python
//
// Tool versions are checked against tools/versions.json first: an unpinned tool produces different
// output, which would make "no diff" meaningless.
import { spawnSync } from "node:child_process";
import { createHash } from "node:crypto";
import { existsSync, readFileSync, readdirSync, statSync, writeFileSync } from "node:fs";
import { dirname, join, relative } from "node:path";
import { fileURLToPath } from "node:url";

const root = join(dirname(fileURLToPath(import.meta.url)), "..", "..");
const ledger = JSON.parse(readFileSync(join(root, "tools", "versions.json"), "utf8"));
const check = process.argv.includes("--check");

const OUTPUTS = [
  "contracts/api/dist",
  "apps/web/src/generated",
  "services/api-go/internal/httpapi/apigen",
  "services/api-go/internal/db/dbgen",
  "services/api-python/src/sitewatch/generated",
];

function fail(message) {
  console.error(`\ncodegen: ${message}`);
  process.exit(1);
}

function run(label, command, args, options = {}) {
  console.log(`\n== ${label}\n$ ${command} ${args.join(" ")}`);
  const result = spawnSync(command, args, { cwd: root, stdio: "inherit", ...options });
  if (result.error) fail(`${label}: ${result.error.message}`);
  if (result.status !== 0) fail(`${label} failed with exit code ${result.status}`);
}

function capture(command, args) {
  const result = spawnSync(command, args, { cwd: root, encoding: "utf8" });
  if (result.error || result.status !== 0) return null;
  return `${result.stdout}${result.stderr}`.trim();
}

function pythonExe() {
  const candidates = [
    process.env.SITEWATCH_PYTHON,
    join(root, "services", "api-python", ".venv", "Scripts", "python.exe"),
    join(root, "services", "api-python", ".venv", "bin", "python"),
  ].filter(Boolean);
  return candidates.find((p) => existsSync(p)) ?? "python";
}

function nodeBin(pkg, bin) {
  const dir = join(root, "tools", "codegen", "node_modules", pkg);
  if (!existsSync(dir)) fail(`${pkg} is not installed: run "npm ci" in tools/codegen`);
  const manifest = JSON.parse(readFileSync(join(dir, "package.json"), "utf8"));
  const rel = typeof manifest.bin === "string" ? manifest.bin : manifest.bin[bin];
  return join(dir, rel);
}

function verifyTools(python) {
  const want = ledger.tools;
  const checks = [
    ["sqlc", capture("sqlc", ["version"]), `v${want.sqlc.version}`],
    ["oapi-codegen", capture("oapi-codegen", ["--version"]), want["oapi-codegen"].version],
    ["datamodel-code-generator", capture(python, ["-m", "datamodel_code_generator", "--version"]), want["datamodel-code-generator"].version],
    ["goose", capture("goose", ["--version"]), want.goose.version],
  ];
  for (const [name, output, expected] of checks) {
    if (!output) fail(`${name} was not found. Install the pinned version (${expected}); see docs/development.md.`);
    if (!output.includes(expected)) fail(`${name} version mismatch: pinned ${expected}, found "${output.split("\n")[0]}"`);
  }
  for (const [pkg, key] of [["@redocly/cli", "redocly-cli"], ["orval", "orval"]]) {
    const installed = JSON.parse(readFileSync(join(root, "tools", "codegen", "node_modules", pkg, "package.json"), "utf8")).version;
    if (installed !== want[key].version) fail(`${pkg} version mismatch: pinned ${want[key].version}, installed ${installed}`);
  }
}

function snapshot() {
  const files = new Map();
  const walk = (dir) => {
    if (!existsSync(dir)) return;
    for (const name of readdirSync(dir)) {
      if (name === "__pycache__") continue; // interpreter bytecode, gitignored, not generator output
      const full = join(dir, name);
      if (statSync(full).isDirectory()) walk(full);
      else files.set(relative(root, full).replaceAll("\\", "/"), createHash("sha256").update(readFileSync(full)).digest("hex"));
    }
  };
  for (const out of OUTPUTS) walk(join(root, out));
  return files;
}

function diff(before, after) {
  const changes = [];
  for (const [file, hash] of after) {
    if (!before.has(file)) changes.push(`added    ${file}`);
    else if (before.get(file) !== hash) changes.push(`modified ${file}`);
  }
  for (const file of before.keys()) if (!after.has(file)) changes.push(`removed  ${file}`);
  return changes.sort();
}

const python = pythonExe();
verifyTools(python);
const before = snapshot();

// 1. Contract: lint (must be clean), then bundle to the single document every generator consumes.
const redocly = nodeBin("@redocly/cli", "redocly");
run("redocly lint", process.execPath, [redocly, "lint", "contracts/api/openapi.yaml", "--config", "contracts/api/redocly.yaml", "--max-problems", "0"]);
run("redocly bundle", process.execPath, [redocly, "bundle", "contracts/api/openapi.yaml", "--config", "contracts/api/redocly.yaml", "-o", "contracts/api/dist/openapi.yaml"]);

// 2. Go transport models and strict Chi server.
run("oapi-codegen", "oapi-codegen", ["--config", "tools/codegen/oapi-codegen.yaml", "contracts/api/dist/openapi.yaml"]);

// 3. Python Pydantic v2 transport models. (datamodel-code-generator's experimental FastAPI server
//    generation was spiked and NOT adopted; routes are thin handwritten FastAPI adapters. See
//    docs/notes.md.)
run("datamodel-code-generator", python, [
  "-m", "datamodel_code_generator",
  "--input", "contracts/api/dist/openapi.yaml",
  "--input-file-type", "openapi",
  "--output", "services/api-python/src/sitewatch/generated/api_models.py",
  "--output-model-type", "pydantic_v2.BaseModel",
  "--target-python-version", "3.13",
  "--use-annotated", "--use-standard-collections", "--use-union-operator",
  "--disable-timestamp", "--field-constraints",
  "--use-schema-description", "--use-field-description",
  "--enum-field-as-literal", "one", "--collapse-root-models", "--reuse-model",
  // Strict primitives: a JSON string "20" is NOT accepted for an integer field, which is the
  // contract (and what the Zod and Go generated types do); lax coercion would let the Python
  // backend accept requests the Go backend rejects.
  "--strict-types", "str", "int", "float", "bool",
  "--formatters", "ruff-format",
]);
// The formatter writes the platform's line endings (CRLF on Windows). Generated output is always LF,
// matching `eol=lf` in .gitattributes, so a fresh checkout and a regeneration are byte-identical.
const modelsFile = join(root, "services", "api-python", "src", "sitewatch", "generated", "api_models.py");
writeFileSync(modelsFile, readFileSync(modelsFile, "utf8").replaceAll("\r\n", "\n"));
writeFileSync(
  join(root, "services", "api-python", "src", "sitewatch", "generated", "__init__.py"),
  '# Code generated by tools/codegen. DO NOT EDIT.\n"""Generated API transport models and database access. Do not hand-edit."""\n',
);

// 4. Database access for both languages from the SAME migrations and named queries.
run("sqlc generate (Go pgx/v5 + Python asyncpg)", "sqlc", ["generate"], { cwd: join(root, "contracts", "db") });

// 5. Web client: Fetch + TanStack Query + MSW + Zod (single generator).
run("orval", process.execPath, [nodeBin("orval", "orval"), "--config", "tools/codegen/orval.config.mjs"]);

const changes = diff(before, snapshot());
if (check) {
  if (changes.length > 0) {
    console.error("\ncodegen --check FAILED: regeneration changed generated files:");
    for (const c of changes) console.error(`  ${c}`);
    console.error("Commit the regenerated output, or fix the nondeterminism, then re-run.");
    process.exit(1);
  }
  console.log("\ncodegen --check passed: regeneration produced no changes.");
} else {
  console.log(changes.length ? `\ncodegen: ${changes.length} generated file(s) updated:\n  ${changes.join("\n  ")}` : "\ncodegen: all generated files were already up to date.");
}
