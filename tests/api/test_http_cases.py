"""Tests for the shared black-box HTTP cases and their runner.

1. Static: every step in http-cases.json is consistent with the OpenAPI contract (operation exists,
   expected status is declared, schemas and problem codes exist, placeholders are defined).
2. Runner self-test against a tiny in-process stub server (proves the executor works).
3. Live: when SITEWATCH_API_URL points at a running backend (Python or Go, fake data mode, migrated
   database), every scenario must pass. This is the shared definition of done for both backends; it is
   skipped, with a message, when no backend is configured.
"""

from __future__ import annotations

import json
import os
import re
import threading
import uuid
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path
from typing import Any

import pytest
import yaml
from http_runner import PLACEHOLDER, Runner, load_cases
from sitewatch.generated import api_models

ROOT = Path(__file__).resolve().parents[2]
SPEC = yaml.safe_load((ROOT / "contracts" / "api" / "dist" / "openapi.yaml").read_text("utf-8"))
CASES = load_cases()

TEMPLATES = [
    (method.upper(), re.compile("^" + re.sub(r"\{[^}]+\}", "[^/]+", path) + "$"), op)
    for path, item in SPEC["paths"].items()
    for method, op in item.items()
    if method in {"get", "post", "put", "patch", "delete"}
]


def operation_for(method: str, path: str) -> dict[str, Any] | None:
    bare = PLACEHOLDER.sub("x", path.split("?")[0])
    for m, pattern, op in TEMPLATES:
        if m == method and pattern.match(bare):
            return op  # type: ignore[no-any-return]
    return None


def all_steps() -> list[tuple[str, int, dict[str, Any]]]:
    return [
        (scenario["id"], index, step)
        for scenario in CASES["scenarios"]
        for index, step in enumerate(scenario["steps"], 1)
    ]


# --- 1. static consistency with the contract ----------------------------------------------------


@pytest.mark.parametrize(("sid", "index", "step"), all_steps(), ids=lambda v: str(v)[:40])
def test_step_is_consistent_with_the_contract(sid: str, index: int, step: dict[str, Any]) -> None:
    request, expect = step["request"], step["expect"]
    path = request["path"]
    if expect["status"] == 405:
        # Not an operation in the contract: the path must exist, just not for this method.
        assert operation_for(request["method"], path) is None
        assert any(operation_for(m, path) for m in ("GET", "POST", "PUT", "DELETE")), (
            f"{sid}#{index}: {path} has no operation at all"
        )
    elif not path.startswith("{"):  # a path taken from a response (an artifact URL) is checked live
        op = operation_for(request["method"], path)
        assert op is not None, f"{sid}#{index}: no operation for {request['method']} {path}"
        assert str(expect["status"]) in op["responses"], (
            f"{sid}#{index}: status {expect['status']} is not declared for {op['operationId']}"
        )
    if "schema" in expect:
        assert hasattr(api_models, expect["schema"]), f"{sid}#{index}: no model {expect['schema']}"
    codes = SPEC["components"]["schemas"]["ProblemCode"]["enum"]
    if "problem" in expect:
        assert expect["status"] >= 400
        assert expect["problem"].get("code", codes[0]) in codes


def test_placeholders_are_defined_before_use() -> None:
    for scenario in CASES["scenarios"]:
        defined = {"runId"}
        for index, step in enumerate(scenario["steps"], 1):
            used = set(
                PLACEHOLDER.findall(json.dumps({k: v for k, v in step.items() if k != "save"}))
            )
            assert used <= defined, f"{scenario['id']}#{index}: undefined {sorted(used - defined)}"
            defined |= set(step.get("save", {}))


def test_every_operation_is_exercised() -> None:
    exercised = {
        op["operationId"]
        for _, _, step in all_steps()
        if not step["request"]["path"].startswith("{")
        and (op := operation_for(step["request"]["method"], step["request"]["path"])) is not None
    }
    declared = {op["operationId"] for _, _, op in TEMPLATES}
    # getArtifact is exercised through response-provided URLs; everything else must be named.
    assert declared - exercised <= {"getArtifact"}, sorted(declared - exercised)


def test_scenario_ids_are_unique_and_steps_are_named() -> None:
    ids = [s["id"] for s in CASES["scenarios"]]
    assert len(ids) == len(set(ids))
    assert all("name" in step for _, _, step in all_steps())


# --- 2. runner self-test --------------------------------------------------------------------------


class Stub(BaseHTTPRequestHandler):
    sites: dict[str, dict[str, Any]] = {}
    job_polls = 0

    def log_message(self, *args: object) -> None:
        pass

    def reply(
        self, status: int, body: Any, ctype: str = "application/json", **headers: str
    ) -> None:
        data = json.dumps(body).encode()
        self.send_response(status)
        self.send_header("Content-Type", ctype)
        self.send_header("Content-Length", str(len(data)))
        for name, value in headers.items():
            self.send_header(name.replace("_", "-"), value)
        self.end_headers()
        self.wfile.write(data)

    def problem(self, status: int, code: str, *pointers: str) -> None:
        body: dict[str, Any] = {
            "type": "about:blank",
            "title": code,
            "status": status,
            "code": code,
            "requestId": "stub-request-1",
        }
        if pointers:
            body["errors"] = [{"pointer": p, "message": "invalid"} for p in pointers]
        self.reply(status, body, "application/problem+json")

    def do_GET(self) -> None:  # noqa: N802
        if self.path == "/health/live":
            self.reply(200, {"status": "ok"})
        elif self.path.startswith("/sites/"):
            site = self.sites.get(self.path.rsplit("/", 1)[1])
            self.reply(200, site) if site else self.problem(404, "not_found")
        elif self.path.startswith("/jobs/"):
            Stub.job_polls += 1
            self.reply(200, {"state": "succeeded" if Stub.job_polls >= 3 else "running"})
        else:
            self.problem(404, "not_found")

    def do_POST(self) -> None:  # noqa: N802
        raw = self.rfile.read(int(self.headers.get("Content-Length", 0)))
        try:
            body = json.loads(raw)
        except ValueError:
            return self.problem(400, "validation_failed")
        if not isinstance(body, dict) or not body.get("name"):
            return self.problem(400, "validation_failed", "/name")
        site_id = str(uuid.uuid4())
        site = {
            "id": site_id,
            "name": body["name"],
            "description": None,
            "geometry": {
                "type": "MultiPolygon",
                "coordinates": [[[[0, 0], [1, 0], [1, 1], [0, 0]]]],
            },
            "areaSquareMeters": 1.5,
            "createdAt": "2026-11-25T16:00:00Z",
        }
        self.sites[site_id] = site
        self.reply(201, site, Location=f"/sites/{site_id}")


@pytest.fixture
def stub_url() -> Any:
    Stub.sites, Stub.job_polls = {}, 0
    server = HTTPServer(("127.0.0.1", 0), Stub)
    threading.Thread(target=server.serve_forever, daemon=True).start()
    yield f"http://127.0.0.1:{server.server_port}"
    server.shutdown()
    server.server_close()


SELF_TEST = {
    "fixtures": {"p": {"x": 1}},
    "scenarios": [
        {
            "id": "ok",
            "steps": [
                {
                    "name": "live",
                    "request": {"method": "GET", "path": "/health/live"},
                    "expect": {"status": 200, "schema": "Liveness"},
                },
                {
                    "name": "create",
                    "request": {"method": "POST", "path": "/sites", "json": {"name": "n-{runId}"}},
                    "expect": {
                        "status": 201,
                        "schema": "Site",
                        "headers": {"Location": {"startsWith": "/sites/"}},
                        "json": [
                            {"at": "/name", "equals": "n-{runId}"},
                            {"at": "/description", "isNull": True},
                            {"at": "/createdAt", "matches": "Z$"},
                        ],
                    },
                    "save": {"siteId": "/id"},
                },
                {
                    "name": "read",
                    "request": {"method": "GET", "path": "/sites/{siteId}"},
                    "expect": {"status": 200, "json": [{"at": "/id", "equals": "{siteId}"}]},
                },
                {
                    "name": "missing name",
                    "request": {"method": "POST", "path": "/sites", "json": {}},
                    "expect": {
                        "status": 400,
                        "problem": {"code": "validation_failed", "pointers": ["/name"]},
                    },
                },
                {
                    "name": "malformed",
                    "request": {"method": "POST", "path": "/sites", "rawBody": "{"},
                    "expect": {"status": 400, "problem": {"code": "validation_failed"}},
                },
                {
                    "name": "unknown",
                    "request": {"method": "GET", "path": "/sites/nope"},
                    "expect": {"status": 404, "problem": {"code": "not_found"}},
                },
                {
                    "name": "poll",
                    "request": {"method": "GET", "path": "/jobs/x"},
                    "poll": {
                        "until": {"at": "/state", "in": ["succeeded"]},
                        "timeoutSeconds": 5,
                        "intervalSeconds": 0.01,
                    },
                    "expect": {"status": 200, "json": [{"at": "/state", "equals": "succeeded"}]},
                },
            ],
        },
        {
            "id": "wrong-status",
            "steps": [
                {
                    "name": "expects the wrong status",
                    "request": {"method": "POST", "path": "/sites", "json": {}},
                    "expect": {"status": 201},
                }
            ],
        },
        {
            "id": "wrong-pointer",
            "steps": [
                {
                    "name": "expects a pointer the server did not report",
                    "request": {"method": "POST", "path": "/sites", "json": {}},
                    "expect": {
                        "status": 400,
                        "problem": {"code": "validation_failed", "pointers": ["/geometry"]},
                    },
                }
            ],
        },
        {
            "id": "wrong-schema",
            "steps": [
                {
                    "name": "a job body is not a Site",
                    "request": {"method": "GET", "path": "/jobs/x"},
                    "expect": {"status": 200, "schema": "Site"},
                }
            ],
        },
    ],
}


def test_the_runner_passes_correct_behaviour_and_catches_wrong_behaviour(stub_url: str) -> None:
    runner = Runner(stub_url, SELF_TEST, models=api_models, run_id="selftest")
    scenarios = {s["id"]: s for s in SELF_TEST["scenarios"]}
    assert runner.run_scenario(scenarios["ok"]) is None
    for bad in ("wrong-status", "wrong-pointer", "wrong-schema"):
        assert runner.run_scenario(scenarios[bad]) is not None, bad


def test_payload_helpers_expand() -> None:
    runner = Runner("http://127.0.0.1:1", {"fixtures": {"p": {"a": "{runId}"}}}, run_id="r1")
    out = runner.subst(
        {
            "x": {"$ref": "p"},
            "s": {"$repeat": ["ab", 3]},
            "ring": {"$ngon": {"center": [0, 0], "radius": 1, "n": 4}},
        },
        runner.base_vars,
    )
    assert out["x"] == {"a": "r1"} and out["s"] == "ababab"
    assert len(out["ring"]) == 5 and out["ring"][0] == out["ring"][-1]  # closed


# --- 3. live backend ------------------------------------------------------------------------------


@pytest.mark.parametrize("scenario", CASES["scenarios"], ids=lambda s: s["id"])
def test_live_backend(scenario: dict[str, Any]) -> None:
    url = os.environ.get("SITEWATCH_API_URL")
    if not url:
        pytest.skip(
            "SITEWATCH_API_URL is not set; start a backend in fake mode to run the live cases"
        )
    runner = Runner(url, CASES, models=api_models)
    problem = runner.run_scenario(scenario)
    assert problem is None, problem
