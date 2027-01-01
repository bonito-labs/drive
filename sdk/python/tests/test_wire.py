import contextlib
import errno
import http.client
import http.server
import io
import os
import re
import socket
import textwrap
import threading
import traceback
import unittest
from concurrent.futures import ThreadPoolExecutor, wait
from unittest import mock

import support
from support import Case

import bonito_drive
from bonito_drive import BadName, Forbidden, Invalid, NotFound, Unauthorized, Unavailable
from bonito_drive._types import Entry, parse, parse_time


class Fake:
    """A server that gives every request the same answer and remembers who asked."""

    def __init__(self, test: unittest.TestCase, status: int, headers: dict[str, str], body: bytes = b"") -> None:
        self.tokens: list[str] = []
        fake = self

        class Handler(http.server.BaseHTTPRequestHandler):
            def log_message(self, *_: object) -> None:
                pass

            def do_GET(self) -> None:
                fake.tokens.append(self.headers.get("Authorization", ""))
                self.send_response(status)
                for name, value in headers.items():
                    self.send_header(name, value)
                self.end_headers()
                self.wfile.write(body)

            do_POST = do_GET

        server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.url = f"http://127.0.0.1:{server.server_address[1]}"
        threading.Thread(target=server.serve_forever, args=(0.05,), daemon=True).start()
        test.addCleanup(server.server_close)
        test.addCleanup(server.shutdown)


class Secrets(unittest.TestCase):
    def test_a_redirect_is_not_followed(self) -> None:
        other = Fake(self, 200, {})
        first = Fake(self, 302, {"Location": other.url + "/v1/me"})
        with self.assertRaises(Invalid) as caught:
            bonito_drive.connect_account(first.url, "bon_secret").me()
        self.assertIn("redirects to " + other.url, caught.exception.message)
        self.assertEqual(other.tokens, [])
        self.assertEqual(first.tokens, ["Bearer bon_secret"])

    def test_the_token_is_never_shown(self) -> None:
        account = bonito_drive.connect_account("http://user:bon_secret@127.0.0.1:1", "bon_secret", patience=0)
        for text in (repr(account), repr(account._client)):
            self.assertNotIn("bon_secret", text)
        with self.assertRaises(Unavailable):
            account.me()
        for token in ("bon_secret\nX: y", "bon_secreté"):
            try:
                bonito_drive.connect_account("http://127.0.0.1:1", token).me()
            except Invalid:
                self.assertNotIn("bon_secret", traceback.format_exc())
            else:
                self.fail("accepted")

    def test_the_environment_token_stays_with_its_server(self) -> None:
        with mock.patch.dict(os.environ, {"BONITO_URL": "http://127.0.0.1:1", "BONITO_TOKEN": "bon_secret"}):
            bonito_drive.connect_account()
            with self.assertRaises(Invalid):
                bonito_drive.connect_account("http://127.0.0.1:2")

    def test_bad_addresses(self) -> None:
        for url in ("", "ftp://x", "http://", "http://h:port", "just words"):
            with self.assertRaises(Invalid, msg=url):
                bonito_drive.connect_account(url, "t")
        with self.assertRaises(Invalid):
            bonito_drive.connect_account("http://example.com", "t", fingerprint="a" * 52)


class ProxyConnections(Case):
    def test_busy_local_port_before_commit(self) -> None:
        proxy = self.proxy()
        writer = self.connect(proxy.url, patience=0)
        proxy.seen.clear()
        connect = http.client.HTTPConnection.connect
        busy = True

        def collide_once(connection: http.client.HTTPConnection) -> None:
            nonlocal busy
            if busy and connection.port == self.server.port:
                busy = False
                raise OSError(errno.EADDRINUSE, "local port in use")
            connect(connection)

        with mock.patch.object(http.client.HTTPConnection, "connect", collide_once):
            writer.write("a", "once")
        self.assertFalse(busy)
        self.assertEqual(proxy.seen, [("POST", f"/v1/drives/{writer.id}/commits")])
        self.assertEqual(self.drive.read_text("a"), "once")


class Wire(unittest.TestCase):
    @mock.patch("bonito_drive._http.MAX_REPLY", 4)
    def test_reply_limit_without_content_length(self) -> None:
        for body in (b"abcd", b"abcdef"):
            with self.subTest(body=body):
                server = Fake(self, 200, {}, body)
                account = bonito_drive.connect_account(server.url, "t", patience=0)
                self.addCleanup(account.close)
                if len(body) == 4:
                    self.assertEqual(account._client.send("GET", "/")[0], body)
                else:
                    with self.assertRaises(bonito_drive.TooLarge):
                        account._client.send("GET", "/")
                    with self.assertRaisesRegex(Unavailable, "may have been saved"):
                        account._client.send("POST", "/", writes=True)

    def test_watch_close_does_not_wait_for_the_server(self) -> None:
        info = {"id": "d", "name": "d", "seq": 0, "epoch": "e", "write": True, "limits": {}}
        with socket.socket() as server, ThreadPoolExecutor(1) as pool:
            server.bind(("127.0.0.1", 0))
            server.listen()
            server.settimeout(5)
            account = bonito_drive.connect_account(f"http://127.0.0.1:{server.getsockname()[1]}", "t")
            self.addCleanup(account.close)
            with mock.patch.object(account._client, "json", return_value=info), account.open("d").watch() as watcher:
                pending = pool.submit(next, watcher, None)
                with server.accept()[0] as peer:
                    peer.settimeout(5)
                    with peer.makefile("rb") as request:
                        self.assertIn(b"/events", request.readline())
                    # Keep the stream open even if the client signals shutdown.
                    peer.sendall(b"HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\n\r\n")
                    self.assertFalse(wait([pending], timeout=0.1).done)
                    watcher.close()
                    self.assertIsNone(pending.result(timeout=2))

    def test_times_and_new_fields(self) -> None:
        self.assertEqual(parse_time("2026-01-02T03:04:05.123456789Z").microsecond, 123456)
        self.assertEqual(parse_time("2026-01-02T03:04:05.5+02:00").microsecond, 500000)
        entry = parse(Entry, {
            "id": "e", "parent": "root", "name": "a", "path": "a", "kind": "file", "rev": 1, "size": 0,
            "mod_time": "2026-01-02T03:04:05Z", "actor": {"user": "u", "shoe": 1}, "colour": "red",
        })
        self.assertEqual(entry.actor.user, "u")


class BadInput(Case):
    def test_refusals(self) -> None:
        self.drive.write("a", "a")
        self.drive.mkdir("d")
        for path in ("../x", "a//b", "x\udcff", ""):
            with self.assertRaises((BadName, Invalid), msg=repr(path)):
                self.drive.write(path, "")
        with self.assertRaises(Invalid):
            self.drive.write("b", "\udcff")
        with self.assertRaises(Invalid):
            self.drive.read_bytes("d")
        with self.assertRaises(Invalid):
            self.drive.read_bytes("a", start=-1)
        with self.assertRaises(Invalid):
            list(self.drive.grep("("))
        with self.assertRaises(Invalid):
            self.drive.write("b", "", on_conflict="overwrite")  # type: ignore[arg-type]
        with self.assertRaises(NotFound):
            self.account.open("no such drive")
        with self.assertRaises(NotFound):
            self.account.open("..")
        with self.assertRaises(Unauthorized):
            bonito_drive.connect(self.server.url, "bon_wrong", self.name)
        self.assertEqual([e.path for e in self.drive.list()], ["a", "d"])

    def test_the_only_drive_is_the_default(self) -> None:
        server = support.Server()
        self.addCleanup(server.remove)
        account = bonito_drive.connect_account(server.url, server.token)
        self.addCleanup(account.close)
        for extra in account.drives()[1:]:
            self.fail(f"more than one drive at the start: {extra.name}")
        if not account.drives():
            account.create_drive("only")
        env = {"BONITO_URL": server.url, "BONITO_TOKEN": server.token}
        with mock.patch.dict(os.environ, env):
            name = account.drives()[0].name
            with bonito_drive.connect() as only:
                self.assertEqual(only.name, name)
            account.create_drive("second")
            with self.assertRaises(Invalid):
                bonito_drive.connect()
            with mock.patch.dict(os.environ, {"BONITO_DRIVE": "second"}):
                with bonito_drive.connect() as second:
                    self.assertEqual(second.name, "second")


class Example(Case):
    def test_the_package_docstring_runs(self) -> None:
        self.run_example()

    def test_the_example_leaves_existing_notes_alone(self) -> None:
        hello = self.drive.write("notes/hello.md", "hello from someone else\n").entry
        todo = self.drive.write("notes/todo.md", "someone else's tasks\n").entry
        self.run_example()
        self.assertEqual(self.drive.stat(hello.path), hello)
        self.assertEqual(self.drive.stat(todo.path), todo)

    def run_example(self) -> None:
        assert bonito_drive.__doc__ is not None
        code = textwrap.dedent(bonito_drive.__doc__.split("::\n", 1)[1].split("\nNothing is replaced", 1)[0])
        env = {"BONITO_URL": self.server.url, "BONITO_TOKEN": self.server.token, "BONITO_DRIVE": self.name}
        with mock.patch.dict(os.environ, env), contextlib.redirect_stdout(io.StringIO()) as out:
            exec(code, {})
        self.assertEqual(out.getvalue(), "- ship\n\n")
        archived, = self.drive.list("archive")
        self.assertEqual(self.drive.read_text(archived), "hello, world\n")


class Pinned(unittest.TestCase):
    def test_only_the_pinned_key(self) -> None:
        port = support.free_port()
        server = support.Server("--lan", f"127.0.0.1:{port}")
        self.addCleanup(server.remove)
        with open(server.log, encoding="utf-8") as f:
            said = re.search(r"Shared with the local network at (\S+), certificate (\S+)", f.read())
        assert said is not None
        url, fingerprint = f"https://127.0.0.1:{port}", said[2]
        account = bonito_drive.connect_account(url, server.token, fingerprint=fingerprint)
        self.addCleanup(account.close)
        self.assertEqual(account.me().token.kind, "device")
        with self.assertRaises(Forbidden) as caught:
            bonito_drive.connect_account(url, server.token, fingerprint="a" * 52).me()
        self.assertIn("identity has changed", caught.exception.message)
        with self.assertRaises(Unavailable) as untrusted:
            bonito_drive.connect_account(url, server.token).me()
        self.assertIn("not trusted", untrusted.exception.message)


if __name__ == "__main__":
    unittest.main()
