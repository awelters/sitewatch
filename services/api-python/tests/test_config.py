import pytest

from sitewatch.config import Settings


def test_planet_mode_defaults_to_fake(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.delenv("SITEWATCH_PLANET_MODE", raising=False)
    assert Settings().planet_mode == "fake"


def test_planet_mode_rejects_unknown_value(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("SITEWATCH_PLANET_MODE", "auto")
    with pytest.raises(ValueError):
        Settings()


def test_database_url_is_not_in_repr() -> None:
    assert "sitewatch-dev-only" not in repr(Settings())


def test_the_heartbeat_must_be_shorter_than_the_lease() -> None:
    with pytest.raises(ValueError, match="shorter"):
        Settings(worker_lease_seconds=10, worker_heartbeat_seconds=10)
    Settings(worker_lease_seconds=10, worker_heartbeat_seconds=3)
