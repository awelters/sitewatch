"""Environment-driven settings. Fake provider mode is the default."""

from pathlib import Path
from typing import Literal, Self

from pydantic import Field, model_validator
from pydantic_settings import BaseSettings, SettingsConfigDict

REQUIRED_SCHEMA_VERSION = 3
CONTAINER_FIXTURES_DIR = Path("/app/fixtures/planet")


class Settings(BaseSettings):
    model_config = SettingsConfigDict(env_prefix="SITEWATCH_", extra="ignore")

    # Live mode must be requested explicitly; no command silently falls back to it.
    planet_mode: Literal["fake", "live"] = "fake"
    database_url: str = Field(
        default="postgresql://sitewatch:sitewatch-dev-only@127.0.0.1:5432/sitewatch",
        repr=False,
    )
    artifact_dir: str = "./runtime-data/artifacts"
    api_host: str = "127.0.0.1"
    api_port: int = Field(default=8000, ge=1, le=65535)
    log_level: Literal["DEBUG", "INFO", "WARNING", "ERROR"] = "INFO"

    db_pool_max_size: int = Field(default=10, ge=1, le=100)
    db_connect_timeout_seconds: float = Field(default=5.0, gt=0)
    db_acquire_timeout_seconds: float = Field(default=5.0, gt=0)
    db_command_timeout_seconds: float = Field(default=20.0, gt=0)
    readiness_timeout_seconds: float = Field(default=2.0, gt=0)

    worker_poll_interval_seconds: float = Field(default=1.0, gt=0)
    worker_lease_seconds: float = Field(default=60.0, gt=0)
    worker_heartbeat_seconds: float = Field(default=20.0, gt=0)
    worker_sweep_interval_seconds: float = Field(default=10.0, gt=0)
    worker_shutdown_grace_seconds: float = Field(default=25.0, ge=0)
    # None selects the mode default: 1 second (fake), exponential from 5 seconds (live).
    worker_retry_backoff_seconds: float | None = Field(default=None, gt=0)
    job_max_attempts: int = Field(default=3, ge=1, le=20)

    # Fake provider fixtures; None resolves to the repository checkout, then the container path.
    fixtures_dir: str | None = None

    # Live mode only. A JSON file {"client_id", "client_secret"} outside the repository. The
    # application reads it at runtime and never logs it; there is no other credential source.
    planet_credentials_file: str | None = None
    live_render_pixels: int = Field(default=256, ge=16, le=1024)
    live_max_search_pages: int = Field(default=10, ge=1, le=50)

    @model_validator(mode="after")
    def _heartbeat_fits_inside_the_lease(self) -> Self:
        if self.worker_heartbeat_seconds >= self.worker_lease_seconds:
            raise ValueError("worker_heartbeat_seconds must be shorter than worker_lease_seconds")
        return self

    def resolve_fixtures_dir(self) -> Path:
        if self.fixtures_dir:
            return Path(self.fixtures_dir)
        in_repo = Path(__file__).resolve().parents[4] / "fixtures" / "planet"
        return in_repo if in_repo.is_dir() else CONTAINER_FIXTURES_DIR
