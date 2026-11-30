"""Run the Go service's tests against a throwaway PostGIS.

    services\\api-python\\.venv\\Scripts\\python.exe services\\api-go\\scripts\\run_db_tests.py [go test args]
    ... run_db_tests.py --race [go test args]

Starts the PostGIS image pinned in tools/versions.json under a random container name, sets
SITEWATCH_TEST_DATABASE_URL (the admin URL the tests create their own databases on), runs
`go test` in services/api-go (default arguments: `-count=1 ./...`; extra arguments are passed on)
and removes the container again. Without this variable the database-backed tests skip with an
explicit message.

--race runs the same tests with the race detector inside the pinned golang image (linux/amd64, with
gcc added), because the race detector needs cgo and a C compiler, which a plain Windows host lacks.
The repository is mounted read-only (GOWORK=off) and the container shares the database container's
network namespace, so nothing in the checkout can change.
"""

from __future__ import annotations

import json
import os
import subprocess
import sys

from _postgis import ROOT, SERVICE_DIR, PASSWORD, USER, PostGIS


def run_race(server: PostGIS, extra: list[str]) -> int:
    versions = json.loads((ROOT / "tools" / "versions.json").read_text(encoding="utf-8"))
    image = versions["images"]["golang"]["ref"]
    url = f"postgres://{USER}:{PASSWORD}@127.0.0.1:5432/postgres?sslmode=disable"
    script = "apk add --no-cache gcc musl-dev >/dev/null 2>&1 && go test -race " + " ".join(extra)
    command = [
        "docker", "run", "--rm", "--name", server.name + "-race", "--network", f"container:{server.name}",
        "-v", f"{ROOT}:/src:ro", "-w", "/src/services/api-go",
        "-e", "GOWORK=off", "-e", "CGO_ENABLED=1", "-e", f"SITEWATCH_TEST_DATABASE_URL={url}",
        image, "sh", "-c", script,
    ]  # fmt: skip
    return subprocess.run(command, check=False).returncode  # noqa: S603


def main() -> int:
    args = sys.argv[1:]
    race = "--race" in args
    extra = [a for a in args if a != "--race"] or ["-count=1", "./..."]
    with PostGIS() as server:
        if race:
            return run_race(server, extra)
        env = {**os.environ, "SITEWATCH_TEST_DATABASE_URL": server.url()}
        return subprocess.run(["go", "test", *extra], cwd=SERVICE_DIR, env=env, check=False).returncode  # noqa: S603


if __name__ == "__main__":
    raise SystemExit(main())
