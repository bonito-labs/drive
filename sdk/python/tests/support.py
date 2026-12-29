"""A real server per module, and a proxy that can misbehave in front of it."""

from __future__ import annotations

import atexit
import errno
import http.client
import http.server
import json
import os
import pathlib
import shutil
import socket
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from collections.abc import Callable
from contextlib import closing

ROOT = pathlib.Path(__file__).resolve().parents[3]
sys.path.insert(0, str(ROOT / "sdk" / "python" / "src"))
# Whatever the person running the tests is signed in to stays out of them.
for name in ("BONITO_URL", "BONITO_TOKEN", "BONITO_DRIVE", "http_proxy", "HTTP_PROXY"):
    os.environ.pop(name, None)

import bonito_drive  # noqa: E402

QUICK = bool(os.environ.get("BONITO_SDK_QUICK"))


def binary() -> str:
    if not os.environ.get("BONITO_BIN"):
        folder = tempfile.mkdtemp(prefix="bonito-bin-")
        atexit.register(shutil.rmtree, folder, True)
        path = os.path.join(folder, "bonito")
        subprocess.run(["go", "build", "-o", path, "./cmd/bonito"], cwd=ROOT, check=True)
        os.environ["BONITO_BIN"] = path
    return os.environ["BONITO_BIN"]


def free_port() -> int:
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return int(s.getsockname()[1])


class Server:
    def __init__(self, *args: str) -> None:
        self.home = tempfile.mkdtemp(prefix="bonito-sdk-")
        self.port, self.args = free_port(), args
        self.url = f"http://127.0.0.1:{self.port}"
        self.log = os.path.join(self.home, "log")
        self.process: subprocess.Popen[bytes] | None = None
        try:
            self.start()
            with open(os.path.join(self.home, "config.json"), encoding="utf-8") as f:
                self.token = json.load(f)["servers"][0]["token"]
        except BaseException:
            self.remove()
            raise

    def start(self) -> None:
        env = {**os.environ, "HOME": self.home, "BONITO_HOME": self.home}
        with open(self.log, "ab") as log:
            start = log.tell()
            self.process = subprocess.Popen(
                [binary(), "serve", "--listen", f"127.0.0.1:{self.port}", *self.args], env=env, stdout=log, stderr=log
            )
        deadline = time.monotonic() + 30
        while True:
            with open(self.log, "rb") as f:
                f.seek(start)
                said = f.read().decode(errors="replace")
            if "Serving " in said and (not self.args or "certificate " in said):
                return
            if self.process.poll() is not None or time.monotonic() > deadline:
                self.stop()
                raise RuntimeError("the server did not start: " + said)
            time.sleep(0.02)

    def stop(self) -> None:
        if self.process:
            self.process.terminate()
            try:
                self.process.wait(10)
            except subprocess.TimeoutExpired:
                self.process.kill()
                self.process.wait()
            self.process = None

    def remove(self) -> None:
        self.stop()
        shutil.rmtree(self.home, True)


def _connect_upstream(upstream: http.client.HTTPConnection) -> None:
    # Windows can assign a busy local port on loopback. Retry only the
    # connection, before sending any part of a possibly non-repeatable request.
    for attempt in range(3):
        try:
            upstream.connect()
            return
        except OSError as error:
            if error.errno != errno.EADDRINUSE or attempt == 2:
                raise
            time.sleep(0.01)


class Proxy:
    """Forwards to a server. `fault` picks what happens to a request.

    fault(method, path) returns None, "drop" (apply it, then cut the line),
    "503" (apply it, then say unavailable), "refuse" (do not apply, cut the
    line) or "damage" (flip a byte of the reply).
    """

    def __init__(self, server: Server) -> None:
        self.fault: Callable[[str, str], str | None] = lambda method, path: None
        self.seen: list[tuple[str, str]] = []
        proxy = self

        class Handler(http.server.BaseHTTPRequestHandler):
            protocol_version = "HTTP/1.1"

            def log_message(self, *_: object) -> None:
                pass

            def forward(self) -> None:
                body = self.rfile.read(int(self.headers.get("Content-Length", 0)))
                proxy.seen.append((self.command, self.path))
                fault = proxy.fault(self.command, self.path)
                if fault == "refuse":
                    self.close_connection = True
                    return
                with closing(http.client.HTTPConnection("127.0.0.1", server.port, timeout=30)) as upstream:
                    _connect_upstream(upstream)
                    upstream.request(self.command, self.path, body or None, dict(self.headers))
                    response = upstream.getresponse()
                    data, status = response.read(), response.status
                if fault == "drop":
                    self.close_connection = True
                    return
                if fault == "503":
                    status, data = 503, b"busy"
                if fault == "damage":
                    data = bytes([data[0] ^ 1]) + data[1:]
                self.send_response(status)
                self.send_header("Content-Type", response.headers.get("Content-Type", "text/plain"))
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

            do_GET = do_POST = do_PUT = do_DELETE = forward

        self.http = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.url = f"http://127.0.0.1:{self.http.server_address[1]}"
        threading.Thread(target=self.http.serve_forever, args=(0.05,), daemon=True).start()

    def close(self) -> None:
        self.http.shutdown()
        self.http.server_close()


SERVER: Server | None = None


def shared() -> Server:
    global SERVER
    if SERVER is None:
        SERVER = Server()
        atexit.register(SERVER.remove)
    return SERVER


class Case(unittest.TestCase):
    """Each test gets a drive of its own."""

    counter = 0

    def setUp(self) -> None:
        self.server = shared()
        self.account = bonito_drive.connect_account(self.server.url, self.server.token)
        self.addCleanup(self.account.close)
        Case.counter += 1
        self.name = f"t{Case.counter}"
        self.account.create_drive(self.name)
        self.drive = self.account.open(self.name)

    def connect(self, url: str = "", token: str = "", **options: object) -> bonito_drive.Drive:
        drive = bonito_drive.connect(url or self.server.url, token or self.server.token, self.name, **options)  # type: ignore[arg-type]
        self.addCleanup(drive.close)
        return drive

    def proxy(self) -> Proxy:
        proxy = Proxy(self.server)
        self.addCleanup(proxy.close)
        return proxy

    def folder(self) -> str:
        path = tempfile.mkdtemp(prefix="bonito-sdk-files-")
        self.addCleanup(shutil.rmtree, path, True)
        return path
