#!/usr/bin/env python3
"""Fails if a tracked (or untracked, not ignored) text file looks like it holds a credential.

Pattern-based and deliberately conservative: it finds obvious shapes (private keys, bearer tokens,
Planet-style API keys, credential-bearing URLs, secret assignments with literal values), not every
possible secret. It reads no environment variables and no files outside the repository.
Standard library only.

    python scripts/scan_secrets.py [extra paths to scan, such as playwright-report or logs]
"""

from __future__ import annotations

import re
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
MAX_BYTES = 2 * 1024 * 1024

PATTERNS: dict[str, re.Pattern[str]] = {
    "private key": re.compile(r"-----BEGIN (?:RSA |EC |OPENSSH |DSA )?PRIVATE KEY-----"),
    "bearer token": re.compile(r"(?i)\bBearer\s+[A-Za-z0-9._~+/-]{24,}=*"),
    "planet api key": re.compile(r"\bPLAK[0-9a-fA-F]{24,}\b"),
    "credential in URL": re.compile(
        r"(?i)\b[a-z][a-z0-9+.-]*://[^/\s:@'\"]+:(?!//)[^/\s@'\"]{6,}@(?!db\b|127\.0\.0\.1|localhost)"
    ),
    "token query parameter": re.compile(r"(?i)[?&](?:api_key|access_token|token|signature|sig)=[A-Za-z0-9._~%-]{16,}"),
    "secret assignment": re.compile(
        r"""(?i)\b(?:client_secret|api[_-]?key|access[_-]?token|auth[_-]?token)\b["']?\s*[:=]\s*["'][A-Za-z0-9._~+/-]{16,}["']"""
    ),
}

# Documented development-only values and the dummy secret a Go test uses to prove secrets are never
# logged. Loopback database URLs (throwaway test containers) are excluded in the URL pattern.
ALLOWED_SUBSTRINGS = (
    "sitewatch-dev-only",
    "postgresql://user:pass",
    "example.invalid",
    "<redacted>",
    "super-secret-value",
)


def candidate_files(extra: list[str]) -> list[Path]:
    listed = subprocess.run(
        ["git", "-C", str(ROOT), "ls-files", "--cached", "--others", "--exclude-standard", "-z"],
        capture_output=True,
        check=True,
    ).stdout.decode("utf-8", "replace")
    files = [ROOT / name for name in listed.split("\0") if name]
    for item in extra:
        base = Path(item)
        files.extend(p for p in ([base] if base.is_file() else base.rglob("*")) if p.is_file())
    return files


def scan(path: Path) -> list[str]:
    try:
        if path.stat().st_size > MAX_BYTES:
            return []
        data = path.read_bytes()
    except OSError:
        return []
    if b"\0" in data[:4096]:
        return []
    text = data.decode("utf-8", "replace")
    found: list[str] = []
    for label, pattern in PATTERNS.items():
        for match in pattern.finditer(text):
            if any(allowed in match.group(0) for allowed in ALLOWED_SUBSTRINGS):
                continue
            line = text.count("\n", 0, match.start()) + 1
            found.append(f"{path}:{line}: {label}")
    return found


def main(argv: list[str]) -> int:
    this = Path(__file__).resolve()
    findings: list[str] = []
    files = [p for p in candidate_files(argv) if p.resolve() != this]
    for path in files:
        findings.extend(scan(path))
    for finding in findings:
        print(finding, file=sys.stderr)
    print(f"scanned {len(files)} files; {len(findings)} finding(s)")
    return 1 if findings else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
