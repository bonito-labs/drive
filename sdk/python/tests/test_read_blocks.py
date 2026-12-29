"""A memory read shares only the bytes needed from one manifest."""

from __future__ import annotations

import tracemalloc
import unittest
from unittest.mock import patch

from support import Case
from test_download_blocks import BLOCK, BLOCK_A, BLOCK_B, BLOCK_C, BLOCK_D, BLOCK_E, TAIL, _CountedServer

from bonito_drive import Drive, DriveInfo, Internal, Invalid, Limits, NotFound
from bonito_drive._http import Client


class ReadBlocks(unittest.TestCase):
    server: _CountedServer
    drive: Drive
    data: bytes
    hashes: list[str]

    @classmethod
    def setUpClass(cls) -> None:
        cls.server = _CountedServer()
        cls.drive = Drive(Client(cls.server.url, "tok", "", "", 0, 10), DriveInfo("d", "test", 1, "e", True, Limits()))
        cls.data = cls.server.register("mixed", [BLOCK_A, BLOCK_B, BLOCK_A, BLOCK_C, BLOCK_B, BLOCK_A, TAIL])
        cls.hashes = cls.server.files["mixed"][1]

    @classmethod
    def tearDownClass(cls) -> None:
        cls.drive.close()
        cls.server.close()
        cls.data = b""

    def setUp(self) -> None:
        self.server.reset()

    def check_gets(self, *ranges: tuple[int, int, int]) -> None:
        expected = [(self.hashes[i], f"offset={start}&length={length}") for i, start, length in ranges]
        self.assertEqual(self.server.block_gets, expected)
        self.assertEqual(self.server.body_bytes, sum(length for _, _, length in ranges))
        self.server.reset()

    def test_whole_then_read_again(self) -> None:
        whole = [(0, 0, BLOCK), (1, 0, BLOCK), (3, 0, BLOCK), (6, 0, len(TAIL))]
        self.assertEqual(self.drive.read_bytes("mixed"), self.data)
        self.check_gets(*whole)
        with self.drive.open("mixed") as reader:
            self.assertEqual(reader.read(), self.data)
            self.check_gets(*whole)
            reader.seek(0)
            buf = bytearray(len(self.data))
            self.assertEqual(reader.readinto(buf), len(buf))
            self.assertEqual(buf, self.data)
            self.check_gets(*whole)

    def test_readinto_does_not_retain_all_the_repeated_blocks(self) -> None:
        parts = [BLOCK_A, BLOCK_B, BLOCK_C, BLOCK_D, BLOCK_E] * 2
        self.server.register("twice", parts)
        buf = bytearray(len(parts) * BLOCK)
        with self.drive.open("twice") as reader:
            tracemalloc.start()
            try:
                self.assertEqual(reader.readinto(buf), len(buf))
                _, peak = tracemalloc.get_traced_memory()
            finally:
                tracemalloc.stop()
        self.assertEqual(len(self.server.block_gets), 5)
        self.assertLess(peak, 4 * BLOCK)
        for i, part in enumerate(parts):
            self.assertEqual(memoryview(buf)[i * BLOCK : (i + 1) * BLOCK], part)

    def test_partial_edges_also_needed_in_full(self) -> None:
        start, end = BLOCK - 4097, 5 * BLOCK + 8193
        wanted = self.data[start:end]
        gets = [(0, 0, BLOCK), (1, 0, BLOCK), (3, 0, BLOCK)]
        self.assertEqual(self.drive.read_bytes("mixed", start=start, length=end - start), wanted)
        self.check_gets(*gets)
        with self.drive.open("mixed") as reader:
            reader.seek(start)
            buf = bytearray(len(wanted))
            self.assertEqual(reader.readinto(buf), len(buf))
            self.assertEqual(buf, wanted)
            self.assertEqual(reader.tell(), end)
            self.check_gets(*gets)

    def test_sized_read_with_buffered_prefix_and_unaligned_end(self) -> None:
        end = 5 * BLOCK + 8193
        with self.drive.open("mixed") as reader:
            self.assertEqual(reader.read(3), self.data[:3])
            self.check_gets((0, 0, 65536))
            self.assertEqual(reader.read(end - 3), self.data[3:end])
            self.assertEqual(reader.tell(), end)
            self.check_gets((0, 0, BLOCK), (1, 0, BLOCK), (3, 0, BLOCK))
            self.assertEqual(reader.read(), self.data[end:])

    def test_only_combine_edges_that_cover_the_block(self) -> None:
        for start, prefix in [(37, 37), (37, 101), (BLOCK - 7, 9)]:
            with self.subTest(start=start, prefix=prefix):
                self.server.reset()
                end = 2 * BLOCK + prefix
                self.assertEqual(self.drive.read_bytes("mixed", start=start, length=end - start), self.data[start:end])
                if prefix >= start:
                    self.check_gets((0, 0, BLOCK), (1, 0, BLOCK))
                else:
                    self.check_gets((0, start, BLOCK - start), (1, 0, BLOCK), (2, 0, prefix))

    def test_bounds_do_not_read_other_occurrences(self) -> None:
        self.assertEqual(self.drive.read_bytes("mixed", start=BLOCK - 3, length=5), self.data[BLOCK - 3:BLOCK + 2])
        self.check_gets((0, BLOCK - 3, 3), (1, 0, 2))
        self.assertEqual(self.drive.read_bytes("mixed", start=BLOCK, length=BLOCK), BLOCK_B)
        self.check_gets((1, 0, BLOCK))
        self.assertEqual(self.drive.read_bytes("mixed", start=len(self.data) - 7, length=99), TAIL[-7:])
        self.check_gets((6, len(TAIL) - 7, 7))
        self.assertEqual(self.drive.read_bytes("mixed", start=len(self.data)), b"")
        self.assertEqual(self.drive.read_bytes("mixed", start=2**64, length=13), b"")
        self.assertEqual(self.drive.read_bytes("mixed", start=2, length=0), b"")
        for start, length in [(-1, 0), (0, -1)]:
            with self.assertRaises(Invalid):
                self.drive.read_bytes("mixed", start=start, length=length)
        self.check_gets()

    def test_conflicting_sizes_cannot_borrow_a_verified_block(self) -> None:
        self.server.register_raw("conflict", 2 * BLOCK + 10, self.hashes[:3])
        with self.assertRaises(Internal):
            self.drive.read_bytes("conflict")
        self.check_gets()
        self.assertEqual(self.drive.read_bytes("conflict", length=31), BLOCK_A[:31])
        self.check_gets((0, 0, 31))

    def test_shared_block_checks_type_size_hash_and_refusals(self) -> None:
        for fault, error in [("missing", NotFound), ("short", Internal), ("content_type", Internal), ("damage", Internal)]:
            with self.subTest(fault=fault):
                self.server.reset()
                self.server.faults[self.hashes[0]] = fault
                with self.assertRaises(error):
                    self.drive.read_bytes("mixed", start=5, length=2 * BLOCK + 7)
                self.assertEqual(self.server.block_gets, [(self.hashes[0], f"offset=0&length={BLOCK}")])

    def test_a_changed_output_buffer_cannot_corrupt_a_later_copy(self) -> None:
        buf = bytearray(3 * BLOCK)
        send = self.drive._client.send

        def change(method: str, target: str) -> tuple[bytes, str | None]:
            if self.hashes[1] in target:
                buf[7] ^= 1
            return send(method, target)

        with self.drive.open("mixed") as reader, patch.object(self.drive._client, "send", change):
            self.assertEqual(reader.readinto(buf), len(buf))
        self.assertNotEqual(buf[7], BLOCK_A[7])
        self.assertEqual(buf[2 * BLOCK:], BLOCK_A)

    def test_a_shared_block_does_not_bypass_the_running_hash(self) -> None:
        with self.drive.open("mixed") as reader:
            self.server.faults[self.hashes[0]] = "damage"
            self.assertNotEqual(reader.read1(5), self.data[:5])
            self.server.reset()
            with self.assertRaises(Internal):
                reader.read()
            self.assertEqual(reader.tell(), 5)
            self.check_gets((0, 0, BLOCK))

    def test_retry_rechecks_a_partly_buffered_block_once(self) -> None:
        with self.drive.open("mixed") as reader:
            self.assertEqual(reader.read(3), self.data[:3])
            self.server.faults[self.hashes[1]] = "missing"
            with self.assertRaises(NotFound):
                reader.read()
            self.assertEqual(reader.tell(), 3)
            self.server.reset()
            self.assertEqual(reader.read(), self.data[3:])
            self.check_gets((0, 0, BLOCK), (1, 0, BLOCK), (3, 0, BLOCK), (6, 0, len(TAIL)))

    def test_interrupted_reader_retries_from_its_original_offset(self) -> None:
        with self.drive.open("mixed") as reader:
            reader.seek(17)
            send = self.drive._client.send

            def interrupt(method: str, target: str) -> tuple[bytes, str | None]:
                if self.hashes[1] in target:
                    raise KeyboardInterrupt
                return send(method, target)

            with patch.object(self.drive._client, "send", interrupt), self.assertRaises(KeyboardInterrupt):
                reader.read()
            self.assertEqual(reader.tell(), 17)
            self.check_gets((0, 0, BLOCK))
            self.assertEqual(reader.read(), self.data[17:])
            self.check_gets((0, 0, BLOCK), (1, 0, BLOCK), (3, 0, BLOCK), (6, 0, len(TAIL)))


class ConcurrentWriter(Case):
    def test_one_revision_per_read(self) -> None:
        original = "a" * BLOCK + "b" * BLOCK + "a" * BLOCK
        first = self.drive.write("note", original).entry
        proxy = self.proxy()
        drive = self.connect(proxy.url)

        def replace(method: str, path: str) -> None:
            if method == "GET" and "/blocks/" in path:
                proxy.fault = lambda *_: None
                self.drive.write(first, "new")

        proxy.fault = replace
        self.assertEqual(drive.read_text("note"), original)
        self.assertEqual(sum("/blocks/" in path for _, path in proxy.seen), 2)
        self.assertEqual(drive.read_text("note"), "new")
        self.assertEqual(drive.read_text(first), original)
