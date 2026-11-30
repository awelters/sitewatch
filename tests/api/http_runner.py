#!/usr/bin/env python3
"""Black-box HTTP conformance runner for the SiteWatch API (standard library only).

The same scenarios in tests/api/http-cases.json must pass against BOTH backends (Python and Go).
This file is the executor; the cases are the definition of done for the HTTP layer.

    python tests/api/http_runner.py --base-url http://127.0.0.1:8000 [--scenario ID ...]

The base URL is the backend itself (paths exactly as in the contract, without the /api prefix that
the dev proxy and nginx strip). Every call is local; no credentials are used or needed.

Case format (see http-cases.json): a scenario is a list of steps; a step sends one request and
checks `expect`. Strings may contain {name} placeholders filled from `save`d values and the
built-ins {runId}. Payload helpers: {"$ref": "fixture"}, {"$repeat": ["x", N]} and
{"$ngon": {"center": [lon, lat], "radius": r, "n": N}} (a closed regular polygon ring).
"""

from __future__ import annotations

import argparse
import copy
import hashlib
import http.client
import json
import math
import re
import secrets
import struct
import sys
import time
import urllib.parse
from collections.abc import Callable
from pathlib import Path
from typing import Any

CASES_FILE = Path(__file__).with_name("http-cases.json")
PNG_MAGIC = b"\x89PNG\r\n\x1a\n"
PLACEHOLDER = re.compile(r"\{([A-Za-z][A-Za-z0-9]*)\}")
MAX_ARTIFACT_BYTES = 5 * 1024 * 1024


class StepFailure(Exception):
    pass


def load_cases(path: Path = CASES_FILE) -> dict[str, Any]:
    return json.loads(path.read_text(encoding="utf-8"))  # type: ignore[no-any-return]


def pointer_get(doc: Any, pointer: str) -> Any:
    """RFC 6901 lookup; raises KeyError/IndexError/ValueError when the location does not exist."""
    if pointer == "":
        return doc
    current = doc
    for raw in pointer.lstrip("/").split("/"):
        token = raw.replace("~1", "/").replace("~0", "~")
        if isinstance(current, list):
            current = current[int(token)]
        elif isinstance(current, dict):
            current = current[token]
        else:
            raise KeyError(pointer)
    return current


def ngon(center: list[float], radius: float, n: int) -> list[list[float]]:
    lon, lat = center
    ring = [
        [
            round(lon + radius * math.cos(2 * math.pi * i / n), 9),
            round(lat + radius * math.sin(2 * math.pi * i / n), 9),
        ]
        for i in range(n)
    ]
    return [*ring, ring[0]]


class Runner:
    def __init__(
        self,
        base_url: str,
        cases: dict[str, Any],
        *,
        models: Any = None,
        run_id: str | None = None,
        timeout: float = 15.0,
    ) -> None:
        parts = urllib.parse.urlsplit(base_url)
        if parts.scheme not in ("http", "https") or not parts.hostname:
            raise ValueError("base URL must be http(s)://host[:port]")
        self.scheme, self.host, self.port = parts.scheme, parts.hostname, parts.port
        self.prefix = parts.path.rstrip("/")
        self.cases = cases
        self.fixtures: dict[str, Any] = cases.get("fixtures", {})
        self.models = models
        self.timeout = timeout
        self.base_vars = {"runId": run_id or secrets.token_hex(4)}

    # -- templating -------------------------------------------------------------------------------

    def subst(self, value: Any, variables: dict[str, Any]) -> Any:
        if isinstance(value, str):
            return PLACEHOLDER.sub(lambda m: str(variables.get(m.group(1), m.group(0))), value)
        if isinstance(value, list):
            return [self.subst(v, variables) for v in value]
        if isinstance(value, dict):
            if set(value) == {"$ref"}:
                return self.subst(copy.deepcopy(self.fixtures[value["$ref"]]), variables)
            if set(value) == {"$repeat"}:
                text, count = value["$repeat"]
                return str(text) * int(count)
            if set(value) == {"$ngon"}:
                spec = value["$ngon"]
                return ngon(spec["center"], spec["radius"], spec["n"])
            return {k: self.subst(v, variables) for k, v in value.items()}
        return value

    # -- transport --------------------------------------------------------------------------------

    def send(
        self, method: str, path: str, headers: dict[str, Any], body: bytes | None
    ) -> tuple[int, dict[str, str], bytes]:
        conn: http.client.HTTPConnection
        if self.scheme == "https":
            conn = http.client.HTTPSConnection(self.host, self.port, timeout=self.timeout)
        else:
            conn = http.client.HTTPConnection(self.host, self.port, timeout=self.timeout)
        try:
            conn.putrequest(method, self.prefix + path, skip_accept_encoding=True)
            for name, value in headers.items():
                for single in value if isinstance(value, list) else [value]:
                    conn.putheader(name, str(single))
            if body is not None:
                conn.putheader("Content-Length", str(len(body)))
            conn.endheaders(body)
            response = conn.getresponse()
            data = response.read()
            return response.status, {k.lower(): v for k, v in response.getheaders()}, data
        finally:
            conn.close()

    # -- checks -----------------------------------------------------------------------------------

    def check_schema(self, name: str, doc: Any) -> None:
        if self.models is None:
            raise StepFailure("schema checks need the generated Python models (run with the venv)")
        from pydantic import TypeAdapter, ValidationError

        model = getattr(self.models, name, None)
        if model is None:
            raise StepFailure(f"no generated model named {name}")
        try:
            TypeAdapter(model).validate_python(doc)
        except ValidationError as err:
            raise StepFailure(f"body does not match schema {name}: {err.errors()[:3]}") from None

    def check_json_rules(
        self, doc: Any, rules: list[dict[str, Any]], variables: dict[str, Any]
    ) -> None:
        for rule in rules:
            at = rule["at"]
            try:
                actual = pointer_get(doc, at)
            except (KeyError, IndexError, ValueError):
                if rule.get("absent"):
                    continue
                raise StepFailure(f"{at}: missing from the response") from None
            if rule.get("absent"):
                raise StepFailure(f"{at}: expected the property to be absent, got {actual!r}")
            if "equals" in rule and actual != self.subst(rule["equals"], variables):
                raise StepFailure(f"{at}: expected {rule['equals']!r}, got {actual!r}")
            if "in" in rule and actual not in rule["in"]:
                raise StepFailure(f"{at}: expected one of {rule['in']!r}, got {actual!r}")
            if rule.get("isNull") is True and actual is not None:
                raise StepFailure(f"{at}: expected null, got {actual!r}")
            if rule.get("notNull") is True and actual is None:
                raise StepFailure(f"{at}: expected a value, got null")
            if "length" in rule:
                bounds = rule["length"]
                if len(actual) < bounds.get("min", 0) or len(actual) > bounds.get(
                    "max", len(actual)
                ):
                    raise StepFailure(f"{at}: length {len(actual)} outside {bounds}")
            if "gt" in rule and not (
                isinstance(actual, int | float)
                and not isinstance(actual, bool)
                and actual > rule["gt"]
            ):
                raise StepFailure(f"{at}: expected a number > {rule['gt']}, got {actual!r}")
            if "startsWith" in rule and not str(actual).startswith(
                str(self.subst(rule["startsWith"], variables))
            ):
                raise StepFailure(f"{at}: expected a prefix {rule['startsWith']!r}, got {actual!r}")
            if "matches" in rule and not re.search(rule["matches"], str(actual)):
                raise StepFailure(f"{at}: {actual!r} does not match /{rule['matches']}/")

    def check_problem(
        self, status: int, headers: dict[str, str], doc: Any, spec: dict[str, Any]
    ) -> None:
        if not headers.get("content-type", "").startswith("application/problem+json"):
            raise StepFailure(f"error content type is {headers.get('content-type')!r}")
        self.check_schema("Problem", doc)
        if doc["status"] != status:
            raise StepFailure(f"Problem.status {doc['status']} differs from HTTP status {status}")
        if "code" in spec and doc["code"] != spec["code"]:
            raise StepFailure(f"problem code {doc['code']!r}, expected {spec['code']!r}")
        pointers = [e["pointer"] for e in doc.get("errors", [])]
        for want in spec.get("pointers", []):
            found = (
                any(p.startswith(want[7:]) for p in pointers)
                if want.startswith("prefix:")
                else want in pointers
            )
            if not found:
                raise StepFailure(f"no error pointer {want!r}; got {pointers}")
        if spec.get("retryAfter") and "retry-after" not in headers:
            raise StepFailure("missing Retry-After header")

    def check_png(
        self, headers: dict[str, str], data: bytes, spec: dict[str, Any], variables: dict[str, Any]
    ) -> None:
        if not data.startswith(PNG_MAGIC):
            raise StepFailure("body is not a PNG")
        if len(data) > MAX_ARTIFACT_BYTES:
            raise StepFailure("artifact exceeds 5 MiB")
        if headers.get("content-length") not in (None, str(len(data))):
            raise StepFailure("Content-Length does not match the body")
        width, height = struct.unpack(">II", data[16:24])
        if "sha256" in spec and hashlib.sha256(data).hexdigest() != self.subst(
            spec["sha256"], variables
        ):
            raise StepFailure("artifact bytes do not match the advertised sha256")
        for key, actual in (("width", width), ("height", height)):
            if key in spec and str(actual) != str(self.subst(spec[key], variables)):
                raise StepFailure(f"PNG {key} {actual} differs from {spec[key]}")

    # -- execution --------------------------------------------------------------------------------

    def run_step(self, step: dict[str, Any], variables: dict[str, Any]) -> None:
        req = step["request"]
        path = self.subst(req["path"], variables)
        headers = {k: self.subst(v, variables) for k, v in req.get("headers", {}).items()}
        body: bytes | None = None
        if "json" in req:
            body = json.dumps(self.subst(req["json"], variables)).encode()
            headers.setdefault("Content-Type", "application/json")
        elif "rawBody" in req:
            body = str(self.subst(req["rawBody"], variables)).encode()
            headers.setdefault("Content-Type", "application/json")
        headers.setdefault("Accept", "application/json, application/problem+json, image/png")

        poll = step.get("poll")
        deadline = time.monotonic() + (poll["timeoutSeconds"] if poll else 0)
        while True:
            status, resp_headers, data = self.send(req["method"], path, headers, body)
            doc: Any = None
            ctype = resp_headers.get("content-type", "")
            if data and "json" in ctype:
                try:
                    doc = json.loads(data)
                except ValueError:
                    raise StepFailure("response claims JSON but does not parse") from None
            if not poll:
                break
            try:
                if pointer_get(doc, poll["until"]["at"]) in poll["until"]["in"]:
                    break
            except (KeyError, IndexError, ValueError, TypeError):
                pass
            if time.monotonic() > deadline:
                raise StepFailure(f"timed out waiting for {poll['until']} (last {str(doc)[:200]})")
            time.sleep(poll.get("intervalSeconds", 0.25))

        expect = step["expect"]
        if status != expect["status"]:
            raise StepFailure(f"status {status}, expected {expect['status']} ({data[:300]!r})")
        if "contentType" in expect and not ctype.startswith(expect["contentType"]):
            raise StepFailure(f"content type {ctype!r}, expected {expect['contentType']!r}")
        for name, rule in expect.get("headers", {}).items():
            value = resp_headers.get(name.lower())
            if value is None:
                raise StepFailure(f"missing response header {name}")
            if "startsWith" in rule and not value.startswith(
                self.subst(rule["startsWith"], variables)
            ):
                raise StepFailure(f"header {name}={value!r} lacks prefix {rule['startsWith']!r}")
            if "equals" in rule and value != self.subst(rule["equals"], variables):
                raise StepFailure(f"header {name}={value!r}, expected {rule['equals']!r}")
        if "problem" in expect:
            self.check_problem(status, resp_headers, doc, expect["problem"])
        if "schema" in expect:
            self.check_schema(expect["schema"], doc)
        if "json" in expect:
            self.check_json_rules(doc, expect["json"], variables)
        if "png" in expect:
            self.check_png(resp_headers, data, expect["png"], variables)
        for name, pointer in step.get("save", {}).items():
            variables[name] = pointer_get(doc, pointer)

    def run_scenario(self, scenario: dict[str, Any]) -> str | None:
        """Returns None on success, otherwise a one-line failure description."""
        variables = {**self.base_vars}
        for index, step in enumerate(scenario["steps"], 1):
            label = step.get("name", step["request"]["path"])
            try:
                self.run_step(step, variables)
            except StepFailure as err:
                return f"step {index} ({label}): {err}"
            except OSError as err:
                return f"step {index} ({label}): connection failed: {err}"
        return None

    def run(self, only: list[str] | None = None, log: Callable[[str], None] = print) -> bool:
        failures = 0
        for scenario in self.cases["scenarios"]:
            if only and scenario["id"] not in only:
                continue
            problem = self.run_scenario(scenario)
            log(f"{'PASS' if problem is None else 'FAIL'}  {scenario['id']}")
            if problem:
                log(f"      {problem}")
                failures += 1
        return failures == 0


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--base-url", required=True)
    parser.add_argument(
        "--scenario", action="append", help="run only this scenario id (repeatable)"
    )
    args = parser.parse_args(argv)
    models: Any = None
    sys.path.insert(0, str(Path(__file__).resolve().parents[2] / "services" / "api-python" / "src"))
    try:
        from sitewatch.generated import api_models as models
    except ImportError:
        print(
            "warning: generated Python models not importable; schema checks fail", file=sys.stderr
        )
    runner = Runner(args.base_url, load_cases(), models=models)
    return 0 if runner.run(args.scenario) else 1


if __name__ == "__main__":
    raise SystemExit(main())
