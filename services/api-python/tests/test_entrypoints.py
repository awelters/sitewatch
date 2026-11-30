"""Entry points, configuration and the worker loop's behaviour when the database is away."""

import asyncio
import contextlib
import json
import signal
from pathlib import Path

import pytest

from sitewatch.__main__ import main
from sitewatch.config import Settings
from sitewatch.providers.fake import FakeProvider
from sitewatch.providers.planet import PlanetSandboxProvider
from sitewatch.runtime import ConfigurationError, Runtime, build_provider, create_pool
from sitewatch.storage import ArtifactStore
from sitewatch.worker.runner import _install_stop_handlers, run_worker, wait_for_schema

FIXTURES = Path(__file__).resolve().parents[3] / "fixtures" / "planet"


@pytest.fixture
async def dead_runtime(tmp_path: Path) -> Runtime:
    settings = Settings(
        database_url="postgresql://nobody:never@127.0.0.1:1/none",
        db_connect_timeout_seconds=0.3,
        db_acquire_timeout_seconds=0.3,
        readiness_timeout_seconds=0.5,
        artifact_dir=str(tmp_path),
        fixtures_dir=str(FIXTURES),
        worker_poll_interval_seconds=0.05,
    )
    return Runtime(
        settings=settings,
        pool=await create_pool(settings, application_name="test"),
        provider=FakeProvider(FIXTURES),
        store=ArtifactStore(tmp_path),
    )


def test_fake_mode_builds_the_fake_provider_from_the_fixtures() -> None:
    provider = build_provider(Settings(planet_mode="fake", fixtures_dir=str(FIXTURES)))
    assert isinstance(provider, FakeProvider)


def test_live_mode_needs_a_credentials_file_and_never_falls_back_to_fake() -> None:
    with pytest.raises(ConfigurationError, match="CREDENTIALS_FILE"):
        build_provider(Settings(planet_mode="live"))


async def test_live_mode_reads_credentials_from_the_file_and_builds_the_adapter(
    tmp_path: Path,
) -> None:
    path = tmp_path / "credentials.json"
    path.write_text(json.dumps({"client_id": "id", "client_secret": "secret"}), encoding="utf-8")
    provider = build_provider(Settings(planet_mode="live", planet_credentials_file=str(path)))
    assert isinstance(provider, PlanetSandboxProvider)
    assert provider.descriptor.data_mode == "planet_sandbox"
    await provider.aclose()


def test_the_fixture_directory_can_be_configured_and_defaults_to_the_checkout() -> None:
    assert Settings(fixtures_dir="/somewhere").resolve_fixtures_dir() == Path("/somewhere")
    assert (Settings().resolve_fixtures_dir() / "scenes.json").is_file()


def test_a_bad_configuration_exits_with_status_2_before_any_connection(
    monkeypatch: pytest.MonkeyPatch, capsys: pytest.CaptureFixture[str]
) -> None:
    monkeypatch.setenv("SITEWATCH_PLANET_MODE", "live")
    monkeypatch.delenv("SITEWATCH_PLANET_CREDENTIALS_FILE", raising=False)
    assert main(["worker"]) == 2
    assert "CREDENTIALS_FILE" in capsys.readouterr().err


def test_an_unknown_command_is_a_usage_error() -> None:
    with pytest.raises(SystemExit) as caught:
        main(["serve"])
    assert caught.value.code == 2


async def test_the_worker_waits_for_a_database_and_stops_promptly(dead_runtime: Runtime) -> None:
    stop = asyncio.Event()
    waiting = asyncio.create_task(wait_for_schema(dead_runtime, stop))
    await asyncio.sleep(0.5)
    assert not waiting.done()
    stop.set()
    assert await asyncio.wait_for(waiting, 5) is False
    await dead_runtime.aclose()


async def test_the_worker_loop_returns_when_stopped_before_the_schema_is_ready(
    dead_runtime: Runtime,
) -> None:
    stop = asyncio.Event()
    task = asyncio.create_task(run_worker(dead_runtime, stop, "w"))
    await asyncio.sleep(0.3)
    stop.set()
    await asyncio.wait_for(task, 5)
    await dead_runtime.aclose()


async def test_termination_signals_set_the_stop_event() -> None:
    stop = asyncio.Event()
    previous = {n: signal.getsignal(n) for n in (signal.SIGINT, signal.SIGTERM) if n}
    loop = asyncio.get_running_loop()
    try:
        _install_stop_handlers(stop)
        signal.raise_signal(signal.SIGINT)
        await asyncio.wait_for(stop.wait(), 5)
    finally:
        for number, handler in previous.items():
            with contextlib.suppress(NotImplementedError, ValueError):
                loop.remove_signal_handler(number)
            signal.signal(number, handler)
    assert stop.is_set()
