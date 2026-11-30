from pathlib import Path

import pytest

from sitewatch.storage import (
    MAX_ARTIFACT_BYTES,
    ArtifactStore,
    ArtifactTooLarge,
    StorageError,
    artifact_key,
)


def test_put_read_round_trip_and_keys_include_the_attempt(tmp_path: Path) -> None:
    store = ArtifactStore(tmp_path)
    key = artifact_key("c1", 2, "before")
    assert key == "comparisons/c1/attempt-2/before.png"
    store.put(key, b"\x89PNG-data")
    assert store.read(key) == b"\x89PNG-data"
    assert not list(tmp_path.rglob("*.tmp")), "no temporary files remain"


def test_a_retry_attempt_never_overwrites_an_earlier_attempts_bytes(tmp_path: Path) -> None:
    store = ArtifactStore(tmp_path)
    store.put(artifact_key("c1", 1, "before"), b"first")
    store.put(artifact_key("c1", 2, "before"), b"second")
    assert store.read(artifact_key("c1", 1, "before")) == b"first"


@pytest.mark.parametrize(
    "key",
    [
        "../escape.png",
        "comparisons/../../escape.png",
        "/etc/passwd",
        "C:/Windows/win.ini",
        "comparisons\\..\\x.png",
        "a//b.png",
        "",
        ".hidden",
        "a/./b.png",
        "x" * 200,
        "/".join(["a"] * 20),
        "name\x00.png",
        "name .png",
    ],
)
def test_path_traversal_and_odd_keys_are_impossible(tmp_path: Path, key: str) -> None:
    store = ArtifactStore(tmp_path / "root")
    with pytest.raises(StorageError):
        store.put(key, b"x")
    with pytest.raises(StorageError):
        store.read(key)
    assert not (tmp_path / "escape.png").exists()


def test_the_size_cap_is_five_mebibytes(tmp_path: Path) -> None:
    store = ArtifactStore(tmp_path)
    store.put("a/exactly.png", b"x" * MAX_ARTIFACT_BYTES)
    with pytest.raises(ArtifactTooLarge):
        store.put("a/over.png", b"x" * (MAX_ARTIFACT_BYTES + 1))
    with pytest.raises(ArtifactTooLarge):
        store.put("a/empty.png", b"")
    assert not (tmp_path / "a" / "over.png").exists()


def test_reading_a_missing_artifact_is_a_storage_error(tmp_path: Path) -> None:
    with pytest.raises(StorageError, match="missing"):
        ArtifactStore(tmp_path).read("a/none.png")


def test_a_file_that_grew_past_the_cap_is_refused_on_read(tmp_path: Path) -> None:
    store = ArtifactStore(tmp_path)
    (tmp_path / "big.png").write_bytes(b"x" * (MAX_ARTIFACT_BYTES + 10))
    with pytest.raises(ArtifactTooLarge):
        store.read("big.png")


def test_delete_removes_the_file_and_empty_directories(tmp_path: Path) -> None:
    store = ArtifactStore(tmp_path)
    key = artifact_key("c1", 1, "after")
    store.put(key, b"x")
    store.delete(key)
    assert not (tmp_path / "comparisons" / "c1").exists()
    store.delete(key)  # deleting twice is harmless


def test_a_symlink_that_leaves_the_root_is_refused(tmp_path: Path) -> None:
    outside = tmp_path / "outside"
    outside.mkdir()
    (outside / "secret.png").write_bytes(b"secret")
    root = tmp_path / "root"
    root.mkdir()
    try:
        (root / "link").symlink_to(outside, target_is_directory=True)
    except OSError:
        pytest.skip("symlinks need privileges on this machine")
    with pytest.raises(StorageError):
        ArtifactStore(root).read("link/secret.png")
