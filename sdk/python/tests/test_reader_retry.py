"""Retries of the last range must check the entire block again."""

import hashlib
import io
import sys
import unittest
from collections.abc import Callable
from pathlib import Path
from unittest.mock import Mock

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "src"))

from bonito_drive import Drive, DriveInfo, FileReader, Internal, Limits


def reader(*pieces: bytes) -> FileReader:
    client = Mock()
    entry = dict(id="f", parent="", kind="file", path="a", name="a", size=6,
                 rev=1, actor={}, mod_time="2026-01-01T00:00:00Z")
    manifest = dict(entry=entry, blocks=[hashlib.sha256(b"abcXYZ").hexdigest()])
    client.json.side_effect = [entry, manifest]
    client.target.side_effect = lambda path: path
    client.send.side_effect = [(piece, "application/octet-stream") for piece in pieces]
    return Drive(client, DriveInfo("d", "test", 1, "e", True, Limits())).open("a")


class ReaderRetry(unittest.TestCase):
    def test_bad_tail_is_withheld_until_repaired(self) -> None:
        with reader(b"abc", b"BAD", b"BAD", b"XYZ") as f:
            self.assertEqual(f.read1(3), b"abc")
            for _ in range(2):
                with self.assertRaises(Internal):
                    f.read1(3)
                self.assertEqual(f.tell(), 3)
            self.assertEqual(f.read1(3), b"XYZ")
            self.assertEqual(f.read1(3), b"")

    def test_good_tail_cannot_repair_a_bad_prefix(self) -> None:
        with reader(b"BAD", b"XYZ", b"XYZ", b"abcXYZ") as f:
            self.assertEqual(f.read1(3), b"BAD")
            for _ in range(2):
                with self.assertRaises(Internal):
                    f.read1(3)
            f.seek(0)
            self.assertEqual(f.read(), b"abcXYZ")


BLOCK = 4 << 20
DATA = b"a\n" * (BLOCK // 2) + b"b\n" * 8


def flaky(*bad: int) -> FileReader:
    """A file of two blocks. The server damages its reply to each request numbered in bad."""
    client = Mock()
    blocks = [DATA[:BLOCK], DATA[BLOCK:]]
    names = [hashlib.sha256(block).hexdigest() for block in blocks]
    entry = dict(id="f", parent="", kind="file", path="a", name="a", size=len(DATA),
                 rev=1, actor={}, mod_time="2026-01-01T00:00:00Z")
    client.json.side_effect = [entry, dict(entry=entry, blocks=names)]
    client.target.side_effect = lambda path: path
    count = [0]

    def send(method: str, target: str) -> tuple[bytes, str]:
        path, query = target.split("?")
        offset, length = (int(part.split("=")[1]) for part in query.split("&"))
        data = blocks[names.index(path.rsplit("/", 1)[1])][offset : offset + length]
        count[0] += 1
        if count[0] in bad:
            data = b"!" + data[1:]
        return data, "application/octet-stream"

    client.send.side_effect = send
    return Drive(client, DriveInfo("d", "test", 1, "e", True, Limits())).open("a")


def into(f: FileReader) -> bytes:
    buffer = bytearray(len(DATA))
    return bytes(buffer[: f.readinto(buffer)])


class ReadAgainAfterAFailure(unittest.TestCase):
    def retry(self, read: Callable[[FileReader], bytes], start: int = 0, bad: int = 2) -> None:
        with flaky(bad) as f:
            self.assertEqual(f.read(start), DATA[:start])
            with self.assertRaises(Internal):
                read(f)
            self.assertEqual(f.tell(), start)
            self.assertEqual(read(f), DATA[start:])

    def test_read(self) -> None:
        self.retry(lambda f: f.read())

    def test_read_a_length(self) -> None:
        self.retry(lambda f: f.read(len(DATA)))

    def test_readinto(self) -> None:
        self.retry(into)

    def test_small_read_then_read(self) -> None:
        for read in (lambda f: f.read(), lambda f: f.read(len(DATA)), into):
            self.retry(read, start=3)

    def test_readlines(self) -> None:
        self.retry(lambda f: b"".join(f.readlines()))

    def test_readline_across_the_buffer(self) -> None:
        with flaky(2) as f:
            f.seek(BLOCK - 1)
            with self.assertRaises(Internal):
                f.readline()
            self.assertEqual(f.tell(), BLOCK - 1)
            self.assertEqual(f.readline(), b"\n")

    def test_the_retried_part_of_a_started_block_is_checked(self) -> None:
        with flaky(2, 3) as f:
            self.assertEqual(f.read(3), DATA[:3])
            for _ in range(2):
                with self.assertRaises(Internal):
                    f.read()
                self.assertEqual(f.tell(), 3)
            self.assertEqual(f.read(), DATA[3:])

    def test_raw_reads_go_back_to_where_they_began(self) -> None:
        for read in (lambda raw: raw.readall(), lambda raw: into(raw)):
            with flaky(3) as f:
                self.assertEqual(f.raw.read(3), DATA[:3])
                with self.assertRaises(Internal):
                    read(f.raw)
                self.assertEqual(f.raw.seek(0, io.SEEK_CUR), 3)
                self.assertEqual(read(f.raw), DATA[3:])
