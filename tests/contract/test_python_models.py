"""Schema conformance for the GENERATED Pydantic v2 models (datamodel-code-generator).

Uses tests/contract/schema-cases.json, shared with the Go and TypeScript conformance tests.
Valid payloads must validate and re-serialize to the same JSON (explicit nulls stay null, omitted
optionals stay omitted); invalid payloads must be rejected.
"""

from __future__ import annotations

import json
from pathlib import Path
from typing import Any

import pytest
from pydantic import TypeAdapter, ValidationError
from sitewatch.generated import api_models


def expand(value: Any) -> Any:
    """Expand {"$repeat": ["x", N]} into a string of N copies (boundary-length strings)."""
    if isinstance(value, dict):
        if set(value) == {"$repeat"}:
            text, count = value["$repeat"]
            return text * count
        return {key: expand(item) for key, item in value.items()}
    if isinstance(value, list):
        return [expand(item) for item in value]
    return value


CASES = [
    {**case, "payload": expand(case["payload"])}
    for case in json.loads(
        (Path(__file__).parent / "schema-cases.json").read_text(encoding="utf-8")
    )["cases"]
]
PYTHON_CASES = [c for c in CASES if "python" in c["targets"]]


def adapter(case: dict[str, Any]) -> TypeAdapter[Any]:
    return TypeAdapter(getattr(api_models, case["targets"]["python"]))


@pytest.mark.parametrize("case", [c for c in PYTHON_CASES if c["valid"]], ids=lambda c: c["id"])
def test_valid_payloads_round_trip_exactly(case: dict[str, Any]) -> None:
    model = adapter(case).validate_python(case["payload"])
    dumped = adapter(case).dump_python(model, mode="json", exclude_unset=True)
    assert dumped == case["payload"]


@pytest.mark.parametrize("case", [c for c in PYTHON_CASES if not c["valid"]], ids=lambda c: c["id"])
def test_invalid_payloads_are_rejected(case: dict[str, Any]) -> None:
    with pytest.raises(ValidationError):
        adapter(case).validate_python(case["payload"])


def test_every_schema_in_the_contract_has_a_model() -> None:
    """The generated module must expose each named component schema used by the cases."""
    for case in PYTHON_CASES:
        assert hasattr(api_models, case["targets"]["python"]), case["targets"]["python"]


def test_unset_optional_is_distinguishable_from_explicit_null_on_responses() -> None:
    """Required-nullable properties have no default: omitting one is an error, null is accepted."""
    site = next(c for c in CASES if c["id"] == "site-explicit-null-description")
    assert adapter(site).validate_python(site["payload"]).description is None
    missing = next(c for c in CASES if c["id"] == "site-missing-required-nullable")
    with pytest.raises(ValidationError):
        adapter(missing).validate_python(missing["payload"])
