"""Mock tests for the probe: request construction, redaction and failure categories.

Everything talks to a local loopback fake server; no Planet endpoint is contacted.
Run: python -m unittest discover -s tools/probe -p "test_*.py"
"""

from __future__ import annotations

import contextlib
import io
import json
import struct
import tempfile
import threading
import time
import unittest
import urllib.parse
import zlib
from collections.abc import Callable
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path

import planet_probe as probe

FAKE_SECRET = "FAKE-CLIENT-SECRET-0123456789"  # noqa: S105 (synthetic test value)
FAKE_TOKEN = "FAKE.ACCESS.TOKEN-abcdef"  # noqa: S105 (synthetic test value)
PNG = probe.PNG_MAGIC + b"fake-image-bytes"
REPO_ROOT = Path(__file__).resolve().parents[2]


class FakeServer:
    def __init__(self) -> None:
        self.requests: list[dict[str, object]] = []
        self.behavior: dict[str, object] = {}
        outer = self

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, *args: object) -> None:
                pass

            def do_POST(self) -> None:  # noqa: N802
                body = self.rfile.read(int(self.headers.get("Content-Length", 0)))
                outer.requests.append(
                    {"path": self.path, "headers": dict(self.headers), "body": body}
                )
                key = {
                    probe.TOKEN_PATH: "token",
                    probe.CATALOG_PATH: "search",
                    probe.PROCESS_PATH: "process",
                }[self.path]
                override = outer.behavior.get(key)
                required_accept = {
                    "search": "application/geo+json",
                    "process": "image/png",
                }.get(key)
                if required_accept and self.headers.get("Accept") != required_accept:
                    # Mirrors the real service rejecting a wrong Accept header.
                    self.send_response(406)
                    self.end_headers()
                    return
                if isinstance(override, int):
                    # Echo the secret in the body to prove error bodies are never surfaced.
                    self.send_response(override)
                    if override in (301, 302):
                        self.send_header("Location", "http://127.0.0.1:9/elsewhere")
                    self.end_headers()
                    self.wfile.write(f"{FAKE_SECRET} {FAKE_TOKEN}".encode())
                    return
                if override == "slow":
                    time.sleep(1.0)
                payloads = {
                    "token": (
                        json.dumps({"access_token": FAKE_TOKEN}).encode(),
                        "application/json",
                    ),
                    "search": (
                        json.dumps(
                            {
                                "features": [
                                    {
                                        "id": "a",
                                        "properties": {"datetime": "2022-06-01T18:00:00Z"},
                                    },
                                    {
                                        "id": "b",
                                        "properties": {"datetime": "2022-09-10T18:00:00Z"},
                                    },
                                ]
                            }
                        ).encode(),
                        "application/json",
                    ),
                    "process": (PNG, "image/png"),
                }
                if override == "empty":
                    payloads["search"] = (b'{"features": []}', "application/json")
                if callable(override):
                    result = override(json.loads(body))
                    if isinstance(result, int):
                        self.send_response(result)
                        self.end_headers()
                        return
                    payloads[key] = (
                        result if isinstance(result, bytes) else json.dumps(result).encode(),
                        "image/png" if isinstance(result, bytes) else "application/json",
                    )
                data, ctype = payloads[key]
                self.send_response(200)
                self.send_header("Content-Type", ctype)
                self.end_headers()
                self.wfile.write(data)

        class QuietServer(HTTPServer):
            def handle_error(self, request: object, client_address: object) -> None:
                pass  # clients abort on purpose in the timeout test

        self.httpd = QuietServer(("127.0.0.1", 0), Handler)
        self.base = f"http://127.0.0.1:{self.httpd.server_port}"
        self.thread = threading.Thread(target=self.httpd.serve_forever, daemon=True)

    def __enter__(self) -> FakeServer:
        self.thread.start()
        return self

    def __exit__(self, *exc: object) -> None:
        self.httpd.shutdown()
        self.httpd.server_close()

    def endpoints(self) -> probe.Endpoints:
        return probe.Endpoints(
            token=self.base + probe.TOKEN_PATH,
            catalog=self.base + probe.CATALOG_PATH,
            process=self.base + probe.PROCESS_PATH,
        )


def make_config(**overrides: object) -> probe.ProbeConfig:
    values: dict[str, object] = {
        "collection_id": "byoc-00000000-0000-0000-0000-000000000000",
        "collection_name": "Fake collection",
        "bbox": (-116.545, 46.575, -116.535, 46.585),
        "interval_from": "2022-05-01T00:00:00Z",
        "interval_to": "2023-04-30T23:59:59Z",
    }
    values.update(overrides)
    return probe.ProbeConfig(**values)  # type: ignore[arg-type]


CREDS = probe.Credentials("fake-client-id", probe.Secret(FAKE_SECRET))


def run(
    server: FakeServer, cfg: probe.ProbeConfig | None = None, **http_kwargs: object
) -> probe.Report:
    http = probe.Http(frozenset({"127.0.0.1"}), allow_insecure_loopback=True, **http_kwargs)  # type: ignore[arg-type]
    return probe.run_probe(
        cfg or make_config(), CREDS, http, server.endpoints(), repo_root=REPO_ROOT
    )


class RequestConstructionTests(unittest.TestCase):
    def test_full_run_builds_expected_requests_and_succeeds(self) -> None:
        with FakeServer() as server, tempfile.TemporaryDirectory() as out:
            report = run(server, make_config(output_dir=Path(out)))
            self.assertEqual(report.fields["Safe failure category, if any"], "none")
            self.assertEqual(
                report.fields["Two usable acquisition dates"], "2022-06-01, 2022-09-10"
            )
            self.assertTrue(
                (Path(out) / "probe-render.png").read_bytes().startswith(probe.PNG_MAGIC)
            )

            token_req, search_req, process_req = server.requests
            form = urllib.parse.parse_qs(token_req["body"].decode())  # type: ignore[union-attr]
            self.assertEqual(form["grant_type"], ["client_credentials"])
            self.assertEqual(form["client_secret"], [FAKE_SECRET])
            self.assertNotIn("Authorization", token_req["headers"])  # type: ignore[operator]
            self.assertNotIn(FAKE_SECRET, str(token_req["path"]))

            search = json.loads(search_req["body"])  # type: ignore[arg-type]
            self.assertEqual(search["collections"], ["byoc-00000000-0000-0000-0000-000000000000"])
            self.assertEqual(search["datetime"], "2022-05-01T00:00:00Z/2023-04-30T23:59:59Z")
            self.assertLessEqual(search["limit"], 10)
            self.assertEqual(search_req["headers"]["Authorization"], f"Bearer {FAKE_TOKEN}")  # type: ignore[index]
            self.assertEqual(search_req["headers"]["Accept"], "application/geo+json")  # type: ignore[index]
            self.assertEqual(process_req["headers"]["Accept"], "image/png")  # type: ignore[index]
            self.assertNotIn(FAKE_SECRET, search_req["body"].decode())  # type: ignore[union-attr]

            process = json.loads(process_req["body"])  # type: ignore[arg-type]
            self.assertEqual(
                process["input"]["bounds"]["properties"]["crs"],
                "http://www.opengis.net/def/crs/EPSG/0/4326",
            )
            self.assertEqual(
                process["input"]["data"][0]["type"],
                "byoc-00000000-0000-0000-0000-000000000000",
            )
            self.assertEqual(process["output"]["width"], 256)
            self.assertEqual(
                process["input"]["data"][0]["dataFilter"]["timeRange"]["from"],
                "2022-06-01T00:00:00Z",
            )

    def test_report_never_contains_secret_or_token(self) -> None:
        with FakeServer() as server:
            text = probe.format_report(run(server))
        self.assertNotIn(FAKE_SECRET, text)
        self.assertNotIn(FAKE_TOKEN, text)

    def test_secret_wrapper_redacts_repr_and_str(self) -> None:
        self.assertNotIn(FAKE_SECRET, repr(CREDS) + str(CREDS.client_secret))


class FailureCategoryTests(unittest.TestCase):
    def category(self, **behavior: object) -> str:
        with FakeServer() as server:
            server.behavior = dict(behavior)
            report = run(server)
            text = probe.format_report(report)
        self.assertNotIn(FAKE_SECRET, text)  # server echoes the secret in error bodies
        self.assertNotIn(FAKE_TOKEN, text)
        return report.fields["Safe failure category, if any"].split(":")[0]

    def test_token_denied_is_authentication(self) -> None:
        self.assertEqual(self.category(token=401), "authentication")

    def test_search_forbidden_is_entitlement(self) -> None:
        self.assertEqual(self.category(search=403), "entitlement")

    def test_rate_limit_and_credits_are_quota(self) -> None:
        self.assertEqual(self.category(search=429), "quota")
        self.assertEqual(self.category(process=402), "quota")

    def test_empty_results_are_no_data(self) -> None:
        self.assertEqual(self.category(search="empty"), "no data")

    def test_unsupported_collection_is_invalid_request(self) -> None:
        self.assertEqual(self.category(search=404), "invalid request")

    def test_timeout_is_reported(self) -> None:
        with FakeServer() as server:
            server.behavior = {"search": "slow"}
            report = run(server, timeout=0.2)
        self.assertTrue(report.fields["Safe failure category, if any"].startswith("timeout"))

    def test_redirects_are_not_followed(self) -> None:
        with FakeServer() as server:
            server.behavior = {"token": 302}
            report = run(server)
            self.assertEqual(len(server.requests), 1)
        self.assertTrue(report.fields["Safe failure category, if any"].startswith("authentication"))


class GuardTests(unittest.TestCase):
    def test_rejects_invalid_geometry(self) -> None:
        for bbox in [(1, 1, 0, 0), (-200, 0, 0, 1), (0, 0, 1, 1)]:
            with self.subTest(bbox=bbox), self.assertRaises(probe.ProbeError):
                probe.validate_config(make_config(bbox=bbox))

    def test_rejects_oversized_image(self) -> None:
        with self.assertRaises(probe.ProbeError):
            probe.validate_config(make_config(image_pixels=1024))

    def test_rejects_unofficial_host(self) -> None:
        with self.assertRaises(probe.ProbeError):
            probe.validate_config(make_config(deployment_host="example.com"))

    def test_http_client_rejects_plain_http_and_unlisted_hosts(self) -> None:
        http = probe.Http()
        for url in [
            "http://services.sentinel-hub.com/x",
            "https://evil.example/x",
            "https://user:pw@services.sentinel-hub.com/x",
        ]:
            with self.subTest(url=url), self.assertRaises(probe.ProbeError):
                http.check_url(url)
        self.assertEqual(http.request_count, 0)

    def test_request_cap_is_enforced(self) -> None:
        with FakeServer() as server:
            http = probe.Http(
                frozenset({"127.0.0.1"}), allow_insecure_loopback=True, max_requests=1
            )
            http.post(server.endpoints().token, b"", {})
            with self.assertRaises(probe.ProbeError):
                http.post(server.endpoints().token, b"", {})

    def test_credentials_inside_repository_are_refused(self) -> None:
        with tempfile.NamedTemporaryFile("w", dir=REPO_ROOT, suffix=".json", delete=False) as f:
            f.write(json.dumps({"client_id": "x", "client_secret": "y"}))
        try:
            with self.assertRaises(probe.ProbeError):
                probe.load_credentials(Path(f.name), REPO_ROOT)
        finally:
            Path(f.name).unlink()

    def test_malformed_credentials_error_does_not_echo_contents(self) -> None:
        with tempfile.TemporaryDirectory() as d:
            path = Path(d) / "creds.json"
            path.write_text(f'{{"client_secret": "{FAKE_SECRET}"')  # truncated JSON
            with self.assertRaises(probe.ProbeError) as ctx:
                probe.load_credentials(path, REPO_ROOT)
        self.assertNotIn(FAKE_SECRET, str(ctx.exception))

    def test_credentials_outside_repository_load(self) -> None:
        with tempfile.TemporaryDirectory() as d:
            path = Path(d) / "creds.json"
            path.write_text(json.dumps({"client_id": "id", "client_secret": FAKE_SECRET}))
            creds = probe.load_credentials(path, REPO_ROOT)
        self.assertEqual(creds.client_secret.reveal(), FAKE_SECRET)

    def test_output_dir_inside_repository_is_refused(self) -> None:
        with FakeServer() as server, self.assertRaises(probe.ProbeError):
            run(server, make_config(output_dir=REPO_ROOT / "runtime-data" / "probe"))

    def test_dry_run_makes_no_requests(self) -> None:
        with tempfile.TemporaryDirectory() as d:
            cfg_path = Path(d) / "probe.json"
            cfg_path.write_text(
                json.dumps(
                    {
                        "collection_id": "byoc-x",
                        "bbox": [-116.545, 46.575, -116.535, 46.585],
                        "interval_from": "2022-05-01T00:00:00Z",
                        "interval_to": "2022-06-01T00:00:00Z",
                    }
                )
            )
            out = io.StringIO()
            with contextlib.redirect_stdout(out):
                code = probe.main(["--config", str(cfg_path), "--dry-run"])
        self.assertEqual(code, 0)
        self.assertIn("no requests were made", out.getvalue())


def _feature(day: str, cloud: float | None = None) -> dict[str, object]:
    props: dict[str, object] = {"datetime": f"{day}T18:00:00Z"}
    if cloud is not None:
        props["eo:cloud_cover"] = cloud
    return {"id": day, "properties": props}


def run_listing(server: FakeServer, **kwargs: object) -> probe.DateListing:
    http = probe.Http(
        frozenset({"127.0.0.1"}),
        allow_insecure_loopback=True,
        max_requests=probe.MAX_DATE_PAGES + 1,
    )
    return probe.run_date_listing(make_config(), CREDS, http, server.endpoints(), **kwargs)  # type: ignore[arg-type]


class DateListingTests(unittest.TestCase):
    def test_pages_through_results_and_aggregates_days(self) -> None:
        seen: list[dict[str, object]] = []

        def search(body: dict[str, object]) -> dict[str, object]:
            seen.append(body)
            if body.get("next") is None:
                return {
                    "features": [
                        _feature("2022-05-10", 30.0),
                        _feature("2022-05-10", 5.0),
                    ],
                    "context": {"next": 2},
                }
            return {
                "features": [_feature("2022-09-20", 0.0), _feature("2022-12-01")],
                "context": {},
            }

        with FakeServer() as server:
            server.behavior["search"] = search
            listing = run_listing(server)
        self.assertEqual([b.get("next") for b in seen], [None, 2])
        self.assertTrue(all(b["limit"] == probe.PAGE_LIMIT for b in seen))
        self.assertEqual(
            [(d.day, d.scenes, d.best_cloud) for d in listing.days],
            [("2022-05-10", 2, 5.0), ("2022-09-20", 1, 0.0), ("2022-12-01", 1, None)],
        )
        self.assertEqual(listing.report.fields["Listing complete"], "yes")
        self.assertEqual(listing.report.fields["Dates with cloud-cover metadata"], "2 of 3")
        self.assertEqual(listing.report.fields["Safe failure category, if any"], "none")

    def test_string_next_token_is_followed_and_forwarded_unchanged(self) -> None:
        seen: list[object] = []

        def search(body: dict[str, object]) -> dict[str, object]:
            seen.append(body.get("next"))
            if body.get("next") is None:
                return {"features": [_feature("2022-05-10")], "context": {"next": "100"}}
            return {"features": [_feature("2022-09-20")], "context": {"limit": 100}}

        with FakeServer() as server:
            server.behavior["search"] = search
            listing = run_listing(server)
        self.assertEqual(seen, [None, "100"])
        self.assertEqual([d.day for d in listing.days], ["2022-05-10", "2022-09-20"])
        self.assertEqual(listing.report.fields["Listing complete"], "yes")

    def test_full_page_without_next_token_is_not_called_complete(self) -> None:
        def search(body: dict[str, object]) -> dict[str, object]:
            return {"features": [_feature("2023-04-01")] * probe.PAGE_LIMIT, "context": {}}

        with FakeServer() as server:
            server.behavior["search"] = search
            listing = run_listing(server)
        self.assertTrue(listing.report.fields["Listing complete"].startswith("unconfirmed"))
        self.assertEqual(listing.report.fields["Scenes returned"], str(probe.PAGE_LIMIT))

    def test_property_names_are_reported_without_values(self) -> None:
        def search(body: dict[str, object]) -> dict[str, object]:
            feature = _feature("2022-05-10")
            feature["properties"] = {  # type: ignore[index]
                "datetime": "2022-05-10T18:00:00Z",
                "instruments": ["secret-looking-value"],
                "bad name": 1,
            }
            return {"features": [feature]}

        with FakeServer() as server:
            server.behavior["search"] = search
            listing = run_listing(server)
        self.assertEqual(listing.report.fields["Scene property names"], "datetime, instruments")
        self.assertNotIn("secret-looking-value", probe.format_date_listing(listing))

    def test_page_cap_is_reported_as_incomplete(self) -> None:
        def endless(body: dict[str, object]) -> dict[str, object]:
            n = int(body.get("next") or 0)
            return {
                "features": [_feature(f"2022-06-{n % 28 + 1:02d}")],
                "context": {"next": n + 1},
            }

        with FakeServer() as server:
            server.behavior["search"] = endless
            listing = run_listing(server)
            self.assertEqual(len(server.requests), 1 + probe.MAX_DATE_PAGES)
        self.assertIn("no (page cap", listing.report.fields["Listing complete"])

    def test_empty_and_failed_search_are_categorized(self) -> None:
        with FakeServer() as server:
            server.behavior["search"] = "empty"
            empty = run_listing(server)
            server.behavior["search"] = 404
            missing = run_listing(server)
        self.assertTrue(empty.report.fields["Safe failure category, if any"].startswith("no data"))
        self.assertTrue(
            missing.report.fields["Safe failure category, if any"].startswith("invalid request")
        )
        self.assertNotIn(FAKE_SECRET, probe.format_date_listing(missing))

    def test_pair_suggestions_respect_separation_and_cloud(self) -> None:
        days = [
            probe.DayStats("2022-06-01", 1, 2.0),
            probe.DayStats("2022-06-05", 1, 0.0),
            probe.DayStats("2022-07-01", 1, 60.0),
            probe.DayStats("2022-10-01", 1, 3.0),
        ]
        pairs = probe.suggest_pairs(days, min_separation_days=60, max_cloud=20.0)
        self.assertEqual([(a.day, b.day) for a, b in pairs], [("2022-06-01", "2022-10-01")])
        self.assertEqual(probe.suggest_pairs(days, min_separation_days=400, max_cloud=20.0), [])

    def test_pairs_without_cloud_metadata_fall_back_to_separation_only(self) -> None:
        days = [probe.DayStats(d, 1, None) for d in ("2022-05-01", "2022-05-03", "2022-09-01")]
        pairs = probe.suggest_pairs(days, min_separation_days=60, max_cloud=20.0)
        # The near-duplicate (05-01 -> 09-01) is dropped in favour of a distinct suggestion.
        self.assertEqual([(a.day, b.day) for a, b in pairs], [("2022-05-03", "2022-09-01")])

    def test_pairs_only_use_dates_whose_scene_covers_the_whole_box(self) -> None:
        days = [
            probe.DayStats("2022-05-01", 2, None, covering=0),
            probe.DayStats("2022-06-01", 2, None, covering=1),
            probe.DayStats("2022-09-01", 2, None, covering=2),
            probe.DayStats("2022-12-01", 2, None, covering=0),
        ]
        pairs = probe.suggest_pairs(days, min_separation_days=60, max_cloud=20.0)
        self.assertEqual([(a.day, b.day) for a, b in pairs], [("2022-06-01", "2022-09-01")])

    def test_footprint_coverage_of_the_box(self) -> None:
        box = (-116.545, 46.575, -116.535, 46.585)
        ring = [[-117.0, 46.0], [-116.0, 46.0], [-116.0, 47.0], [-117.0, 47.0], [-117.0, 46.0]]
        partial = [
            [-116.54, 46.0],
            [-116.0, 46.0],
            [-116.0, 47.0],
            [-116.54, 47.0],
            [-116.54, 46.0],
        ]
        hole = [[-116.55, 46.57], [-116.53, 46.57], [-116.53, 46.59], [-116.55, 46.59]]
        cases = {
            "inside": ({"type": "Polygon", "coordinates": [ring]}, True),
            "partial": ({"type": "Polygon", "coordinates": [partial]}, False),
            "in a hole": ({"type": "Polygon", "coordinates": [ring, hole]}, False),
            "multipolygon": ({"type": "MultiPolygon", "coordinates": [[partial], [ring]]}, True),
            "not geojson": ("nope", None),
            "unsupported": ({"type": "Point", "coordinates": [0, 0]}, None),
            "malformed": ({"type": "Polygon", "coordinates": [[[1, 2, 3]]]}, None),
        }
        for name, (geometry, expected) in cases.items():
            with self.subTest(name):
                self.assertIs(probe.footprint_covers_bbox(geometry, box), expected)

    def test_listing_counts_covering_scenes_and_hides_uncovered_dates(self) -> None:
        box = make_config().bbox
        covered = {
            "type": "Polygon",
            "coordinates": [
                [
                    [box[0] - 1, box[1] - 1],
                    [box[2] + 1, box[1] - 1],
                    [box[2] + 1, box[3] + 1],
                    [box[0] - 1, box[3] + 1],
                    [box[0] - 1, box[1] - 1],
                ]
            ],
        }
        away = {
            "type": "Polygon",
            "coordinates": [[[10, 10], [11, 10], [11, 11], [10, 11], [10, 10]]],
        }

        def search(body: dict[str, object]) -> dict[str, object]:
            return {
                "features": [
                    {**_feature("2022-05-10"), "geometry": covered},
                    {**_feature("2022-05-10"), "geometry": away},
                    {**_feature("2022-07-01"), "geometry": away},
                ]
            }

        with FakeServer() as server:
            server.behavior["search"] = search
            listing = run_listing(server)
        by_day = {d.day: d.covering for d in listing.days}
        self.assertEqual(by_day, {"2022-05-10": 1, "2022-07-01": 0})
        self.assertEqual(
            listing.report.fields["Dates with a scene covering the whole box"], "1 of 2"
        )
        text = probe.format_date_listing(listing)
        self.assertIn("| 2022-05-10 | 2 | 1 |", text)
        self.assertNotIn("| 2022-07-01 |", text)
        self.assertIn("1 dates omitted", text)


def encode_png(
    width: int, height: int, channels: int, pixel: Callable[[int, int], tuple[int, ...]]
) -> bytes:
    """Test-only encoder that cycles through all five PNG row filters."""
    color = {1: 0, 3: 2, 4: 6}[channels]
    stride = width * channels
    prev = bytearray(stride)
    out = bytearray()
    for y in range(height):
        row = bytearray(v for x in range(width) for v in pixel(x, y))
        ftype = y % 5
        out.append(ftype)
        for i in range(stride):
            left = row[i - channels] if i >= channels else 0
            up = prev[i]
            upleft = prev[i - channels] if i >= channels else 0
            predictor = [0, left, up, (left + up) >> 1, probe._paeth(left, up, upleft)][ftype]
            out.append((row[i] - predictor) & 255)
        prev = row

    def chunk(kind: bytes, body: bytes) -> bytes:
        crc = zlib.crc32(kind + body) & 0xFFFFFFFF
        return struct.pack(">I", len(body)) + kind + body + struct.pack(">I", crc)

    header = struct.pack(">IIBBBBB", width, height, 8, color, 0, 0, 0)
    return (
        probe.PNG_MAGIC
        + chunk(b"IHDR", header)
        + chunk(b"IDAT", zlib.compress(bytes(out)))
        + chunk(b"IEND", b"")
    )


class PngDecodeTests(unittest.TestCase):
    def test_round_trips_every_filter_type_for_rgb_and_rgba(self) -> None:
        def px(x: int, y: int) -> tuple[int, ...]:
            return ((x * 7 + y) & 255, (x * 3 + y * 11) & 255, (x ^ y) & 255, 200)

        for channels in (3, 4):
            image = probe.decode_png(
                encode_png(11, 10, channels, lambda x, y, n=channels: px(x, y)[:n])
            )
            self.assertEqual((image.width, image.height, image.channels), (11, 10, channels))
            for y, row in enumerate(image.rows):
                for x in range(11):
                    self.assertEqual(
                        tuple(row[x * channels : (x + 1) * channels]), px(x, y)[:channels]
                    )

    def test_decodes_a_real_png_from_the_synthetic_fixtures(self) -> None:
        data = (REPO_ROOT / "fixtures" / "planet" / "images" / "scene-0001.png").read_bytes()
        image = probe.decode_png(data)
        self.assertEqual((image.width, image.height, image.channels), (128, 128, 3))
        self.assertLess(probe.blank_percent(image), 50)

    def test_rejects_non_png_truncated_and_oversized_images(self) -> None:
        good = encode_png(4, 4, 3, lambda x, y: (1, 2, 3))
        for bad in (b"not a png", good[:40]):
            with self.assertRaises(probe.ProbeError):
                probe.decode_png(bad)
        big = encode_png(300, 300, 3, lambda x, y: (0, 0, 0))
        with self.assertRaises(probe.ProbeError):
            probe.decode_png(big)

    def test_blank_and_mask_statistics(self) -> None:
        # Left half black/no data, right half valid; cloud flag on a quarter of the valid half.
        image = probe.decode_png(
            encode_png(8, 8, 3, lambda x, y: (0, 0, 0) if x < 4 else (9, 9, 9))
        )
        self.assertEqual(probe.blank_percent(image), 50.0)
        mask = probe.mask_stats(
            probe.decode_png(
                encode_png(
                    8, 8, 3, lambda x, y: (255 if x >= 4 and y < 2 else 0, 255 if x >= 4 else 0, 0)
                )
            )
        )
        self.assertEqual(mask.valid_percent, 50.0)
        self.assertEqual(mask.cloud_percent, 25.0)
        self.assertTrue(mask.binary)
        scaled = probe.decode_png(encode_png(4, 4, 3, lambda x, y: (1, 255, 0)))
        self.assertFalse(probe.mask_stats(scaled).binary)


def run_render_check(
    server: FakeServer, days: list[str], cfg: probe.ProbeConfig | None = None
) -> probe.RenderCheck:
    http = probe.Http(
        frozenset({"127.0.0.1"}), allow_insecure_loopback=True, max_requests=1 + 2 * len(days)
    )
    return probe.run_render_check(
        cfg or make_config(image_pixels=16), CREDS, http, days, server.endpoints(), REPO_ROOT
    )


def textured(x: int, y: int) -> tuple[int, ...]:
    return (40 + (x * 13 + y * 7) % 80, 90 + (x * 5) % 40, 60 + (y * 3) % 30)


class RenderCheckTests(unittest.TestCase):
    @staticmethod
    def _process(body: dict[str, object]) -> bytes:
        script = str(body["evalscript"])
        day = str(body["input"]["data"][0]["dataFilter"]["timeRange"]["from"])[:10]  # type: ignore[index]
        if "cloud" in script:  # mask request
            cloudy = day == "2022-09-27"
            return encode_png(16, 16, 3, lambda x, y: (255 if cloudy and y < 8 else 0, 255, 0))
        if day == "2022-07-19":  # entirely empty render
            return encode_png(16, 16, 3, lambda x, y: (0, 0, 0))
        if day == "2022-08-01":  # featureless haze the cloud band does not flag
            return encode_png(16, 16, 3, lambda x, y: (135 + (x + y) % 2, 140, 138))
        if day == "2022-08-02":  # thick cloud
            return encode_png(16, 16, 3, lambda x, y: (255, 255, 255))
        return encode_png(16, 16, 3, textured)

    def test_flags_haze_and_white_renders_but_not_normal_ones(self) -> None:
        with FakeServer() as server:
            server.behavior["process"] = self._process
            result = run_render_check(server, ["2022-06-14", "2022-08-01", "2022-08-02"])
        clear, hazy, white = result.checks
        self.assertEqual(clear.notes, ())
        self.assertGreater(clear.contrast or 0, probe.LOW_CONTRAST)
        self.assertEqual(hazy.mask.cloud_percent, 0.0)  # type: ignore[union-attr]
        self.assertTrue(hazy.notes[0].startswith("low contrast"))
        self.assertTrue(white.notes[0].startswith("mostly white"))
        self.assertIn("| 2022-08-01 | 0.0 | 100.0 | 0.0 | 0.0", probe.format_render_check(result))

    def test_reports_blank_valid_and_cloud_percentages_and_saves_images(self) -> None:
        with FakeServer() as server, tempfile.TemporaryDirectory() as out:
            server.behavior["process"] = self._process
            result = run_render_check(
                server,
                ["2022-06-14", "2022-07-19", "2022-09-27"],
                make_config(image_pixels=16, output_dir=Path(out)),
            )
            saved = sorted(p.name for p in Path(out).iterdir())
            requests = list(server.requests)
        self.assertEqual(result.report.fields["Safe failure category, if any"], "none")
        self.assertEqual(
            saved,
            [f"probe-render-{d}.png" for d in ("2022-06-14", "2022-07-19", "2022-09-27")],
        )
        clear, empty, cloudy = result.checks
        self.assertEqual(
            (clear.blank, clear.mask.valid_percent, clear.mask.cloud_percent), (0.0, 100.0, 0.0)
        )  # type: ignore[union-attr]
        self.assertEqual(empty.blank, 100.0)
        self.assertIn("mostly blank: no data or black", empty.notes)
        self.assertEqual(cloudy.mask.cloud_percent, 50.0)  # type: ignore[union-attr]
        self.assertEqual(len(requests), 1 + 2 * 3)
        mask_request = json.loads(requests[2]["body"])  # type: ignore[arg-type]
        self.assertEqual(mask_request["evalscript"], probe.MASK_EVALSCRIPT)
        self.assertEqual(mask_request["output"]["responses"][0]["format"]["type"], "image/png")
        text = probe.format_render_check(result)
        self.assertIn("| 2022-09-27 | 0.0 | 100.0 | 50.0 |", text)
        self.assertNotIn(FAKE_SECRET, text)

    def test_missing_quality_band_is_reported_per_date_not_fatal(self) -> None:
        def process(body: dict[str, object]) -> bytes | int:
            if "cloud" in str(body["evalscript"]):
                return 400  # e.g. the collection has no `cloud` band
            return encode_png(16, 16, 3, textured)

        with FakeServer() as server:
            server.behavior["process"] = process
            partial = run_render_check(server, ["2022-06-14"])
            server.behavior["process"] = 400
            failed = run_render_check(server, ["2022-06-14"])
        self.assertEqual(partial.report.fields["Safe failure category, if any"], "none")
        self.assertEqual(partial.checks[0].blank, 0.0)
        self.assertIsNone(partial.checks[0].mask)
        self.assertIn("quality mask unavailable: invalid request", partial.checks[0].notes[0])
        self.assertIsNone(failed.checks[0].blank)
        self.assertIn("true-colour render failed", failed.checks[0].notes[0])
        self.assertNotIn(FAKE_SECRET, probe.format_render_check(failed))

    def test_date_argument_validation_and_output_dir_guard(self) -> None:
        self.assertEqual(
            probe.parse_render_dates("2022-06-14, 2022-06-14,2022-09-27"),
            ["2022-06-14", "2022-09-27"],
        )
        for bad in (
            "",
            "2022-6-1",
            "../x",
            "2022-02-30",
            ",".join(f"2022-06-0{i}" for i in range(1, 6)),
        ):
            with self.assertRaises(probe.ProbeError):
                probe.parse_render_dates(bad)
        with FakeServer() as server, self.assertRaises(probe.ProbeError):
            run_render_check(
                server, ["2022-06-14"], make_config(output_dir=REPO_ROOT / "runtime-data" / "x")
            )


if __name__ == "__main__":
    unittest.main()
