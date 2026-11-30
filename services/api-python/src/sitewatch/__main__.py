"""Entry points: `python -m sitewatch api` and `python -m sitewatch worker`."""

import argparse
import asyncio
import sys

from sitewatch.config import Settings
from sitewatch.runtime import ConfigurationError


def _api(settings: Settings) -> int:
    import uvicorn

    from sitewatch.api.app import create_app
    from sitewatch.logs import configure_logging

    configure_logging(settings.log_level)
    uvicorn.run(
        create_app(settings),
        host=settings.api_host,
        port=settings.api_port,
        log_config=None,
        access_log=False,
        server_header=False,
        timeout_graceful_shutdown=20,
    )
    return 0


def _worker(settings: Settings) -> int:
    from sitewatch.worker.runner import run_worker_process

    asyncio.run(run_worker_process(settings))
    return 0


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(
        prog="python -m sitewatch", description="SiteWatch Python backend"
    )
    parser.add_argument("command", choices=["api", "worker"], help="process to run")
    args = parser.parse_args(argv)
    settings = Settings()
    try:
        return _api(settings) if args.command == "api" else _worker(settings)
    except ConfigurationError as err:
        print(f"configuration error: {err}", file=sys.stderr)
        return 2


if __name__ == "__main__":
    raise SystemExit(main())
