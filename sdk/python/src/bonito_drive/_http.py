"""The connection to one server: pooled, retried, pinned, and never redirected."""

from __future__ import annotations

import base64
import contextlib
import hashlib
import http.client
import json
import os
import random
import re
import socket
import ssl
import threading
import time
from datetime import timezone
from email.utils import parsedate_to_datetime
from typing import Any
from urllib.parse import urlencode, urlsplit

from ._errors import BY_CODE, BadName, BonitoError, Forbidden, Invalid, RateLimited, TooLarge, Unavailable
from ._types import Entry, parse

MAX_REPLY = 256 << 20
_RETRY_STATUS = (429, 502, 503, 504)
_thread = threading.local()


def _retry_after(value: str) -> float:
    value = value.strip()
    if value.isascii() and value.isdecimal():
        digits = value.lstrip("0") or "0"
        return 3600.0 if len(digits) > 4 else min(float(digits), 3600.0)
    # The email parser also accepts trailing junk and non-HTTP time zones.
    if not re.fullmatch(
        r"(?:[A-Za-z]{3}, \d{2} [A-Za-z]{3} \d{4}|[A-Za-z]+, \d{2}-[A-Za-z]{3}-\d{2}) \d{2}:\d{2}:\d{2} GMT"
        r"|[A-Za-z]{3} [A-Za-z]{3} [ \d]\d \d{2}:\d{2}:\d{2} \d{4}", value, re.ASCII
    ):
        return 0.0
    try:
        at = parsedate_to_datetime(value)
        if at.tzinfo is None:  # The obsolete asctime HTTP format is also UTC.
            at = at.replace(tzinfo=timezone.utc)
        return max(0.0, at.timestamp() - time.time())
    except (ValueError, OverflowError, OSError):
        return 0.0


def _der(data: bytes, at: int) -> tuple[int, int]:
    """Where the value of the DER element at `at` starts, and where the element ends."""
    size, start = data[at + 1], at + 2
    if size & 0x80:
        start += size & 0x7F
        size = int.from_bytes(data[at + 2 : start], "big")
    return start, start + size


def key_fingerprint(cert: bytes) -> str:
    """The name Bonito gives a certificate: the hash of its public key, in base32."""
    at = _der(cert, _der(cert, 0)[0])[0]  # into Certificate, then tbsCertificate
    if cert[at] == 0xA0:  # the optional version
        at = _der(cert, at)[1]
    for _ in range(5):  # serial, algorithm, issuer, validity, subject
        at = _der(cert, at)[1]
    digest = hashlib.sha256(cert[at : _der(cert, at)[1]]).digest()
    return base64.b32encode(digest).decode().rstrip("=").lower()


class _Pinned(http.client.HTTPSConnection):
    """HTTPS that accepts one key and nothing else, checked before anything is sent."""

    def __init__(self, host: str, port: int | None, fingerprint: str, timeout: float) -> None:
        context = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT)
        context.check_hostname = False
        context.verify_mode = ssl.CERT_NONE
        context.minimum_version = ssl.TLSVersion.TLSv1_2
        super().__init__(host, port, timeout=timeout, context=context)
        self._fingerprint = fingerprint

    def connect(self) -> None:
        super().connect()
        assert isinstance(self.sock, ssl.SSLSocket)
        cert = self.sock.getpeercert(binary_form=True)
        if not cert or key_fingerprint(cert) != self._fingerprint:
            self.close()
            raise Forbidden("The server's identity has changed, so someone may be in between. Nothing was sent. Ask for a new link.")


def hang_up(sock: socket.socket) -> None:
    """End a connection that another thread may be reading from."""
    with contextlib.suppress(OSError):
        if os.name == "nt":
            # On Windows shutdown does not wake a pending read, and close
            # waits for the HTTP response's file object to be closed.
            socket.close(sock.detach())
        else:
            sock.shutdown(socket.SHUT_RDWR)


class Group:
    """The requests of the threads that joined, which any thread can end."""

    def __init__(self) -> None:
        self.ended = threading.Event()
        self._busy: set[socket.socket] = set()
        self._lock = threading.Lock()

    def join(self) -> None:
        _thread.group = self

    def add(self, sock: socket.socket) -> None:
        with self._lock:
            self._busy.add(sock)
            if self.ended.is_set():
                hang_up(sock)

    def remove(self, sock: socket.socket) -> None:
        with self._lock:
            self._busy.discard(sock)

    def end(self) -> None:
        with self._lock:
            self.ended.set()
            for sock in self._busy:
                hang_up(sock)


class UnexpectedReply(Invalid):
    """A response that is neither a Bonito result nor a Bonito refusal."""


class Client:
    """Requests as one token. Safe to use from several threads."""

    def __init__(self, url: str, token: str, session: str, fingerprint: str, patience: float, timeout: float) -> None:
        try:
            parts = urlsplit(url.rstrip("/"))
            port = parts.port
        except ValueError:
            parts, port = urlsplit(""), None
        if parts.scheme not in ("http", "https") or not parts.hostname:
            raise Invalid("The server address must look like https://host or http://host:port.")
        # http.client quotes a bad header value in its error, which would show the token.
        if not (token.isascii() and token.isprintable()) or (session and not session.isprintable()):
            raise Invalid("The token or session has a line break or control character. Copy it again.")
        if fingerprint and parts.scheme == "http" and parts.hostname not in ("localhost", "127.0.0.1", "::1"):
            raise Invalid("This server has its own certificate, so its address must start with https://.")
        self._secure = parts.scheme == "https"
        self._hostname, self._port = parts.hostname, port
        self._prefix = parts.path
        self.host = parts.netloc.rpartition("@")[2]
        self._token, self._session = token, session
        self._fingerprint = fingerprint
        self.patience, self.timeout = patience, timeout
        self._idle: list[http.client.HTTPConnection] = []
        self._lock = threading.Lock()

    def __repr__(self) -> str:
        return f"<Client {self.host}>"

    def close(self) -> None:
        with self._lock:
            idle, self._idle = self._idle, []
        for connection in idle:
            connection.close()

    def connection(self, timeout: float) -> http.client.HTTPConnection:
        if not self._secure:
            return http.client.HTTPConnection(self._hostname, self._port, timeout=timeout)
        if self._fingerprint:
            return _Pinned(self._hostname, self._port, self._fingerprint, timeout)
        return http.client.HTTPSConnection(self._hostname, self._port, timeout=timeout, context=ssl.create_default_context())

    def headers(self) -> dict[str, str | bytes]:
        headers: dict[str, str | bytes] = {"Authorization": "Bearer " + self._token}
        if self._session:
            headers["Bonito-Session"] = self._session.encode()
        return headers

    def target(self, path: str, query: dict[str, Any] | None = None) -> str:
        """The request target. Empty, zero and false query values are left out."""
        pairs = {k: "true" if v is True else v for k, v in (query or {}).items() if v}
        try:
            return self._prefix + path + ("?" + urlencode(pairs) if pairs else "")
        except UnicodeError:
            raise BadName("That name is not valid Unicode.") from None

    def json(
        self, method: str, path: str, query: dict[str, Any] | None = None, body: Any = None,
        *, repeatable: bool | None = None, writes: bool = False, limit: int = 0,
    ) -> Any:
        data = None
        if body is not None:
            try:
                data = json.dumps(body, ensure_ascii=False).encode()
            except UnicodeError:
                raise BadName("That name or message is not valid Unicode.") from None
            if limit and len(data) > limit:
                raise TooLarge(f"That is more than {limit} bytes, the limit here. Send less at once.")
        reply, content_type = self.send(method, self.target(path, query), data, "application/json", repeatable=repeatable, writes=writes)
        if not reply and content_type is None:
            return None
        try:
            if content_type != "application/json":
                raise ValueError
            return json.loads(reply)
        except ValueError:
            raise self._foreign(200) from None

    def send(
        self, method: str, target: str, body: bytes | None = None, content_type: str = "",
        *, repeatable: bool | None = None, writes: bool = False,
    ) -> tuple[bytes, str | None]:
        """Send, retrying within patience. Returns the reply and its content type.

        repeatable says that sending again is safe even if it arrived. writes
        says that a failure after it arrived must not sound like nothing happened.
        """
        if repeatable is None:
            repeatable = method == "GET"
        headers = self.headers()
        if body is not None:
            headers["Content-Type"] = content_type
        deadline = time.monotonic() + self.patience
        pause, arrived = 0.05, False
        group: Group | None = getattr(_thread, "group", None)
        while True:
            if group is not None and group.ended.is_set():
                raise Unavailable("The transfer was interrupted.")
            # A request that cannot be repeated must not meet a connection the server has since closed.
            connection = None
            if repeatable:
                with self._lock:
                    connection = self._idle.pop() if self._idle else None
            connection = connection or self.connection(self.timeout)
            wait, sent, cut = 0.0, False, False
            sock: socket.socket | None = None
            reuse = False
            error: BonitoError
            try:
                if connection.sock is None:
                    connection.connect()
                sock = connection.sock
                if group is not None and sock is not None:
                    group.add(sock)
                sent = True
                try:
                    connection.request(method, target, body, headers)
                except ConnectionError:
                    cut = True  # a server that refuses early stops reading, but its answer may be here
                response = connection.getresponse()
                reply = response.read(MAX_REPLY + 1)
                if len(reply) > MAX_REPLY:
                    if writes:
                        raise Unavailable("The server reply was too large. The change may have been saved. Check before you try again.")
                    raise TooLarge(f"The server reply exceeds the {MAX_REPLY} byte limit.")
                if response.length:  # read(n) does not raise when the reply is cut short
                    raise http.client.IncompleteRead(reply, response.length)
            except ssl.SSLCertVerificationError:
                raise Unavailable(f"The certificate of {self.host} is not trusted. Check the address and the server's certificate.") from None
            except (OSError, http.client.HTTPException):
                arrived = arrived or sent
                again = repeatable or not sent
                error = Unavailable(f"Cannot reach the Bonito server at {self.host}. Check that it is running and that this computer can connect to it.")
            else:
                reuse = repeatable and not cut and not response.will_close
                status = response.status
                if 200 <= status < 300:
                    return reply, None if status == 204 else response.headers.get_content_type()
                error = self.refusal(status, response.headers, reply)
                again = repeatable and (status in _RETRY_STATUS or isinstance(error, Unavailable))
                if status in _RETRY_STATUS:
                    wait = _retry_after(response.headers.get("Retry-After", ""))
            finally:
                if group is not None and sock is not None:
                    group.remove(sock)
                if reuse and (group is None or not group.ended.is_set()):
                    with self._lock:
                        self._idle.append(connection)
                else:
                    connection.close()
            wait = max(wait, pause / 2 + random.random() * pause / 2)
            pause = min(2 * pause, 2.0)
            if not again or time.monotonic() + wait > deadline:
                if writes and arrived and isinstance(error, (Unavailable, RateLimited)):
                    raise Unavailable(f"Lost the connection to the Bonito server at {self.host}, so the change may or may not be saved. Check before you try again.")
                raise error
            if group is None:
                time.sleep(wait)
            elif group.ended.wait(wait):
                raise error

    def _foreign(self, status: int) -> BonitoError:
        cls = Unavailable if status >= 500 else UnexpectedReply
        return cls(f"{self.host} answered {status}, and not as a Bonito server. Check the server address and any proxy in front of it.")

    def refusal(self, status: int, headers: http.client.HTTPMessage, reply: bytes) -> BonitoError:
        if 300 <= status < 400:
            to = urlsplit(headers.get("Location", ""))
            where = f"{to.scheme}://{to.netloc}" if to.netloc else "another address"
            return Invalid(f"{self.host} redirects to {where}. Use that as the server address if you trust it.")
        try:
            body = json.loads(reply)
            error = body["error"]
            code = str(error["code"])
            current = parse(Entry, error["current"]) if error.get("current") else None
            completed_raw = body.get("completed", 0)
            completed = completed_raw if type(completed_raw) is int and completed_raw >= 0 else 0
            commits_raw = body.get("commits")
            commits = (
                tuple(seq for seq in commits_raw if type(seq) is int and seq > 0)
                if isinstance(commits_raw, list)
                else ()
            )
            return BY_CODE.get(code, BonitoError)(
                str(error.get("message", "")), code=code, current=current, hold=error.get("hold", ""),
                op=error.get("op", 0), blocks=tuple(error.get("blocks") or ()),
                completed=completed, commits=commits,
            )
        except (ValueError, KeyError, TypeError, AttributeError):
            return self._foreign(status)

