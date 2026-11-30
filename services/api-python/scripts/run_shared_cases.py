"""Boot the Python stack against a throwaway PostGIS and run the shared black-box API cases.

    .venv\Scripts\python.exe scripts\run_shared_cases.py [--scenario ID ...] [--keep]

What it does (all local, fake provider mode, no credentials):

1. starts a PostGIS container from the image pinned in tools/versions.json (random name, removed
   afterwards) -- or uses --admin-url, an existing server's admin URL;
2. creates a fresh database and applies the migrations with the `goose` binary (version 3);
3. starts `python -m sitewatch api` and `python -m sitewatch worker` as subprocesses;
4. runs tests/api/http_runner.py and then `pytest -c tests/api/pytest.ini tests/api` against it;
5. stops the processes and the container.

The exit code is non-zero when any shared scenario fails. This script lives here, not under
tests/api, because it is Python-backend specific; the cases themselves are shared with Go.
"""

import argparse
import asyncio
import json
import os
import secrets
import shutil
import signal
import socket
import subprocess
import sys
import time
import urllib.error
import urllib.request
from pathlib import Path
from urllib.parse import urlsplit, urlunsplit

SERVICE_DIR = Path(__file__).resolve().parents[1]
ROOT = SERVICE_DIR.parents[1]
MIGRATIONS = ROOT / "contracts" / "db" / "migrations"
os.environ.setdefault("TESTCONTAINERS_RYUK_DISABLED", "true")


def free_port() -> int:
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return int(sock.getsockname()[1])


def with_database(url: str, name: str) -> str:
    parts = urlsplit(url)
    return urlunsplit((parts.scheme, parts.netloc, f"/{name}", parts.query, parts.fragment))


async def sql(url: str, statement: str) -> None:
    import asyncpg

    conn = await asyncpg.connect(url)
    try:
        await conn.execute(statement)
    finally:
        await conn.close()


async def wait_for_database(url: str) -> None:
    for _ in range(90):
        try:
            await sql(url, "SELECT 1")
            return
        except (OSError, Exception):  # noqa: BLE001 (connection refused while the server boots)
            await asyncio.sleep(1)
    raise SystemExit("PostGIS did not become connectable")


def migrate(url: str) -> None:
    goose = shutil.which("goose")
    if not goose:
        raise SystemExit("the goose binary (v3.30.1) must be on PATH")
    subprocess.run([goose, "-dir", str(MIGRATIONS), "postgres", url, "up"], check=True)
    out = subprocess.run(
        [goose, "-dir", str(MIGRATIONS), "postgres", url, "version"],
        check=True,
        capture_output=True,
        text=True,
    )
    print((out.stdout + out.stderr).strip())


def wait_ready(base_url: str, procs: list[subprocess.Popen[bytes]]) -> None:
    deadline = time.monotonic() + 60
    while time.monotonic() < deadline:
        if any(p.poll() is not None for p in procs):
            raise SystemExit("a backend process exited during startup")
        try:
            with urllib.request.urlopen(f"{base_url}/health/ready", timeout=2) as response:  # noqa: S310
                if json.loads(response.read())["status"] == "ready":
                    return
        except (urllib.error.URLError, OSError, ValueError):
            pass
        time.sleep(0.5)
    raise SystemExit("the API did not become ready")


def stop(proc: subprocess.Popen[bytes]) -> None:
    if proc.poll() is not None:
        return
    try:
        proc.send_signal(signal.CTRL_BREAK_EVENT if os.name == "nt" else signal.SIGTERM)
        proc.wait(timeout=15)
    except (subprocess.TimeoutExpired, OSError, ValueError):
        proc.kill()
        proc.wait(timeout=10)


def run_cases(base_url: str, scenarios: list[str]) -> int:
    py = sys.executable
    runner = [py, str(ROOT / "tests" / "api" / "http_runner.py"), "--base-url", base_url]
    for scenario in scenarios:
        runner += ["--scenario", scenario]
    print("\n== tests/api/http_runner.py", flush=True)
    first = subprocess.run(runner, cwd=ROOT).returncode
    print("\n== pytest -c tests/api/pytest.ini tests/api", flush=True)
    pytest_args = [
        py,
        "-m",
        "pytest",
        "-c",
        "tests/api/pytest.ini",
        "tests/api",
        "-q",
        "-p",
        "no:cacheprovider",
    ]
    second = subprocess.run(
        pytest_args, cwd=ROOT, env={**os.environ, "SITEWATCH_API_URL": base_url}
    ).returncode
    return first or second


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--admin-url", help="admin URL of an existing PostgreSQL/PostGIS server")
    parser.add_argument("--scenario", action="append", default=[], help="run only this scenario")
    parser.add_argument(
        "--keep", action="store_true", help="leave the stack running (Ctrl+C ends it)"
    )
    args = parser.parse_args()

    container = None
    admin_url = args.admin_url
    if not admin_url:
        from testcontainers.community.postgres import PostgresContainer

        versions = json.loads((ROOT / "tools" / "versions.json").read_text(encoding="utf-8"))
        container = PostgresContainer(
            versions["images"]["postgis"]["ref"],
            username="sitewatch",
            password="sitewatch-test",
            dbname="postgres",
            driver=None,
        )
        container.start()
        admin_url = container.get_connection_url()
    procs: list[subprocess.Popen[bytes]] = []
    data_dir = SERVICE_DIR / "runtime-data" / f"shared-cases-{secrets.token_hex(3)}"
    try:
        asyncio.run(wait_for_database(admin_url))
        database = "sw_shared_" + secrets.token_hex(4)
        asyncio.run(sql(admin_url, f"CREATE DATABASE {database}"))
        database_url = with_database(admin_url, database)
        migrate(database_url)

        port = free_port()
        env = {
            **os.environ,
            "SITEWATCH_PLANET_MODE": "fake",
            "SITEWATCH_DATABASE_URL": database_url,
            "SITEWATCH_ARTIFACT_DIR": str(data_dir),
            "SITEWATCH_API_HOST": "127.0.0.1",
            "SITEWATCH_API_PORT": str(port),
            "SITEWATCH_WORKER_POLL_INTERVAL_SECONDS": "0.25",
        }
        flags = subprocess.CREATE_NEW_PROCESS_GROUP if os.name == "nt" else 0
        for command in ("api", "worker"):
            procs.append(
                subprocess.Popen(  # noqa: S603
                    [sys.executable, "-m", "sitewatch", command],
                    cwd=SERVICE_DIR,
                    env=env,
                    creationflags=flags,
                )
            )
        base_url = f"http://127.0.0.1:{port}"
        wait_ready(base_url, procs)
        print(f"stack is up at {base_url} (fake mode, database {database})", flush=True)
        if args.keep:
            print("press Ctrl+C to stop", flush=True)
            while True:
                time.sleep(3600)
        return run_cases(base_url, args.scenario)
    except KeyboardInterrupt:
        return 0
    finally:
        for proc in procs:
            stop(proc)
        shutil.rmtree(data_dir, ignore_errors=True)
        if container is not None:
            container.stop()


if __name__ == "__main__":
    raise SystemExit(main())
