"""Repeated 4 MiB blocks are fetched once per download with atomic replacement."""

from __future__ import annotations

import contextlib
import hashlib
import http.server
import json
import os
import stat
import sys
import tempfile
import threading
import tracemalloc
import unittest
from pathlib import Path
from unittest import mock
from urllib.parse import parse_qs, urlsplit

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "src"))

from bonito_drive import Drive, DriveInfo, Internal, Limits, NotFound
from bonito_drive._http import Client

BLOCK = 4 << 20


def _pattern(seed: int, size: int = BLOCK) -> bytes:
    chunk = bytes([seed & 0xFF, (seed * 37) & 0xFF, 0x5A, 0xA5]) * 1024
    full, rem = divmod(size, len(chunk))
    return chunk * full + chunk[:rem]


BLOCK_A = _pattern(1)
BLOCK_B = _pattern(2)
BLOCK_C = _pattern(3)
BLOCK_D = _pattern(4)
BLOCK_E = _pattern(5)
TAIL = _pattern(6, 123_456)


class _CountedServer:
    def __init__(self) -> None:
        self.files: dict[str, tuple[dict[str, object], list[str]]] = {}
        self.blocks: dict[str, bytes] = {}
        self.faults: dict[str, str] = {}
        self.lock = threading.Lock()
        self.block_gets: list[tuple[str, str]] = []
        self.body_bytes = 0
        owner = self

        class Handler(http.server.BaseHTTPRequestHandler):
            protocol_version = "HTTP/1.1"

            def log_message(self, *_: object) -> None:
                pass

            def do_GET(self) -> None:
                parts = urlsplit(self.path)
                query = parse_qs(parts.query)
                if parts.path.endswith("/stat"):
                    entry, _ = owner.files[query["path"][0]]
                    self._json(200, entry)
                elif parts.path.endswith("/manifest"):
                    entry_id = query["id"][0]
                    for entry, hashes in owner.files.values():
                        if entry["id"] == entry_id:
                            self._json(200, {"entry": entry, "blocks": hashes})
                            return
                    self._json(404, {"error": {"code": "not_found", "message": "missing"}})
                elif "/blocks/" in parts.path:
                    digest = parts.path.rsplit("/blocks/", 1)[1]
                    fault = owner.faults.get(digest)
                    data = owner.blocks.get(digest)
                    if fault == "missing" or data is None:
                        with owner.lock:
                            owner.block_gets.append((digest, parts.query))
                        self._json(404, {"error": {"code": "not_found", "message": "missing"}})
                        return
                    offset = int(query.get("offset", ["0"])[0])
                    length = int(query.get("length", [str(len(data))])[0])
                    body = data[offset : offset + length]
                    content_type = "application/octet-stream"
                    if fault == "damage" and body:
                        body = bytes([body[0] ^ 1]) + body[1:]
                    elif fault == "short" and len(body) > 1:
                        body = body[:-1]
                    elif fault == "content_type":
                        content_type = "text/plain"
                    with owner.lock:
                        owner.block_gets.append((digest, parts.query))
                        owner.body_bytes += len(body)
                    self.send_response(200)
                    self.send_header("Content-Type", content_type)
                    self.send_header("Content-Length", str(len(body)))
                    self.end_headers()
                    self.wfile.write(body)
                else:
                    self._json(404, {"error": {"code": "not_found", "message": "unknown"}})

            def _json(self, status: int, payload: object) -> None:
                raw = json.dumps(payload).encode()
                self.send_response(status)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(raw)))
                self.end_headers()
                self.wfile.write(raw)

        self.http = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.url = f"http://127.0.0.1:{self.http.server_address[1]}"
        self.thread = threading.Thread(target=self.http.serve_forever, args=(0.05,), daemon=True)
        self.thread.start()

    def register(self, path: str, parts: list[bytes], *, executable: bool = False) -> bytes:
        hashes: list[str] = []
        for data in parts:
            digest = hashlib.sha256(data).hexdigest()
            self.blocks[digest] = data
            hashes.append(digest)
        entry: dict[str, object] = {
            "id": f"id-{path}",
            "parent": "",
            "kind": "file",
            "path": path,
            "name": path,
            "size": sum(len(part) for part in parts),
            "rev": 1,
            "exec": executable,
            "actor": {},
            "mod_time": "2026-01-01T00:00:00Z",
        }
        self.files[path] = (entry, hashes)
        return b"".join(parts)

    def register_raw(self, path: str, size: int, hashes: list[str]) -> None:
        entry: dict[str, object] = {
            "id": f"id-{path}",
            "parent": "",
            "kind": "file",
            "path": path,
            "name": path,
            "size": size,
            "rev": 1,
            "actor": {},
            "mod_time": "2026-01-01T00:00:00Z",
        }
        self.files[path] = (entry, hashes)

    def reset(self) -> None:
        with self.lock:
            self.block_gets.clear()
            self.body_bytes = 0
            self.faults.clear()

    def close(self) -> None:
        self.http.shutdown()
        self.http.server_close()
        self.thread.join(5)


class DownloadBlocks(unittest.TestCase):
    server: _CountedServer
    drive: Drive
    tmp: tempfile.TemporaryDirectory[str]

    @classmethod
    def setUpClass(cls) -> None:
        cls.server = _CountedServer()
        client = Client(cls.server.url, "tok", "", "", 5.0, 10.0)
        cls.drive = Drive(client, DriveInfo("d", "test", 1, "e", True, Limits()))

    @classmethod
    def tearDownClass(cls) -> None:
        cls.drive.close()
        cls.server.close()

    def setUp(self) -> None:
        self.server.reset()
        self.tmp = tempfile.TemporaryDirectory(prefix="bonito-dl-blocks-")
        self.addCleanup(self.tmp.cleanup)

    def _write_prior(self, name: str = "out", data: bytes = b"prior-content") -> tuple[str, int]:
        path = os.path.join(self.tmp.name, name)
        with open(path, "wb") as f:
            f.write(data)
        return path, os.stat(path).st_ino

    def test_negative_size_keeps_destination(self) -> None:
        self.server.register_raw("negative", -1, [])
        dest, _ = self._write_prior()
        with self.assertRaises(Internal):
            self.drive.download("negative", dest)
        self.assertEqual(Path(dest).read_bytes(), b"prior-content")

    def test_repeated_blocks_fetched_once_per_download(self) -> None:
        expected = self.server.register("repeated", [BLOCK_A] * 5, executable=True)
        digest = hashlib.sha256(BLOCK_A).hexdigest()
        dest, prior_ino = self._write_prior()

        entry = self.drive.download("repeated", dest)
        self.assertEqual(entry.size, len(expected))
        self.assertEqual(self.server.block_gets, [(digest, f"offset=0&length={BLOCK}")])
        self.assertEqual(self.server.body_bytes, BLOCK)
        self.assertEqual(os.listdir(self.tmp.name), ["out"])
        st = os.stat(dest)
        self.assertNotEqual(st.st_ino, prior_ino)
        self.assertEqual(st.st_size, len(expected))
        if os.name != "nt":
            self.assertTrue(st.st_mode & 0o100)
        with open(dest, "rb") as f:
            self.assertEqual(f.read(), expected)

        # A second download does not reuse a cache from the first.
        second = os.path.join(self.tmp.name, "out2")
        self.drive.download("repeated", second)
        self.assertEqual(len(self.server.block_gets), 2)
        self.assertEqual(self.server.body_bytes, 2 * BLOCK)

    def test_mixed_blocks_with_short_tail(self) -> None:
        parts = [BLOCK_A, BLOCK_B, BLOCK_A, BLOCK_C, BLOCK_A, TAIL]
        expected = self.server.register("mixed", parts)
        dest = os.path.join(self.tmp.name, "mixed")

        entry = self.drive.download("mixed", dest)
        self.assertEqual(entry.size, len(expected))
        requested = [digest for digest, _ in self.server.block_gets]
        expected_hashes = {hashlib.sha256(part).hexdigest() for part in (BLOCK_A, BLOCK_B, BLOCK_C, TAIL)}
        self.assertEqual(len(requested), 4)
        self.assertEqual(set(requested), expected_hashes)
        self.assertEqual(self.server.body_bytes, 3 * BLOCK + len(TAIL))
        self.assertEqual(os.listdir(self.tmp.name), ["mixed"])
        with open(dest, "rb") as f:
            self.assertEqual(f.read(), expected)

    def test_all_unique_blocks(self) -> None:
        parts = [BLOCK_A, BLOCK_B, BLOCK_C, BLOCK_D, BLOCK_E]
        expected = self.server.register("unique", parts)
        dest = os.path.join(self.tmp.name, "unique")

        entry = self.drive.download("unique", dest)
        self.assertEqual(entry.size, len(expected))
        self.assertEqual(len(self.server.block_gets), 5)
        self.assertEqual(self.server.body_bytes, 5 * BLOCK)
        self.assertEqual(os.listdir(self.tmp.name), ["unique"])
        with open(dest, "rb") as f:
            self.assertEqual(f.read(), expected)

    def test_empty_and_single_short_block(self) -> None:
        self.server.register("empty", [])
        dest, prior_ino = self._write_prior()
        entry = self.drive.download("empty", dest)
        self.assertEqual(entry.size, 0)
        self.assertEqual(self.server.block_gets, [])
        self.assertEqual(self.server.body_bytes, 0)
        self.assertNotEqual(os.stat(dest).st_ino, prior_ino)
        with open(dest, "rb") as f:
            self.assertEqual(f.read(), b"")

        self.server.register("short", [TAIL])
        entry = self.drive.download("short", dest)
        self.assertEqual(entry.size, len(TAIL))
        self.assertEqual(len(self.server.block_gets), 1)
        self.assertEqual(self.server.body_bytes, len(TAIL))
        with open(dest, "rb") as f:
            self.assertEqual(f.read(), TAIL)

    def test_repeated_download_keeps_memory_bounded(self) -> None:
        self.server.register("ten", [BLOCK_A] * 10)
        dest = os.path.join(self.tmp.name, "ten")

        tracemalloc.start()
        try:
            self.drive.download("ten", dest)
            _, peak = tracemalloc.get_traced_memory()
        finally:
            tracemalloc.stop()

        self.assertEqual(len(self.server.block_gets), 1)
        self.assertEqual(self.server.body_bytes, BLOCK)
        self.assertEqual(os.path.getsize(dest), 10 * BLOCK)
        self.assertLess(peak, 4 * BLOCK)

    def test_failed_repeated_and_mixed_downloads_preserve_destination(self) -> None:
        self.server.register("rep_fail", [BLOCK_A] * 3)
        digest_a = hashlib.sha256(BLOCK_A).hexdigest()
        dest, prior_ino = self._write_prior()

        for fault in ("damage", "short", "content_type"):
            with self.subTest(fault=fault):
                self.server.reset()
                self.server.faults[digest_a] = fault
                with self.assertRaises(Internal):
                    self.drive.download("rep_fail", dest)
                self.assertEqual(os.listdir(self.tmp.name), ["out"])
                self.assertEqual(os.stat(dest).st_ino, prior_ino)
                with open(dest, "rb") as f:
                    self.assertEqual(f.read(), b"prior-content")

        self.server.register("mix_fail", [BLOCK_A, BLOCK_A, BLOCK_B, BLOCK_B])
        digest_b = hashlib.sha256(BLOCK_B).hexdigest()
        self.server.reset()
        self.server.faults[digest_b] = "missing"
        with self.assertRaises(NotFound):
            self.drive.download("mix_fail", dest)
        self.assertEqual(os.listdir(self.tmp.name), ["out"])
        self.assertEqual(os.stat(dest).st_ino, prior_ino)
        with open(dest, "rb") as f:
            self.assertEqual(f.read(), b"prior-content")

    def test_conflicting_block_lengths_for_same_hash_refused(self) -> None:
        self.server.register("a_only", [BLOCK_A])
        digest_a = hashlib.sha256(BLOCK_A).hexdigest()
        self.server.register_raw("bad_manifest", BLOCK + 100, [digest_a, digest_a])
        dest, prior_ino = self._write_prior()

        with self.assertRaises(Internal):
            self.drive.download("bad_manifest", dest)
        self.assertEqual(self.server.block_gets, [])
        self.assertEqual(os.listdir(self.tmp.name), ["out"])
        self.assertEqual(os.stat(dest).st_ino, prior_ino)
        with open(dest, "rb") as f:
            self.assertEqual(f.read(), b"prior-content")

    def test_open_or_read_only_destination_can_be_retried(self) -> None:
        if sys.platform != "win32":
            self.skipTest("Windows replacement rules")
        parts = [BLOCK_A, BLOCK_B, BLOCK_A, b"\x1a"]
        expected = self.server.register("résumé 1", parts)
        entry = self.drive.stat("résumé 1")
        folder = Path(self.tmp.name) / "試験 files"
        folder.mkdir()
        dest = folder / "résumé 1.bin"
        for reason in ("open", "read-only"):
            with self.subTest(reason=reason):
                dest.write_bytes(b"original")
                before = dest.stat()
                if reason == "read-only":
                    dest.chmod(stat.S_IREAD)
                try:
                    with dest.open("rb") if reason == "open" else contextlib.nullcontext():
                        with self.assertRaises(PermissionError) as caught:
                            self.drive.download(entry, dest)
                    self.assertEqual(caught.exception.filename2, str(dest))
                    self.assertIn("read-only", str(caught.exception))
                    self.assertEqual(dest.stat().st_ino, before.st_ino)
                    self.assertEqual(dest.stat().st_mtime_ns, before.st_mtime_ns)
                    self.assertEqual(dest.read_bytes(), b"original")
                    self.assertEqual(list(folder.iterdir()), [dest])
                    if reason == "read-only":
                        self.assertTrue(dest.stat().st_file_attributes & stat.FILE_ATTRIBUTE_READONLY)
                finally:
                    if reason == "read-only":
                        dest.chmod(stat.S_IWRITE)

                self.server.reset()
                self.assertEqual(self.drive.download(entry, dest), entry)
                self.assertEqual(dest.read_bytes(), expected)
                self.assertEqual(list(folder.iterdir()), [dest])
                self.assertEqual(len(self.server.block_gets), 3)
                self.assertEqual(self.server.body_bytes, 2 * BLOCK + 1)

    @unittest.skipUnless(os.name == "nt", "Windows readers can prevent deletion")
    def test_held_temp_does_not_hide_a_damaged_block(self) -> None:
        self.server.register("held", [BLOCK_A, BLOCK_A])
        self.server.faults[hashlib.sha256(BLOCK_A).hexdigest()] = "damage"
        dest, prior_ino = self._write_prior()

        def remove_while_open(path: str) -> None:
            with open(path, "rb"):
                os.unlink(path)

        with mock.patch("bonito_drive._files.os.remove", side_effect=remove_while_open):
            with self.assertRaises(Internal) as caught:
                self.drive.download("held", dest)
        temp, = Path(self.tmp.name).glob(".bonito-*.tmp")
        cause = caught.exception.__cause__
        assert isinstance(cause, PermissionError)
        self.assertEqual(cause.filename, str(temp))
        temp.unlink()
        self.assertEqual(os.stat(dest).st_ino, prior_ino)
        self.assertEqual(Path(dest).read_bytes(), b"prior-content")

    def test_temp_file_collision_leaves_both_files_intact(self) -> None:
        self.server.register("rep_collision", [BLOCK_A, BLOCK_A])
        dest, prior_ino = self._write_prior()
        existing_tmp = os.path.join(self.tmp.name, ".bonito-taken.tmp")
        with open(existing_tmp, "wb") as f:
            f.write(b"keep-tmp")

        with mock.patch("bonito_drive._files.secrets.token_hex", return_value="taken"):
            with self.assertRaises(FileExistsError):
                self.drive.download("rep_collision", dest)
        self.assertEqual(os.stat(dest).st_ino, prior_ino)
        with open(dest, "rb") as f:
            self.assertEqual(f.read(), b"prior-content")
        with open(existing_tmp, "rb") as f:
            self.assertEqual(f.read(), b"keep-tmp")

    def test_streaming_reader_preserves_range_behavior(self) -> None:
        expected = self.server.register("stream_rep", [BLOCK_A, BLOCK_A, TAIL])
        with self.drive.open("stream_rep") as reader:
            self.assertEqual(reader.seek(BLOCK - 4), BLOCK - 4)
            self.assertEqual(reader.read(8), expected[BLOCK - 4 : BLOCK + 4])
            self.assertEqual(reader.seek(-10, os.SEEK_END), len(expected) - 10)
            self.assertEqual(reader.read(), expected[-10:])
        self.assertEqual(
            [query for _, query in self.server.block_gets],
            [f"offset={BLOCK - 4}&length=4", "offset=0&length=65532", f"offset={len(TAIL) - 10}&length=10"],
        )
        self.assertEqual(self.server.body_bytes, 65536 + 10)


if __name__ == "__main__":
    unittest.main()
