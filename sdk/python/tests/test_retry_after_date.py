import unittest
from contextlib import ExitStack
from email.utils import formatdate
from http.client import HTTPMessage
from unittest import mock

import support
from bonito_drive import RateLimited
from bonito_drive._http import Client


class RetryAfterDate(unittest.TestCase):
    def setUp(self) -> None:
        self.client = Client("http://localhost", "token", "", "", patience=5, timeout=10)
        self.addCleanup(self.client.close)
        patches = ExitStack()
        self.addCleanup(patches.close)
        self.connection = mock.Mock()
        patches.enter_context(mock.patch.object(self.client, "connection", return_value=self.connection))
        patches.enter_context(mock.patch("bonito_drive._http.time.time", return_value=1700000000.25))
        self.sleep = patches.enter_context(mock.patch("bonito_drive._http.time.sleep"))

    def respond(self, after: str, status: int = 503) -> None:
        busy = mock.Mock(status=status, length=0, will_close=False, headers=HTTPMessage())
        busy.headers["Retry-After"] = after
        busy.read.return_value = b'{"error":{"code":"rate_limited"}}' if status == 429 else b""
        ok = mock.Mock(status=204, length=0, will_close=True)
        ok.read.return_value = b""
        self.connection.getresponse.side_effect = [busy, ok]

    def test_waits_until_the_http_date(self) -> None:
        self.respond(formatdate(1700000004, usegmt=True))
        self.client.send("GET", "/")
        self.sleep.assert_called_once_with(3.75)
        self.assertEqual(self.connection.request.call_count, 2)

    def test_date_beyond_patience_preserves_the_refusal(self) -> None:
        self.respond(formatdate(1700000010, usegmt=True), status=429)
        with self.assertRaises(RateLimited):
            self.client.send("GET", "/")
        self.sleep.assert_not_called()
        self.connection.request.assert_called_once()

    def test_past_or_invalid_dates_keep_normal_backoff(self) -> None:
        for after in (formatdate(1699999999, usegmt=True), "not a date", formatdate(1700000010, usegmt=True) + " junk"):
            with self.subTest(after=after):
                self.respond(after)
                self.sleep.reset_mock()
                self.client.send("GET", "/")
                self.sleep.assert_called_once()
                delay = self.sleep.call_args.args[0]
                self.assertGreaterEqual(delay, 0.025)
                self.assertLessEqual(delay, 0.05)
