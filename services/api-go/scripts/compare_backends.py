"""Differential check: send the same edge-case requests to the Python and the Go backend and diff.

    services\\api-python\\.venv\\Scripts\\python.exe services\\api-go\\scripts\\compare_backends.py

Both stacks (API + worker, fake mode) run against separate databases on ONE throwaway PostGIS. The
requests go beyond tests/api/http-cases.json (which both backends already pass): odd ids, methods,
bodies, timestamps and headers. Responses are normalised (ids, timestamps, digests, cursors and the
free-text `detail` are replaced) and compared on status, problem code, error pointers, headers that
the contract names and the JSON structure. Differences are printed; the exit code is the number of
steps that differ. This script only talks HTTP to the two backends; neither backend calls the other.
"""

from __future__ import annotations

import http.client
import json
import os
import re
import secrets
import shutil
import signal
import subprocess
import sys
import time
import urllib.parse
from pathlib import Path
from typing import Any

from _postgis import ROOT, SERVICE_DIR, PostGIS
from run_shared_cases import build, free_port, wait_ready

PY_DIR = ROOT / "services" / "api-python"
UUID_RE = re.compile(r"[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}")
TS_RE = re.compile(r"^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})$")
SHA_RE = re.compile(r"^[0-9a-f]{64}$")
POLY = {
    "type": "Polygon",
    "coordinates": [[[-93.305, 44.947], [-93.295, 44.947], [-93.295, 44.953], [-93.305, 44.953], [-93.305, 44.947]]],
}
FULL = {"startTime": "2022-05-01T00:00:00Z", "endTime": "2022-10-31T23:59:59Z"}
ZERO = "00000000-0000-0000-0000-000000000000"


class Stack:
    def __init__(self, name: str, base_url: str) -> None:
        self.name, self.base_url = name, base_url
        parts = urllib.parse.urlsplit(base_url)
        self.host, self.port = parts.hostname, parts.port

    def send(self, method: str, path: str, headers: dict[str, Any], body: bytes | None) -> dict[str, Any]:
        conn = http.client.HTTPConnection(self.host, self.port, timeout=20)
        try:
            conn.putrequest(method, path, skip_accept_encoding=True)
            for name, value in headers.items():
                for single in value if isinstance(value, list) else [value]:
                    conn.putheader(name, str(single).encode("utf-8"))
            if body is not None:
                conn.putheader("Content-Length", str(len(body)))
            conn.endheaders(body)
            response = conn.getresponse()
            data = response.read()
            return {
                "status": response.status,
                "headers": {k.lower(): v for k, v in response.getheaders()},
                "body": data,
            }
        finally:
            conn.close()


def norm_value(value: Any, key: str = "") -> Any:
    if isinstance(value, dict):
        return {k: norm_value(v, k) for k, v in sorted(value.items()) if k not in ("detail", "message")}
    if isinstance(value, list):
        return [norm_value(v, key) for v in value]
    if isinstance(value, str):
        if key in ("requestId",):
            return "<rid>"
        if key in ("nextCursor", "cursor"):
            return "<cursor>"
        if key == "name" and value.startswith("probe-"):
            return "<name>"
        if UUID_RE.fullmatch(value):
            return "<uuid>"
        if TS_RE.match(value):
            return "<ts>"
        if SHA_RE.match(value):
            return "<sha>"
        return UUID_RE.sub("<uuid>", value)
    if isinstance(value, float) and key == "areaSquareMeters":
        return round(value, 3)
    return value


def summarize(resp: dict[str, Any]) -> dict[str, Any]:
    headers = resp["headers"]
    kept = {
        k: UUID_RE.sub("<uuid>", headers[k])
        for k in ("allow", "retry-after", "location", "cache-control", "x-content-type-options")
        if k in headers
    }
    kept["content-type"] = headers.get("content-type", "").split(";")[0].strip()
    if "etag" in headers:
        kept["etag"] = "<etag>"
    if "x-request-id" in headers:
        kept["x-request-id-valid"] = bool(re.fullmatch(r"[A-Za-z0-9._-]{8,128}", headers["x-request-id"]))
    body: Any
    if "json" in headers.get("content-type", ""):
        try:
            doc = json.loads(resp["body"])
        except ValueError:
            doc = "<unparsable>"
        body = norm_value(doc)
        if isinstance(doc, dict) and "errors" in doc:
            body["errors"] = sorted({e["pointer"] for e in doc["errors"]})
        if isinstance(doc, dict) and "requestId" in doc:
            body["requestIdEchoed"] = doc["requestId"] == headers.get("x-request-id")
    elif resp["body"]:
        body = f"<{len(resp['body'])} bytes, png={resp['body'][:4] == b'\x89PNG'}>"
    else:
        body = None
    return {"status": resp["status"], "headers": kept, "body": body}


def subst(value: Any, variables: dict[str, Any]) -> Any:
    if isinstance(value, str):
        return re.sub(r"\{(\w+)\}", lambda m: str(variables.get(m.group(1), m.group(0))), value)
    if isinstance(value, list):
        return [subst(v, variables) for v in value]
    if isinstance(value, dict):
        return {k: subst(v, variables) for k, v in value.items()}
    return value


def build_steps(run: str) -> list[dict[str, Any]]:
    steps: list[dict[str, Any]] = []

    def step(name: str, method: str, path: str, body: Any = None, headers: dict[str, Any] | None = None,
             save: dict[str, str] | None = None, wait: str | None = None) -> None:
        steps.append({"name": name, "method": method, "path": path, "body": body,
                      "headers": headers or {}, "save": save or {}, "wait": wait})  # fmt: skip

    key = lambda tag: {"Idempotency-Key": f"cmp-{run}-{tag}"}  # noqa: E731
    # -- routing and methods
    for path in ("/nope", "/sites/", "/sites//", "/api/sites", "/Sites", "/health", "/health/live/"):
        step(f"GET {path}", "GET", path)
    for method, path in (("DELETE", "/sites"), ("PUT", "/sites"), ("PATCH", "/sites/{zero}"), ("POST", "/health/live"),
                         ("POST", "/health/ready"), ("HEAD", "/sites"), ("OPTIONS", "/sites"), ("POST", "/jobs/{zero}"),
                         ("GET", "/comparisons"), ("PUT", "/comparisons/{zero}/reviews"), ("DELETE", "/artifacts/{zero}"),
                         ("HEAD", "/health/live"), ("GET", "/sites/{zero}/scene-searches")):  # fmt: skip
        step(f"{method} {path}", method, path)
    # -- ids
    for tag, path in (("upper", "/sites/{ZERO}"), ("nil", f"/sites/{ZERO}"), ("space", "/sites/%20{zero}"),
                      ("trailing", "/sites/{zero}%20"), ("nohyphen", "/sites/00000000000000000000000000000000"),
                      ("braces", "/sites/%7B{zero}%7D"), ("urn", "/sites/urn:uuid:{zero}"),
                      ("short", "/sites/0000"), ("jobs-bad", "/jobs/not-a-uuid"), ("art-bad", "/artifacts/{zero}x")):  # fmt: skip
        step(f"id {tag}", "GET", path)
    # -- request ids
    for rid in ("short", "valid-id-123", "x" * 128, "x" * 129, "has space here", "semi;colon;123", "unicode-é-12345"):
        step(f"request id {rid[:12]}", "GET", "/nope", headers={"X-Request-Id": rid})
    step("request id dup", "GET", "/nope", headers={"X-Request-Id": ["dup-id-1111", "dup-id-2222"]})
    # -- list paging
    for q in ("limit=1", "limit=100", "limit=0", "limit=101", "limit=-5", "limit=1.0", "limit=%2B5", "limit=007",
              "limit=1&limit=2", "cursor=", "cursor=%20", "cursor=abc&limit=2", "limit=1e1", "limit=9999999999",
              "Limit=2", "limit=%E0%A4%A"):  # fmt: skip
        step(f"list sites ?{q}", "GET", f"/sites?{q}")
    # -- site creation bodies
    def site(name: str, **extra: Any) -> dict[str, Any]:
        return {"name": f"probe-{run}-{name}", "geometry": POLY, **extra}

    step("site ok", "POST", "/sites", site("ok"), save={"siteId": "id"})
    step("site description null", "POST", "/sites", site("n", description=None))
    step("site description emoji 1000", "POST", "/sites", site("e", description="\U0001f600" * 1000))
    step("site description emoji 1001", "POST", "/sites", site("e2", description="\U0001f600" * 1001))
    step("site name emoji 120", "POST", "/sites", {"name": "\U0001f600" * 120, "geometry": POLY})
    step("site name emoji 121", "POST", "/sites", {"name": "\U0001f600" * 121, "geometry": POLY})
    step("site name spaces", "POST", "/sites", {"name": "   ", "geometry": POLY})
    step("site name whitespace newline", "POST", "/sites", {"name": "a\nb\t", "geometry": POLY})
    for tag, raw in (("text body", json.dumps(site("tb"))), ("bom", "\ufeff" + json.dumps(site("bom"))),
                     ("leading ws", "  \n" + json.dumps(site("lw")) + "\n  "), ("dup keys", '{"name":"a","name":"b","geometry":' + json.dumps(POLY) + "}"),
                     ("trailing comma", '{"name":"a","geometry":' + json.dumps(POLY) + ",}"),
                     ("single quotes", "{'name':'a'}"), ("nan", '{"name":"a","geometry":NaN}'),
                     ("big number", '{"name":"a","geometry":{"type":"Polygon","coordinates":[[[1e400,0],[1,0],[1,1],[0,0]]]}}'),
                     ("exponent coords", '{"name":"a","geometry":{"type":"Polygon","coordinates":[[[0,0],[1e0,0],[1e0,1e0],[0,0]]]}}'),
                     ("surrogate escape", '{"name":"a\\ud800","geometry":' + json.dumps(POLY) + "}"),
                     ("nul escape", '{"name":"a\\u0000","geometry":' + json.dumps(POLY) + "}"),
                     ("deep nesting", '{"name":"a","geometry":' + "[" * 2000 + "]" * 2000 + "}"),
                     ("lowercase type", '{"name":"a","geometry":{"type":"polygon","coordinates":[]}}'),
                     ("number name", '{"name":1,"geometry":' + json.dumps(POLY) + "}"),
                     ("bool name", '{"name":true,"geometry":' + json.dumps(POLY) + "}"),
                     ("geometry array", '{"name":"a","geometry":[]}'), ("geometry string", '{"name":"a","geometry":"x"}'),
                     ("extra geometry key", '{"name":"a","geometry":{"type":"Polygon","coordinates":[[[0,0],[1,0],[1,1],[0,0]]],"bbox":[0,0,1,1]}}'),
                     ("duplicate ring points", '{"name":"a","geometry":{"type":"Polygon","coordinates":[[[0,0],[0,0],[1,0],[1,1],[0,0]]]}}'),
                     ("two position ring closed 3 distinct", '{"name":"a","geometry":{"type":"Polygon","coordinates":[[[0,0],[1,0],[0,0],[0,0]]]}}'),
                     ("zero area", '{"name":"a","geometry":{"type":"Polygon","coordinates":[[[0,0],[1,0],[2,0],[0,0]]]}}'),
                     ("multipolygon overlap", '{"name":"a","geometry":{"type":"MultiPolygon","coordinates":[[[[0,0],[1,0],[1,1],[0,1],[0,0]]],[[[0.5,0.5],[1.5,0.5],[1.5,1.5],[0.5,1.5],[0.5,0.5]]]]}}'),
                     ("integer coords", '{"name":"a","geometry":{"type":"Polygon","coordinates":[[[0,0],[1,0],[1,1],[0,1],[0,0]]]}}')):  # fmt: skip
        step(f"site body {tag}", "POST", "/sites", raw)
    step("site content-type text", "POST", "/sites", json.dumps(site("ct")), headers={"Content-Type": "text/plain"})
    step("site no content-type", "POST", "/sites", json.dumps(site("nct")), headers={"Content-Type": ""})
    # -- site reads
    step("get site", "GET", "/sites/{siteId}")
    step("list sites default", "GET", "/sites?limit=100")
    # -- search
    def search(tag: str, **fields: Any) -> None:
        step(f"search {tag}", "POST", "/sites/{siteId}/scene-searches", {**FULL, **fields})

    step("search ok", "POST", "/sites/{siteId}/scene-searches", FULL,
         save={"s1": "items/0/id", "s2": "items/1/id", "s5": "items/4/id"})
    for tag, fields in (("limit 1", {"limit": 1}), ("limit 50", {"limit": 50}), ("cloud 0", {"maxCloudCover": 0}),
                        ("cloud 100", {"maxCloudCover": 100}), ("cloud 100.0", {"maxCloudCover": 100.0}),
                        ("cloud -0", {"maxCloudCover": -0.0}), ("cloud 0.0001", {"maxCloudCover": 0.0001}),
                        ("limit float", {"limit": 2.0}), ("limit bool", {"limit": True}), ("cursor spaces", {"cursor": "   "}),
                        ("cloud bool", {"maxCloudCover": False}), ("limit null", {"limit": None}),
                        ("empty body obj", {"limit": 1, "startTime": None})):  # fmt: skip
        search(tag, **fields)
    for tag, start, end in (
        ("fraction", "2022-05-01T00:00:00.123456Z", "2022-10-31T00:00:00.5Z"),
        ("lowercase z", "2022-05-01T00:00:00z", "2022-10-31T00:00:00Z"),
        ("offset no colon", "2022-05-01T00:00:00+0200", "2022-10-31T00:00:00Z"),
        ("space separator", "2022-05-01 00:00:00Z", "2022-10-31T00:00:00Z"),
        ("leap second", "2022-05-01T00:00:00Z", "2022-06-30T23:59:60Z"),
        ("366 days", "2022-01-01T00:00:00Z", "2023-01-02T00:00:00Z"),
        ("366 days + 1s", "2022-01-01T00:00:00Z", "2023-01-02T00:00:01Z"),
        ("year 0001", "0001-01-01T00:00:00Z", "0001-06-01T00:00:00Z"),
        ("year 9999", "9999-01-01T00:00:00Z", "9999-06-01T00:00:00Z"),
        ("end before start", "2022-10-31T00:00:00Z", "2022-05-01T00:00:00Z"),
        ("offset equal instants", "2022-05-01T02:00:00+02:00", "2022-05-01T00:00:00Z"),
        ("hour 24", "2022-05-01T24:00:00Z", "2022-05-02T00:00:00Z"),
        ("feb 30", "2022-02-30T00:00:00Z", "2022-05-01T00:00:00Z"),
        ("date-time with T only date", "2022-05-01T", "2022-05-02T00:00:00Z"),
    ):
        step(f"search time {tag}", "POST", "/sites/{siteId}/scene-searches", {"startTime": start, "endTime": end})
    step("search body array", "POST", "/sites/{siteId}/scene-searches", "[]")
    step("search page 1", "POST", "/sites/{siteId}/scene-searches", {**FULL, "limit": 2}, save={"cur": "nextCursor"})
    step("search page 2 changed limit", "POST", "/sites/{siteId}/scene-searches", {**FULL, "limit": 3, "cursor": "{cur}"})
    step("search page 2 other filter", "POST", "/sites/{siteId}/scene-searches", {**FULL, "limit": 2, "maxCloudCover": 100, "cursor": "{cur}"})
    step("search page 2 shifted end", "POST", "/sites/{siteId}/scene-searches",
         {"startTime": FULL["startTime"], "endTime": "2022-10-31T23:59:58Z", "cursor": "{cur}"})
    step("search page 2 same instant other zone", "POST", "/sites/{siteId}/scene-searches",
         {"startTime": "2022-05-01T02:00:00+02:00", "endTime": FULL["endTime"], "cursor": "{cur}", "limit": 2})
    # -- comparisons
    body = {"siteId": "{siteId}", "beforeSceneId": "{s1}", "afterSceneId": "{s5}"}
    for tag, k in (("min 8", "k" * 8), ("max 128", "k" * 128), ("7", "k" * 7), ("129", "k" * 129),
                   ("chars", "a.b_c~d-e1"), ("slash", "a/b/c/d/e1"), ("unicode", "ключ-12345"), ("plus", "a+b+c+d+e1"),
                   ("leading space", " abcdefgh"), ("trailing space", "abcdefgh ")):  # fmt: skip
        step(f"cmp key {tag}", "POST", "/comparisons", body, headers={"Idempotency-Key": k})
    step("cmp main", "POST", "/comparisons", body, headers=key("main"), save={"jobId": "jobId", "cmpId": "comparisonId"})
    step("cmp replay", "POST", "/comparisons", body, headers=key("main"))
    step("cmp conflict", "POST", "/comparisons", {**body, "afterSceneId": "{s2}"}, headers=key("main"))
    step("cmp upper uuids", "POST", "/comparisons", {k: v.upper() if isinstance(v, str) else v for k, v in body.items()}, headers=key("main"))
    step("cmp key twice (comma)", "POST", "/comparisons", body, headers={"Idempotency-Key": "abcdefgh, ijklmnop"})
    step("cmp zero uuids", "POST", "/comparisons", {"siteId": ZERO, "beforeSceneId": ZERO, "afterSceneId": ZERO}, headers=key("zero"))
    step("cmp unknown site", "POST", "/comparisons", {**body, "siteId": ZERO}, headers=key("us"))
    step("cmp unknown after", "POST", "/comparisons", {**body, "afterSceneId": ZERO}, headers=key("ua"))
    step("cmp same", "POST", "/comparisons", {**body, "afterSceneId": "{s1}"}, headers=key("same"))
    step("cmp reversed", "POST", "/comparisons", {**body, "beforeSceneId": "{s5}", "afterSceneId": "{s1}"}, headers=key("rev"))
    step("cmp all invalid and unknown", "POST", "/comparisons", {"siteId": "x", "beforeSceneId": 1, "afterSceneId": None}, headers=key("inv"))
    step("job wait", "GET", "/jobs/{jobId}", wait="/state=succeeded")
    step("job", "GET", "/jobs/{jobId}")
    step("cmp get", "GET", "/comparisons/{cmpId}", save={"art": "artifacts/0/url"})
    step("cmp replay after done", "POST", "/comparisons", body, headers=key("main"))
    step("artifact", "GET", "{art}")
    step("artifact head", "HEAD", "{art}")
    step("artifact range", "GET", "{art}", headers={"Range": "bytes=0-9"})
    step("artifact if-none-match", "GET", "{art}", headers={"If-None-Match": '"x"'})
    # -- reviews
    cmp = "/comparisons/{cmpId}/reviews"
    for tag, payload in (("empty note", {"decision": "uncertain", "note": ""}), ("2000 emoji", {"decision": "uncertain", "note": "\U0001f600" * 2000}),
                         ("2001 emoji", {"decision": "uncertain", "note": "\U0001f600" * 2001}), ("case", {"decision": "Uncertain"}),
                         ("array", [{"decision": "uncertain"}]), ("decision list", {"decision": ["uncertain"]}),
                         ("ok", {"decision": "change_observed", "note": "x"})):  # fmt: skip
        step(f"review {tag}", "POST", cmp, payload)
    step("reviews list", "GET", cmp + "?limit=1", save={"rcur": "nextCursor"})
    step("reviews page 2", "GET", cmp + "?limit=1&cursor={rcur}")
    step("reviews cursor from sites", "GET", cmp + "?cursor={cur}")
    step("reviews list unknown", "GET", f"/comparisons/{ZERO}/reviews")
    step("reviews post unknown", "POST", f"/comparisons/{ZERO}/reviews", {"decision": "uncertain"})
    step("reviews post bad then unknown", "POST", f"/comparisons/{ZERO}/reviews", {"decision": "x"})
    step("site detail", "GET", "/sites/{siteId}")
    step("search unknown site invalid body", "POST", f"/sites/{ZERO}/scene-searches", {"limit": 0})
    step("search unknown site", "POST", f"/sites/{ZERO}/scene-searches", FULL)
    step("search bad id invalid body", "POST", "/sites/bad/scene-searches", {"limit": 0})
    return steps


def exec_steps(stack: Stack, steps: list[dict[str, Any]], zero: str) -> list[dict[str, Any]]:
    variables: dict[str, Any] = {"zero": zero, "ZERO": zero.upper()}
    results = []
    for s in steps:
        path = subst(s["path"], variables)
        headers = {k: subst(v, variables) for k, v in s["headers"].items() if v != ""}
        body = s["body"]
        data: bytes | None = None
        if isinstance(body, str):
            data = body.encode("utf-8", errors="surrogatepass")
        elif body is not None:
            data = json.dumps(subst(body, variables), allow_nan=True).encode()
        if data is not None and "Content-Type" not in headers and s["headers"].get("Content-Type") != "":
            headers["Content-Type"] = "application/json"
        headers.setdefault("Accept", "application/json, application/problem+json, image/png")
        deadline = time.monotonic() + 15
        while True:
            try:
                resp = stack.send(s["method"], path, headers, data)
            except OSError as err:
                resp = {"status": -1, "headers": {}, "body": str(type(err).__name__).encode()}
            if not s["wait"]:
                break
            pointer, want = s["wait"].lstrip("/").split("=")
            try:
                if json.loads(resp["body"])[pointer] == want:
                    break
            except (ValueError, KeyError, TypeError):
                pass
            if time.monotonic() > deadline:
                break
            time.sleep(0.25)
        results.append(summarize(resp))
        if s["save"] and resp["status"] < 300:
            doc = json.loads(resp["body"])
            for name, pointer in s["save"].items():
                node: Any = doc
                for part in pointer.split("/"):
                    node = node[int(part)] if isinstance(node, list) else node[part]
                variables[name] = node
    return results


def main() -> int:
    run = secrets.token_hex(3)
    work = SERVICE_DIR / "runtime-data" / f"compare-{run}"
    work.mkdir(parents=True)
    procs: list[subprocess.Popen[bytes]] = []
    handles = []
    try:
        with PostGIS() as server:
            binaries = build(work)
            flags = subprocess.CREATE_NEW_PROCESS_GROUP if os.name == "nt" else 0  # type: ignore[attr-defined]
            stacks: dict[str, Stack] = {}
            for backend in ("python", "go"):
                url = server.new_database()
                port = free_port()
                env = {
                    **os.environ, "SITEWATCH_PLANET_MODE": "fake", "SITEWATCH_ARTIFACT_DIR": str(work / f"{backend}-art"),
                    "SITEWATCH_WORKER_POLL_INTERVAL_SECONDS": "0.25",
                }  # fmt: skip
                if backend == "python":
                    env |= {"SITEWATCH_DATABASE_URL": url.replace("postgres://", "postgresql://"),
                            "SITEWATCH_API_HOST": "127.0.0.1", "SITEWATCH_API_PORT": str(port)}  # fmt: skip
                    commands = [[sys.executable, "-m", "sitewatch", c] for c in ("api", "worker")]
                    cwd = PY_DIR
                else:
                    env |= {"SITEWATCH_DATABASE_URL": url, "SITEWATCH_API_ADDR": f"127.0.0.1:{port}"}
                    commands = [[str(binaries["api"])], [str(binaries["worker"])]]
                    cwd = SERVICE_DIR
                mine = []
                for command in commands:
                    log = (work / f"{backend}-{len(procs)}.log").open("wb")
                    handles.append(log)
                    proc = subprocess.Popen(command, cwd=cwd, env=env, creationflags=flags, stdout=log, stderr=subprocess.STDOUT)  # noqa: S603
                    procs.append(proc)
                    mine.append(proc)
                wait_ready(f"http://127.0.0.1:{port}", mine)
                stacks[backend] = Stack(backend, f"http://127.0.0.1:{port}")
            steps = build_steps(run)
            py = exec_steps(stacks["python"], steps, ZERO)
            go = exec_steps(stacks["go"], steps, ZERO)
    finally:
        for proc in procs:
            if proc.poll() is None:
                try:
                    proc.send_signal(signal.CTRL_BREAK_EVENT if os.name == "nt" else signal.SIGTERM)
                    proc.wait(timeout=30)
                except (subprocess.TimeoutExpired, OSError):
                    proc.kill()
        for handle in handles:
            handle.close()
        shutil.rmtree(work, ignore_errors=True)

    differences = 0
    for s, a, b in zip(steps, py, go, strict=True):
        if a != b:
            differences += 1
            print(f"\nDIFF  {s['name']}   ({s['method']} {s['path']})")
            for label, result in (("python", a), ("go    ", b)):
                print(f"  {label}: {json.dumps(result, ensure_ascii=False)[:600]}")
    print(f"\n{len(steps)} steps compared, {differences} differ")
    return differences


if __name__ == "__main__":
    raise SystemExit(main())
