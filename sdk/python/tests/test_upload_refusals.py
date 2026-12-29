"""Uploads that cannot work say so instead of saving something else."""

from __future__ import annotations

import json
import os
import re
import unittest
from unittest.mock import patch

from support import Case, Server, free_port

import bonito_drive
from bonito_drive import Invalid, NotFound, TooLarge, Unavailable, _drive


class Refusals(Case):
    @unittest.skipUnless(hasattr(os, "mkfifo"), "no named pipes here")
    def test_a_pipe_is_not_saved_as_an_empty_file(self) -> None:
        pipe = os.path.join(self.folder(), "pipe")
        os.mkfifo(pipe)
        reader = os.open(pipe, os.O_RDONLY | os.O_NONBLOCK)
        self.addCleanup(os.close, reader)
        writer = os.open(pipe, os.O_WRONLY | os.O_NONBLOCK)
        self.addCleanup(os.close, writer)
        os.write(writer, b"pending")
        with self.assertRaisesRegex(Invalid, "not a regular file"):
            self.drive.upload(pipe, "a")
        self.assertEqual(os.read(reader, 7), b"pending")
        with self.assertRaises(NotFound):
            self.drive.stat("a")

    def too_large(self, drive: bonito_drive.Drive) -> None:
        # Known before sending, so no connection can lose the answer.
        change, data = drive.change(), bytes(64 << 10)
        for i in range(386):
            change.write(f"many/{i}", data)
        drive.close()  # count from an empty connection pool
        with patch.object(drive._client, "connection", wraps=drive._client.connection) as opened:
            with self.assertRaises(TooLarge) as caught:
                change.commit()
        opened.assert_not_called()
        self.assertEqual(caught.exception.code, "too_large")
        self.assertEqual(caught.exception.message, "That is more than 33554432 bytes, the limit here. Send less at once.")
        self.assertIsNone(change.result)
        self.assertEqual(list(drive.list()), [])

    def test_commit_size_boundary(self) -> None:
        # Exercise the server directly to catch any drift in the SDK limit.
        # JSON whitespace fills the request exactly without making a large file.
        body = b'{"key":"edge","ops":[{"kind":"mkdir","path":"edge"}]}'.ljust(_drive.MAX_COMMIT)
        url = self.drive._at + "/commits"
        send = self.drive._client.send
        before = self.drive.info().seq
        with self.assertRaises(TooLarge):
            send("POST", url, body + b" ", "application/json", writes=True)
        self.assertEqual(self.drive.info().seq, before)
        send("POST", url, body, "application/json", writes=True)
        self.assertEqual(self.drive.stat("edge").kind, "folder")

    def test_the_limit_counts_the_bytes_sent(self) -> None:
        proxy = self.proxy()
        drive = self.connect(proxy.url, patience=0)
        change = drive.change("\u00e9")  # two bytes
        change.mkdir("a")
        size = len(json.dumps({"key": change.key, "message": "\u00e9", "ops": [change._ops[0][0]]}, ensure_ascii=False).encode())
        with patch.object(_drive, "MAX_COMMIT", size - 1):
            with self.assertRaises(TooLarge):
                change.commit()
        proxy.fault = lambda m, p: "drop"  # apply it and lose the answer
        with patch.object(_drive, "MAX_COMMIT", size):
            with self.assertRaisesRegex(Unavailable, "may or may not be saved"):
                change.commit()
            change.mkdir("b")
            with self.assertRaises(TooLarge) as caught:
                change.commit()
        # The first try was saved, so the refusal must not say that nothing was.
        self.assertNotRegex(caught.exception.message, "saved|sent|nothing")
        self.assertEqual([m for m, p in proxy.seen if p.endswith("/commits")], ["POST"])
        self.assertEqual([e.path for e in self.drive.list()], ["a"])

    def test_a_commit_that_is_too_large(self) -> None:
        self.too_large(self.connect())

    def test_a_commit_that_is_too_large_over_tls(self) -> None:
        port = free_port()
        server = Server("--lan", f"127.0.0.1:{port}")
        self.addCleanup(server.remove)
        with open(server.log, encoding="utf-8") as f:
            said = re.search(r"certificate (\S+)", f.read())
        assert said is not None
        account = bonito_drive.connect_account(f"https://127.0.0.1:{port}", server.token, fingerprint=said[1])
        self.addCleanup(account.close)
        account.create_drive("tls")
        self.too_large(account.open("tls"))


if __name__ == "__main__":
    unittest.main()
