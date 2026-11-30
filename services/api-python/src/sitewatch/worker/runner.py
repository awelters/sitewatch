"""The worker process: poll, claim, run, sweep, and stop gracefully."""

import asyncio
import contextlib
import os
import secrets
import signal
import socket
import time

from sitewatch.config import REQUIRED_SCHEMA_VERSION, Settings
from sitewatch.generated.db.jobs import ClaimNextJobRow
from sitewatch.logs import configure_logging, get_logger
from sitewatch.runtime import Runtime, create_runtime
from sitewatch.service.health import schema_version
from sitewatch.worker.jobs import claim_next, process_job, sweep_expired

_log = get_logger("sitewatch.worker")
_INFRASTRUCTURE_PAUSE_SECONDS = 5.0


def new_worker_id() -> str:
    return f"{socket.gethostname()}:{os.getpid()}:{secrets.token_hex(3)}"


async def _sleep_or_stop(stop: asyncio.Event, seconds: float) -> None:
    with contextlib.suppress(TimeoutError):
        await asyncio.wait_for(stop.wait(), timeout=seconds)


async def _run_with_grace(rt: Runtime, claim: ClaimNextJobRow, stop: asyncio.Event) -> None:
    """Runs one job; after a stop request the job gets the grace period, then is cancelled."""
    job = asyncio.ensure_future(process_job(rt, claim))
    stopper = asyncio.ensure_future(stop.wait())
    try:
        await asyncio.wait({job, stopper}, return_when=asyncio.FIRST_COMPLETED)
        if not job.done():
            _log.info(
                "shutdown_waiting_for_job", grace_seconds=rt.settings.worker_shutdown_grace_seconds
            )
            await asyncio.wait({job}, timeout=rt.settings.worker_shutdown_grace_seconds)
            if not job.done():
                job.cancel()
        with contextlib.suppress(asyncio.CancelledError):
            await job
    finally:
        stopper.cancel()


async def wait_for_schema(rt: Runtime, stop: asyncio.Event) -> bool:
    """True once the database has the migration level this build needs; False if stopped first."""
    while not stop.is_set():
        try:
            version = await schema_version(rt)
        except Exception as err:  # noqa: BLE001 (any outage means "not yet")
            _log.warning("database_not_ready", error_type=type(err).__name__)
        else:
            if version >= REQUIRED_SCHEMA_VERSION:
                return True
            _log.warning("schema_too_old", have=version, need=REQUIRED_SCHEMA_VERSION)
        await _sleep_or_stop(stop, _INFRASTRUCTURE_PAUSE_SECONDS)
    return False


async def run_worker(rt: Runtime, stop: asyncio.Event, worker_id: str | None = None) -> None:
    worker = worker_id or new_worker_id()
    _log.info("worker_started", worker_id=worker, mode=rt.settings.planet_mode)
    if not await wait_for_schema(rt, stop):
        return
    next_sweep = 0.0
    while not stop.is_set():
        try:
            if time.monotonic() >= next_sweep:
                await sweep_expired(rt)
                next_sweep = time.monotonic() + rt.settings.worker_sweep_interval_seconds
            claim = await claim_next(rt, worker)
        except Exception as err:  # noqa: BLE001 (the loop must survive a database outage)
            _log.warning("claim_failed", error_type=type(err).__name__)
            await _sleep_or_stop(stop, _INFRASTRUCTURE_PAUSE_SECONDS)
            continue
        if claim is None:
            await _sleep_or_stop(stop, rt.settings.worker_poll_interval_seconds)
            continue
        await _run_with_grace(rt, claim, stop)
    _log.info("worker_stopped", worker_id=worker)


def _install_stop_handlers(stop: asyncio.Event) -> None:
    loop = asyncio.get_running_loop()
    names = ("SIGINT", "SIGTERM", "SIGBREAK")  # SIGBREAK: Ctrl+Break on Windows
    for name in names:
        number = getattr(signal, name, None)
        if number is None:
            continue
        try:
            loop.add_signal_handler(number, stop.set)
        except NotImplementedError:  # Windows event loops
            signal.signal(number, lambda *_: loop.call_soon_threadsafe(stop.set))


async def run_worker_process(settings: Settings) -> None:
    configure_logging(settings.log_level)
    rt = await create_runtime(settings, application_name="sitewatch-worker")
    stop = asyncio.Event()
    _install_stop_handlers(stop)
    try:
        await run_worker(rt, stop)
    finally:
        await rt.aclose()
