"""Deterministic synthetic image generator for fixtures/planet (standard library only).

Writes small RGB PNGs plus fixtures/planet/manifest.json. Each image is a flat synthetic
"landscape" with a rectangle that appears from a configured scene onward, so comparisons
have a known, intentional change. This is not satellite imagery.

Determinism contract: pixel bytes are a pure function of the scene definition. The manifest
records the SHA-256 of the raw pixels (not of the PNG file, whose compressed bytes can differ
between zlib builds).

Usage: python tools/fixtures/generate_synthetic_images.py [--check]
"""

from __future__ import annotations

import argparse
import hashlib
import json
import struct
import sys
import zlib
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
FIXTURE_DIR = ROOT / "fixtures" / "planet"
SIZE = 128
CHANGE_FROM_SCENE = 4  # 1-based; scenes at or after this index show the new structure
SEASON_COLORS = [  # base land colour per scene, loosely seasonal
    (96, 128, 72),
    (88, 140, 64),
    (104, 148, 60),
    (120, 144, 68),
    (140, 130, 72),
    (150, 140, 120),
]


def scene_pixels(index: int, cloud_cover: float | None) -> bytes:
    """Return SIZE*SIZE*3 raw RGB bytes for 1-based scene `index`."""
    base = SEASON_COLORS[(index - 1) % len(SEASON_COLORS)]
    state = (index * 2654435761) & 0xFFFFFFFF  # deterministic LCG seed
    pixels = bytearray()
    for y in range(SIZE):
        for x in range(SIZE):
            state = (state * 1664525 + 1013904223) & 0xFFFFFFFF
            noise = (state >> 24) % 9 - 4
            r, g, b = (max(0, min(255, c + noise)) for c in base)
            if 20 <= x < 60 and 70 <= y < 110 and index >= CHANGE_FROM_SCENE:
                r, g, b = 190, 190, 195  # new structure
            if 90 <= x < 100:  # a constant "road" column
                r, g, b = 110, 110, 110
            if cloud_cover is not None and cloud_cover >= 50 and 30 <= y < 90:
                r, g, b = 245, 245, 245  # cloud band for the cloudy scenes
            pixels += bytes((r, g, b))
    return bytes(pixels)


def encode_png(pixels: bytes) -> bytes:
    def chunk(kind: bytes, data: bytes) -> bytes:
        body = kind + data
        return struct.pack(">I", len(data)) + body + struct.pack(">I", zlib.crc32(body))

    rows = b"".join(b"\x00" + pixels[y * SIZE * 3 : (y + 1) * SIZE * 3] for y in range(SIZE))
    header = struct.pack(">IIBBBBB", SIZE, SIZE, 8, 2, 0, 0, 0)
    return (
        b"\x89PNG\r\n\x1a\n"
        + chunk(b"IHDR", header)
        + chunk(b"IDAT", zlib.compress(rows, 9))
        + chunk(b"IEND", b"")
    )


def decode_png_pixels(png: bytes) -> bytes:
    """Decode PNGs written by encode_png (filter type 0 only)."""
    pos, idat = 8, b""
    while pos < len(png):
        (length,) = struct.unpack(">I", png[pos : pos + 4])
        kind = png[pos + 4 : pos + 8]
        if kind == b"IDAT":
            idat += png[pos + 8 : pos + 8 + length]
        pos += 12 + length
    raw = zlib.decompress(idat)
    stride = SIZE * 3 + 1
    return b"".join(raw[y * stride + 1 : (y + 1) * stride] for y in range(SIZE))


def build() -> tuple[dict[str, bytes], dict[str, object]]:
    scenes = json.loads((FIXTURE_DIR / "scenes.json").read_text(encoding="utf-8"))["scenes"]
    images: dict[str, bytes] = {}
    entries = []
    for index, scene in enumerate(scenes, start=1):
        pixels = scene_pixels(index, scene["cloud_cover_percent"])
        images[scene["image"]] = encode_png(pixels)
        entries.append(
            {
                "image": scene["image"],
                "width": SIZE,
                "height": SIZE,
                "media_type": "image/png",
                "pixel_sha256": hashlib.sha256(pixels).hexdigest(),
            }
        )
    manifest: dict[str, object] = {
        "generator": "tools/fixtures/generate_synthetic_images.py",
        "note": "pixel_sha256 hashes raw RGB pixels; PNG bytes may vary across zlib builds.",
        "images": entries,
    }
    return images, manifest


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument(
        "--check", action="store_true", help="verify committed files; write nothing"
    )
    args = parser.parse_args(argv)
    images, manifest = build()
    manifest_text = json.dumps(manifest, indent=2) + "\n"
    manifest_path = FIXTURE_DIR / "manifest.json"
    if args.check:
        problems = []
        if not manifest_path.exists() or manifest_path.read_text(encoding="utf-8") != manifest_text:
            problems.append("manifest.json differs from regenerated manifest")
        for name, png in images.items():
            path = FIXTURE_DIR / name
            if not path.exists():
                problems.append(f"{name} is missing")
            elif decode_png_pixels(path.read_bytes()) != decode_png_pixels(png):
                problems.append(f"{name} pixels differ from regenerated pixels")
        for problem in problems:
            print(problem, file=sys.stderr)
        return 1 if problems else 0
    for name, png in images.items():
        path = FIXTURE_DIR / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_bytes(png)
    manifest_path.write_text(manifest_text, encoding="utf-8", newline="\n")
    print(f"wrote {len(images)} images and manifest.json")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
