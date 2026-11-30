"""Local artifact file store. Keys are application-built relative paths under one root."""

import os
import re
import secrets
from pathlib import Path

MAX_ARTIFACT_BYTES = 5 * 1024 * 1024
_SEGMENT = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$")
_MAX_KEY_SEGMENTS = 8


class StorageError(Exception):
    pass


class ArtifactTooLarge(StorageError):
    pass


def artifact_key(comparison_id: object, attempt: int, role: str) -> str:
    """Attempt-specific, so a retry never rewrites bytes behind an id that was already exposed."""
    return f"comparisons/{comparison_id}/attempt-{attempt}/{role}.png"


class ArtifactStore:
    def __init__(self, root: str | Path) -> None:
        self._root = Path(root).resolve()

    @property
    def root(self) -> Path:
        return self._root

    def _path(self, key: str) -> Path:
        segments = key.split("/")
        if not 1 <= len(segments) <= _MAX_KEY_SEGMENTS or not all(
            _SEGMENT.fullmatch(s) and ".." not in s for s in segments
        ):
            raise StorageError("invalid storage key")
        path = (self._root.joinpath(*segments)).resolve()
        if not path.is_relative_to(self._root) or path == self._root:
            raise StorageError("invalid storage key")
        return path

    def put(self, key: str, data: bytes) -> None:
        if not 1 <= len(data) <= MAX_ARTIFACT_BYTES:
            raise ArtifactTooLarge("artifact must be 1 byte to 5 MiB")
        path = self._path(key)
        temp = path.with_name(f".{path.name}.{secrets.token_hex(4)}.tmp")
        try:
            path.parent.mkdir(parents=True, exist_ok=True)
            temp.write_bytes(data)
            os.replace(temp, path)
        except OSError as err:
            raise StorageError("the artifact could not be written") from err
        finally:
            temp.unlink(missing_ok=True)

    def read(self, key: str) -> bytes:
        path = self._path(key)
        try:
            with path.open("rb") as handle:
                data = handle.read(MAX_ARTIFACT_BYTES + 1)
        except FileNotFoundError:
            raise StorageError("artifact content is missing") from None
        if len(data) > MAX_ARTIFACT_BYTES:
            raise ArtifactTooLarge("artifact exceeds 5 MiB")
        return data

    def delete(self, key: str) -> None:
        path = self._path(key)
        path.unlink(missing_ok=True)
        # Best effort: remove now-empty attempt/comparison directories.
        for parent in (path.parent, path.parent.parent):
            if parent != self._root:
                try:
                    parent.rmdir()
                except OSError:
                    break
