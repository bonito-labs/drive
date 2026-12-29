import os
import secrets
import signal
import subprocess
import sys
import threading
import time
import unittest
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path
from unittest import mock

from support import ROOT, Case

from bonito_drive import NotFound, Unavailable, _files, _http

CHILD = """
import _thread, os, sys, threading
src, what, url, name, folder = sys.argv[1:]
sys.path.insert(0, src)
import bonito_drive
token = sys.stdin.readline().strip()
if os.name == "nt":
    # Send Ctrl-C only to this interpreter, never the test runner's console.
    def interrupt():
        if sys.stdin.readline():
            _thread.interrupt_main()
    threading.Thread(target=interrupt, daemon=True).start()
try:
    with bonito_drive.connect(url, token, name, patience=30, timeout=30) as drive:
        if what == "download":
            drive.download("big", os.path.join(folder, "out"))
        else:
            drive.upload(os.path.join(folder, "big"), "new")
except KeyboardInterrupt:
    print("interrupted", sorted(os.listdir(folder)))
"""


class Interrupts(Case):
    def test_ctrl_c_does_not_wait_for_the_server(self) -> None:
        data = os.urandom(20 << 20)
        self.drive.write("big", data)
        seq = self.drive.info().seq
        local = os.path.join(self.folder(), "big")
        with open(local, "wb") as f:
            f.write(data[::-1])

        for what in ("download", "upload"):
            faults = ("hang", "refuse", "damage") if what == "download" else ("hang", "refuse")
            for fault in faults:
                with self.subTest(what=what, fault=fault):
                    self.interrupt(what, fault, local)
                    self.assertEqual(self.drive.info().seq, seq)

    def interrupt(self, what: str, fault: str, local: str) -> None:
        proxy = self.proxy()
        busy, over = threading.Event(), threading.Event()
        self.addCleanup(over.set)

        def stuck(method: str, path: str) -> str | None:
            if "/blocks/" not in path or path.endswith("/missing"):
                return None
            if fault == "damage" and busy.is_set():
                return "damage"  # one GET is stuck while another has already failed
            busy.set()
            if fault != "refuse":
                over.wait(60)
            return "refuse"

        proxy.fault = stuck
        folder = os.path.dirname(local) if what == "upload" else self.folder()
        dest = Path(folder) / "out"
        if fault == "damage":
            dest.write_bytes(b"original")
        before = sorted(os.listdir(folder))
        src = str(ROOT / "sdk" / "python" / "src")
        env = {"HOME": folder, "BONITO_HOME": folder, "TMPDIR": folder, "TEMP": folder, "TMP": folder}
        if os.name == "nt":
            env["SYSTEMROOT"] = os.environ["SYSTEMROOT"]  # Winsock needs it.
        child = subprocess.Popen(
            [sys.executable, "-I", "-B", "-X", "utf8", "-c", CHILD, src, what, proxy.url, self.name, folder],
            env=env,
            cwd=folder, stdin=subprocess.PIPE, stdout=subprocess.PIPE, encoding="utf-8",
        )
        try:
            assert child.stdin is not None
            child.stdin.write(self.server.token + "\n")
            child.stdin.flush()
            self.assertTrue(busy.wait(30))
            time.sleep(0.3)
            if os.name == "nt":
                child.stdin.write("interrupt\n")
                child.stdin.flush()
            else:
                child.send_signal(signal.SIGINT)
            said, _ = child.communicate(timeout=12)
        finally:
            over.set()
            child.kill()
            child.communicate()
        self.assertEqual(child.returncode, 0)
        self.assertEqual(said, f"interrupted {before}\n")
        if fault == "damage":
            self.assertEqual(dest.read_bytes(), b"original")

    def test_download_does_not_remove_an_existing_temp_file(self) -> None:
        self.drive.write("small", "payload")
        folder = self.folder()
        existing = os.path.join(folder, ".bonito-taken.tmp")
        with open(existing, "wb") as f:
            f.write(b"keep")
        with mock.patch.object(secrets, "token_hex", return_value="taken"):
            with self.assertRaises(FileExistsError):
                self.drive.download("small", os.path.join(folder, "out"))
        with open(existing, "rb") as f:
            self.assertEqual(f.read(), b"keep")


class Connections(Case):
    def test_requests_sent_once_leave_none_behind(self) -> None:
        for i in range(5):
            self.account.revoke_token(self.account.create_token(f"t{i}", self.name).info.id)
        self.assertLessEqual(len(self.account._client._idle), 1)

    def test_refused_one_shot_does_not_enter_the_pool(self) -> None:
        client = self.drive._client
        before = client._idle.copy()
        with self.assertRaises(NotFound):
            client.json("GET", self.drive._at + "/stat", {"path": "missing"}, repeatable=False)
        self.assertEqual(client._idle, before)

    def test_reused_socket_is_released_on_failure_and_success(self) -> None:
        proxy = self.proxy()
        drive = self.connect(proxy.url, patience=0)
        client = drive._client
        pooled, = client._idle
        group = _http.Group()

        def request(_: int) -> None:
            drive.info()

        with mock.patch.object(_files, "Group", return_value=group):
            proxy.fault = lambda *_: "refuse"
            with self.assertRaises(Unavailable):
                _files._each(request, [0])
            self.assertIsNone(pooled.sock)
            self.assertFalse(client._idle)
            self.assertFalse(group._busy)
            proxy.fault = lambda *_: None
            _files._each(request, [0])
        self.assertFalse(group._busy)
        pooled, = client._idle
        group.end()
        self.assertEqual(drive.info().id, drive.id)
        self.assertEqual(client._idle, [pooled])


class Workers(unittest.TestCase):
    def test_shutdown_does_not_mask_the_first_worker_failure(self) -> None:
        closing = threading.Event()

        class Pool(ThreadPoolExecutor):
            def shutdown(self, wait: bool = True, *, cancel_futures: bool = False) -> None:
                closing.set()
                super().shutdown(wait=wait, cancel_futures=cancel_futures)

        first = RuntimeError("first failure")

        def work(i: int) -> None:
            if i == 1:
                raise first
            closing.wait(5)
            raise RuntimeError("late failure")

        with mock.patch.object(_files, "ThreadPoolExecutor", Pool):
            with self.assertRaises(RuntimeError) as caught:
                _files._each(work, [0, 1])
        self.assertIs(caught.exception, first)
