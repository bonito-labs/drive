"""Upload regular files without waiting for a FIFO writer."""

from __future__ import annotations

import base64
import os
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from pathlib import Path
from typing import Any, BinaryIO
from unittest.mock import patch

import support

from bonito_drive import Drive, Invalid, _drive
from bonito_drive._files import Source
from bonito_drive._types import DriveInfo, Limits


class Recorder:
    host = "stub"

    def __init__(self) -> None:
        self.bodies: list[dict[str, Any]] = []

    def json(self, method: str, path: str, query: object = None, body: Any = None, **_: object) -> Any:
        self.bodies.append(body)
        entry = {"id": "e", "parent": "", "name": "a", "path": "a", "kind": "file", "rev": 1, "size": 0,
                 "mod_time": "2000-01-01T00:00:00Z", "actor": {}}
        return {"seq": 1, "results": [{"outcome": "applied", "entry": entry}]}


def drive() -> tuple[Drive, Recorder]:
    client = Recorder()
    return Drive(client, DriveInfo("d", "d", 0, "", True, Limits())), client  # type: ignore[arg-type]


def next_fd() -> int:
    fd = os.open(os.devnull, os.O_RDONLY)
    os.close(fd)
    return fd


def refuse(path: str, count_fds: bool = True) -> None:
    target, client = drive()
    before = next_fd()
    try:
        target.upload(path, "a")
    except Invalid as error:
        assert "not a regular file" in str(error), error
    else:
        raise AssertionError("not refused")
    assert not client.bodies, client.bodies
    assert not count_fds or next_fd() == before, "leaked a descriptor"


def fifo_child(path: str, writer: bool) -> None:
    thread = threading.Thread(target=lambda: os.close(os.open(path, os.O_WRONLY)), daemon=True)
    before = next_fd()
    if writer:
        thread.start()
        time.sleep(0.2)  # let it block in open
    refuse(path, count_fds=not writer)  # the writer opens a descriptor meanwhile
    if writer:
        reader = os.open(path, os.O_RDONLY | os.O_NONBLOCK)  # releases a writer the refusal did not
        thread.join(5)
        os.close(reader)
        assert not thread.is_alive(), "writer left hanging"
        assert next_fd() == before, "leaked a descriptor"


class UploadPaths(unittest.TestCase):
    def setUp(self) -> None:
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        self.folder = folder.name

    def file(self, name: str, data: bytes, mode: int = 0o600) -> str:
        path = os.path.join(self.folder, name)
        with open(path, "wb") as f:
            f.write(data)
        os.chmod(path, mode)
        return path

    def fifo(self, writer: bool = False, link: bool = False) -> None:
        path = os.path.join(self.folder, "pipe")
        os.mkfifo(path)
        if link:
            os.symlink(path, path + "-link")
            path += "-link"
        paths = [str(support.ROOT / "sdk" / "python" / "src"), os.path.dirname(os.path.abspath(__file__))]
        code = f"import sys; sys.path[:0] = {paths!r}; import test_upload_paths as t; t.fifo_child({path!r}, {writer})"
        env = {**os.environ, "HOME": self.folder}
        child = subprocess.run([sys.executable, "-I", "-B", "-c", code], env=env, capture_output=True, text=True, timeout=10)
        self.assertEqual(child.returncode, 0, child.stderr)

    @unittest.skipUnless(hasattr(os, "mkfifo"), "no named pipes here")
    def test_a_pipe_with_no_writer(self) -> None:
        self.fifo()

    @unittest.skipUnless(hasattr(os, "mkfifo"), "no named pipes here")
    def test_a_pipe_with_a_waiting_writer(self) -> None:
        self.fifo(writer=True)

    @unittest.skipUnless(hasattr(os, "mkfifo"), "no named pipes here")
    def test_a_link_to_a_pipe(self) -> None:
        self.fifo(link=True)

    @unittest.skipUnless(os.name == "posix", "POSIX devices")
    def test_a_device(self) -> None:
        refuse(os.devnull)

    def test_regular_files(self) -> None:
        for data, mode in ((b"", 0o600), (b"\x00\r\n\xff", 0o700)):
            target, client = drive()
            target.upload(self.file(f"f{mode}", data, mode), "a")
            op = client.bodies[0]["ops"][0]
            self.assertEqual(base64.b64decode(op["content"]["inline"]), data)
            self.assertEqual(op["content"]["size"], len(data))
            if os.name == "posix":
                self.assertEqual(op["exec"], mode == 0o700)

    @unittest.skipUnless(os.name == "posix", "POSIX open flags")
    def test_regular_file_is_blocking_before_read(self) -> None:
        def check(file: BinaryIO, size: int) -> Source:
            self.assertTrue(os.get_blocking(file.fileno()))
            return Source(file, size)

        target, _ = drive()
        with patch.object(_drive, "Source", side_effect=check) as source:
            target.upload(self.file("file", b"data"), "a")
        source.assert_called_once()

    def test_regular_file_without_nonblock(self) -> None:
        data = b"\r\n\x1a\xff"
        path = Path(self.file("file", data))
        target, client = drive()
        with patch.object(_drive, "_NONBLOCK", 0, create=True), patch.object(os, "set_blocking", create=True) as change:
            target.upload(path, "a")
        change.assert_not_called()
        self.assertEqual(base64.b64decode(client.bodies[0]["ops"][0]["content"]["inline"]), data)

    def test_a_missing_path_and_a_folder(self) -> None:
        cases: list[tuple[str, type[OSError]]] = [(os.path.join(self.folder, "no"), FileNotFoundError)]
        if os.name == "posix":
            cases.append((self.folder, IsADirectoryError))
        for path, error in cases:
            target, client = drive()
            before = next_fd()
            with self.assertRaises(error):
                target.upload(path, "a")
            self.assertEqual((client.bodies, next_fd()), ([], before))

    def test_write_is_unaffected(self) -> None:
        for data in ("text", b"text"):
            target, client = drive()
            target.write("a", data)
            self.assertEqual(base64.b64decode(client.bodies[0]["ops"][0]["content"]["inline"]), b"text")


if __name__ == "__main__":
    unittest.main()
