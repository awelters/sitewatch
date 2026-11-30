import json
import logging
from collections.abc import Iterator

import pytest
import structlog

from sitewatch.logs import REDACTED, configure_logging, get_logger, redact, scrub_text


@pytest.fixture(autouse=True)
def _restore_logging() -> Iterator[None]:
    yield
    structlog.reset_defaults()
    logging.getLogger().handlers.clear()


def test_bearer_tokens_and_basic_credentials_are_scrubbed_from_text() -> None:
    assert "abc.def-123" not in scrub_text("failed with Authorization: Bearer abc.def-123 sent")
    assert "dXNlcjpwYXNzd29yZA==" not in scrub_text("Basic dXNlcjpwYXNzd29yZA==")


def test_signed_url_parameters_are_scrubbed() -> None:
    url = "https://bucket.example/obj.png?X-Amz-Signature=deadbeef&X-Amz-Credential=AKIA%2Fx&keep=1"
    scrubbed = scrub_text(url)
    assert "deadbeef" not in scrubbed
    assert "AKIA" not in scrubbed
    assert "keep=1" in scrubbed
    assert "https://bucket.example/obj.png" in scrubbed


def test_database_passwords_are_scrubbed_from_connection_strings() -> None:
    scrubbed = scrub_text("could not connect to postgresql://app:s3cret@db:5432/sitewatch")
    assert "s3cret" not in scrubbed
    assert "postgresql://app:" in scrubbed


def test_sensitive_keys_are_redacted_at_any_depth() -> None:
    value = {"headers": {"Authorization": "Bearer x", "accept": "a"}, "items": [{"api_key": "k"}]}
    assert redact(value) == {
        "headers": {"Authorization": REDACTED, "accept": "a"},
        "items": [{"api_key": REDACTED}],
    }


def test_json_log_lines_carry_context_and_hide_secrets(capsys: pytest.CaptureFixture[str]) -> None:
    configure_logging("INFO")
    structlog.contextvars.bind_contextvars(request_id="req-12345678", job_id="job-1")
    try:
        get_logger("test").info(
            "calling_provider",
            client_secret="hunter2",
            note="GET https://x.example/a?token=abc123&b=2",
        )
    finally:
        structlog.contextvars.clear_contextvars()
    line = json.loads(capsys.readouterr().out.strip().splitlines()[-1])
    assert line["event"] == "calling_provider"
    assert line["request_id"] == "req-12345678"
    assert line["job_id"] == "job-1"
    assert line["client_secret"] == REDACTED
    assert "abc123" not in line["note"]
    assert line["timestamp"].endswith("Z")
