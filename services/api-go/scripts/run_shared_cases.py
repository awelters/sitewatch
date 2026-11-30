"""Boot the Go stack against a throwaway PostGIS and run the shared black-box API cases.

    services\\api-python\\.venv\\Scripts\\python.exe services\\api-go\\scripts\\run_shared_cases.py \\
        [--scenario ID ...] [--keep] [--database-url URL]

What it does (all local, fake provider mode, no credentials):

1. starts a PostGIS container from the image pinned in tools/versions.json (random name, always
   removed afterwards) -- or uses --database-url, an existing database migrated to version 3;
2. creates a fresh database and applies the migrations with the `goose` binary (version 3);
3. builds `cmd/api` and `cmd/worker` and starts them as two separate processes;
4. runs tests/api/http_runner.py and then `pytest -c tests/api/pytest.ini tests/api` against them;
5. stops both with Ctrl+Break (SIGTERM on POSIX) and checks that they exited cleanly.

The exit code is non-zero when any shared scenario fails or a process did not stop cleanly. The
script lives here, not under tests/api, because it is Go-backend specific; the cases themselves are
shared with the Python backend.
"""

from __future__ import annotations

import argparse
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

from _postgis import ROOT, SERVICE_DIR, PostGIS


def free_port() -> int:
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return int(sock.getsockname()[1])


def build(out_dir: Path) -> dict[str, Path]:
    suffix = ".exe" if os.name == "nt" else ""
    binaries = {}
    for command in ("api", "worker"):
        target = out_dir / f"{command}{suffix}"
        subprocess.run(  # noqa: S603
            ["go", "build", "-o", str(target), f"./cmd/{command}"], cwd=SERVICE_DIR, check=True
        )
        binaries[command] = target
    return binaries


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


def stop(proc: subprocess.Popen[bytes]) -> int | None:
    """Asks the process to stop like an operator would; returns its exit code."""
    if proc.poll() is None:
        try:
            proc.send_signal(signal.CTRL_BREAK_EVENT if os.name == "nt" else signal.SIGTERM)
            proc.wait(timeout=30)
        except (subprocess.TimeoutExpired, OSError, ValueError):
            proc.kill()
            proc.wait(timeout=10)
            return None
    return proc.returncode


def run_cases(base_url: str, scenarios: list[str]) -> int:
    py = sys.executable
    runner = [py, str(ROOT / "tests" / "api" / "http_runner.py"), "--base-url", base_url]
    for scenario in scenarios:
        runner += ["--scenario", scenario]
    print("\n== tests/api/http_runner.py", flush=True)
    first = subprocess.run(runner, cwd=ROOT, check=False).returncode  # noqa: S603
    print("\n== pytest -c tests/api/pytest.ini tests/api", flush=True)
    pytest_args = [
        py, "-m", "pytest", "-c", "tests/api/pytest.ini", "tests/api", "-q", "-p", "no:cacheprovider",
    ]  # fmt: skip
    second = subprocess.run(  # noqa: S603
        pytest_args, cwd=ROOT, env={**os.environ, "SITEWATCH_API_URL": base_url}, check=False
    ).returncode
    return first or second


def serve_and_test(database_url: str, args: argparse.Namespace) -> int:
    work = SERVICE_DIR / "runtime-data" / f"shared-cases-{secrets.token_hex(3)}"
    work.mkdir(parents=True)
    procs: dict[str, subprocess.Popen[bytes]] = {}
    logs: dict[str, Path] = {}
    handles = []
    try:
        binaries = build(work)
        port = free_port()
        env = {
            **os.environ,
            "SITEWATCH_PLANET_MODE": "fake",
            "SITEWATCH_DATABASE_URL": database_url,
            "SITEWATCH_ARTIFACT_DIR": str(work / "artifacts"),
            "SITEWATCH_API_ADDR": f"127.0.0.1:{port}",
            "SITEWATCH_WORKER_POLL_INTERVAL_SECONDS": "0.25",
        }
        flags = subprocess.CREATE_NEW_PROCESS_GROUP if os.name == "nt" else 0  # type: ignore[attr-defined]
        for command in ("api", "worker"):
            logs[command] = work / f"{command}.log"
            handle = logs[command].open("wb")
            handles.append(handle)
            procs[command] = subprocess.Popen(  # noqa: S603
                [str(binaries[command])], cwd=SERVICE_DIR, env=env, creationflags=flags,
                stdout=handle, stderr=subprocess.STDOUT,
            )  # fmt: skip
        base_url = f"http://127.0.0.1:{port}"
        wait_ready(base_url, list(procs.values()))
        print(f"stack is up at {base_url} (Go, fake mode)", flush=True)
        if args.keep:
            print("press Ctrl+C to stop", flush=True)
            while True:
                time.sleep(3600)
        result = run_cases(base_url, args.scenario)
    except KeyboardInterrupt:
        return 0
    finally:
        codes = {name: stop(proc) for name, proc in procs.items()}
        for handle in handles:
            handle.close()
    clean = True
    for name, code in codes.items():
        text = logs[name].read_text(encoding="utf-8", errors="replace")
        stopped = f"{name}_stopped" in text
        print(f"{name}: exit code {code}, graceful stop logged: {stopped}", flush=True)
        clean = clean and code == 0 and stopped
    if result or not clean:
        for name in logs:
            print(f"\n--- tail of {name}.log", flush=True)
            print("\n".join(logs[name].read_text(encoding="utf-8", errors="replace").splitlines()[-15:]))
    shutil.rmtree(work, ignore_errors=True)
    return result or (0 if clean else 1)


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--database-url", help="URL of an existing database already migrated to Goose version 3")
    parser.add_argument("--scenario", action="append", default=[], help="run only this scenario")
    parser.add_argument("--keep", action="store_true", help="leave the stack running (Ctrl+C ends it)")
    args = parser.parse_args()

    if args.database_url:
        return serve_and_test(args.database_url, args)
    with PostGIS() as server:
        return serve_and_test(server.new_database(), args)


if __name__ == "__main__":
    raise SystemExit(main())
