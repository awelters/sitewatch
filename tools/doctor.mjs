#!/usr/bin/env node
// Reports which pinned development tools are installed. Standard library only; read-only.
// Usage: node tools/doctor.mjs        (exit code 1 if a required tool is missing or mismatched)
import { spawnSync } from "node:child_process";
import { readFileSync } from "node:fs";
import { join, dirname } from "node:path";
import { fileURLToPath } from "node:url";

const root = join(dirname(fileURLToPath(import.meta.url)), "..");
const ledger = JSON.parse(readFileSync(join(root, "tools", "versions.json"), "utf8"));
const env = process.env;

const checks = [
  { name: "node", cmd: "node --version", want: ledger.runtimes.node.version, required: true },
  { name: "npm", cmd: "npm --version", want: ledger.runtimes.npm.version, required: true },
  { name: "go", cmd: "go version", want: ledger.runtimes.go.version, required: true },
  { name: "golangci-lint", cmd: "golangci-lint version", want: ledger.tools["golangci-lint"].version, required: true },
  { name: "python", cmd: "python --version", want: ledger.runtimes.python.series, required: true, prefix: true },
  { name: "uv", cmd: "uv --version", want: ledger.runtimes.uv.version, required: true },
  { name: "goose", cmd: "goose --version", want: ledger.tools.goose.version, required: true },
  { name: "sqlc", cmd: "sqlc version", want: ledger.tools.sqlc.version, required: true },
  { name: "govulncheck", cmd: "govulncheck -version", want: ledger.tools.govulncheck.version, required: true, re: /govulncheck@v(\d+\.\d+\.\d+)/ },
  { name: "oapi-codegen", cmd: "oapi-codegen --version", want: ledger.tools["oapi-codegen"].version, required: true },
  { name: "docker", cmd: "docker --version", want: null, required: true },
  { name: "docker compose", cmd: "docker compose version", want: null, required: true },
];

let failed = false;
for (const c of checks) {
  const r = spawnSync(c.cmd, { shell: true, env, encoding: "utf8", timeout: 20000 });
  const out = `${r.stdout ?? ""}${r.stderr ?? ""}`;
  let status;
  if (r.status !== 0 || !out.trim()) {
    status = c.required ? "MISSING (required)" : "missing (optional)";
    failed ||= c.required;
  } else if (c.want === null) {
    status = `found: ${out.trim().split("\n")[0]}`;
  } else {
    const found = (c.re ? out.match(c.re)?.[1] : out.match(/\d+\.\d+(\.\d+)?/)?.[0]) ?? "?";
    const ok = c.prefix ? found.startsWith(`${c.want}`) : found === c.want || found.startsWith(`${c.want}.`);
    status = ok ? `ok ${found}` : `${c.required ? "MISMATCH" : "differs"}: found ${found}, pinned ${c.want}`;
    failed ||= !ok && c.required;
  }
  console.log(`${c.name.padEnd(16)} ${status}`);
}
process.exit(failed ? 1 : 0);
