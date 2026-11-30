"""Tests for the deterministic synthetic fixtures.

Run: python -m unittest discover -s tools/fixtures -p "test_*.py"
"""

from __future__ import annotations

import hashlib
import json
import unittest

import generate_synthetic_images as gen

FIXTURES = gen.FIXTURE_DIR


class FixtureTests(unittest.TestCase):
    def test_generation_is_deterministic(self) -> None:
        first, manifest_a = gen.build()
        second, manifest_b = gen.build()
        self.assertEqual(manifest_a, manifest_b)
        for name in first:
            self.assertEqual(
                gen.decode_png_pixels(first[name]), gen.decode_png_pixels(second[name])
            )

    def test_committed_files_match_generator(self) -> None:
        self.assertEqual(gen.main(["--check"]), 0)

    def test_manifest_hashes_match_committed_images(self) -> None:
        manifest = json.loads((FIXTURES / "manifest.json").read_text(encoding="utf-8"))
        for entry in manifest["images"]:
            pixels = gen.decode_png_pixels((FIXTURES / entry["image"]).read_bytes())
            self.assertEqual(hashlib.sha256(pixels).hexdigest(), entry["pixel_sha256"])

    def test_scenes_are_stable_and_cover_missing_quality_metadata(self) -> None:
        scenes = json.loads((FIXTURES / "scenes.json").read_text(encoding="utf-8"))["scenes"]
        self.assertEqual(len({s["id"] for s in scenes}), len(scenes))
        dates = [s["acquired_at"] for s in scenes]
        self.assertEqual(dates, sorted(dates))
        self.assertTrue(all(d.endswith("Z") for d in dates))
        self.assertIn(None, [s["cloud_cover_percent"] for s in scenes])

    def test_change_is_visible_between_scenes_3_and_4_only_in_structure_region(self) -> None:
        before = gen.scene_pixels(3, None)
        after = gen.scene_pixels(4, None)
        inside = (30, 80)  # within the new-structure rectangle
        outside = (5, 5)

        def pixel(data: bytes, x: int, y: int) -> bytes:
            offset = (y * gen.SIZE + x) * 3
            return data[offset : offset + 3]

        self.assertEqual(pixel(after, *inside), bytes((190, 190, 195)))
        self.assertNotEqual(pixel(before, *inside), pixel(after, *inside))
        self.assertNotEqual(pixel(before, *outside), bytes((190, 190, 195)))

    def test_site_fixtures_declare_valid_and_rejected_cases(self) -> None:
        sites = json.loads((FIXTURES / "sites.json").read_text(encoding="utf-8"))["sites"]
        expected = {s["expected"] for s in sites}
        self.assertEqual(expected, {"valid", "rejected"})
        for site in sites:
            if site["expected"] == "rejected":
                self.assertTrue(site["reason"])


if __name__ == "__main__":
    unittest.main()
