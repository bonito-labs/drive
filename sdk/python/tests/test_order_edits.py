"""The same order edits through the real CLI, MCP stdio session and Python SDK."""

from __future__ import annotations

import json
import os
from pathlib import Path
import subprocess
from threading import Timer
from typing import Any

from support import Case, binary

from bonito_drive import BonitoError, Change, Committed, Entry, Unavailable

ORDERS = json.loads(Path(__file__).with_name("order_edits.json").read_bytes())
SAVED = {"cli": 0, "mcp": "ok", "python": "ok"}


class MCP:
    """One session so a change between read and edit is visible to the tool."""

    def __init__(self, proc: subprocess.Popen[str]) -> None:
        assert proc.stdin and proc.stdout
        self.writer, self.reader = proc.stdin, proc.stdout
        self.number = 0
        self.request("initialize", protocolVersion="2025-06-18", capabilities={},
                     clientInfo={"name": "order-test", "version": "1"})
        print('{"jsonrpc":"2.0","method":"notifications/initialized"}', file=self.writer, flush=True)

    def request(self, method: str, **params: Any) -> dict[str, Any]:
        self.number += 1
        request = dict(jsonrpc="2.0", id=self.number, method=method, params=params)
        print(json.dumps(request), file=self.writer, flush=True)
        for line in self.reader:
            reply = json.loads(line)
            if reply.get("id") == self.number:
                if "error" in reply:
                    raise AssertionError(reply["error"])
                result = reply["result"]
                if not isinstance(result, dict):
                    raise AssertionError(result)
                return result
        raise AssertionError(f"MCP ended during {method}")

    def call(self, name: str, **args: Any) -> tuple[str, str]:
        result = self.request("tools/call", name=name, arguments=args)
        text = "".join(part["text"] for part in result["content"])
        return ("error" if result.get("isError") else "ok"), text


class OrderEdits(Case):
    change: Change
    receipt: Committed

    def setUp(self) -> None:
        super().setUp()
        token = self.account.create_token("press", self.name, write=True).secret
        self.env = {k: os.environ[k] for k in ("PATH", "SYSTEMROOT", "TMPDIR", "TEMP", "TMP") if k in os.environ}
        self.env.update(HOME=self.folder(), BONITO_HOME=self.folder(), BONITO_URL=self.server.url,
                        BONITO_DRIVE=self.name, BONITO_TOKEN=token)

    def test_cli(self) -> None:
        self.orders("cli")

    def test_python(self) -> None:
        self.editor = self.connect(token=self.env["BONITO_TOKEN"])
        self.orders("python")

    def test_mcp(self) -> None:
        with subprocess.Popen([binary(), "mcp"], env=self.env, stdin=subprocess.PIPE,
                              stdout=subprocess.PIPE, encoding="utf-8") as proc:
            timeout = Timer(60, proc.kill)
            timeout.start()
            self.addCleanup(timeout.cancel)
            self.mcp = MCP(proc)
            self.orders("mcp")
        self.assertEqual(proc.returncode, 0)

    def cli(self, *args: str, data: str = "") -> subprocess.CompletedProcess[str]:
        return subprocess.run([binary(), *args, "--json"], input=data, env=self.env,
                              capture_output=True, encoding="utf-8", timeout=30)

    def orders(self, client: str) -> None:
        self.assertTrue(ORDERS)
        for name, order in ORDERS.items():
            with self.subTest(order=name):
                path = name + ".txt"
                seed = self.drive.write(path, order["before"]).entry
                if client == "cli":
                    read = self.cli("cat", path)
                    self.assertEqual(read.returncode, 0, read.stderr)
                    data = json.loads(read.stdout)
                    self.assertEqual((data["id"], data["rev"], data["content"]), (seed.id, seed.rev, order["before"]))
                elif client == "mcp":
                    status, text = self.mcp.call("read", path=path)
                    self.assertEqual(status, "ok", text)
                    self.assertIn(f"File ID {seed.id}.", text)
                    self.assertIn(f"rev {seed.rev},", text)
                else:
                    self.assertEqual(self.editor.stat(path), seed)
                    self.assertEqual(self.editor.read_bytes(seed), order["before"].encode())

                current = seed
                if "concurrent" in order:
                    current = self.drive.write(seed, order["concurrent"]).entry
                if "move" in order:
                    current = self.drive.move(seed, order["move"]).entry
                    template = self.drive.write(path, order["before"]).entry
                    self.assertNotEqual(template.id, seed.id)

                self.attempts(client, seed, current, order)
                if "move" in order:
                    self.assertEqual(self.drive.stat(path), template)
                    self.assertEqual(self.drive.read_bytes(path), order["before"].encode())

    def attempts(self, client: str, seen: Entry, current: Entry, order: dict[str, Any]) -> None:
        edits = order["edits"]
        attempts = [(edits, order["expect"], order["after"])]
        if "retry_all" in order:
            attempts.append(([dict(edits[0], all=True)], SAVED, order["retry_all"]))
        if "replay" in order:
            attempts.append((edits, order["replay"], order["after"]))

        for index, (batch, expect, after) in enumerate(attempts):
            seq = self.drive.info().seq
            repeat = index > 0 and "replay" in order
            saved = expect[client] == SAVED[client] and not repeat
            status: int | str
            if client == "cli":
                status, message = self.edit_cli(seen, batch, seq + 1)
            elif client == "mcp":
                status, message = self.edit_mcp(seen, batch, seq + 1)
            else:
                status, message = self.edit_python(seen, batch, seq + 1, "replay" in order, repeat)
            self.assertEqual(status, expect[client], message)
            if status != SAVED[client]:
                reason = expect["reason"]
                self.assertIn(reason[client] if isinstance(reason, dict) else reason, message)

            self.assertEqual(self.drive.info().seq, seq + int(saved))
            latest = self.drive.stat(current.path)
            self.assertEqual((latest.id, latest.rev), (seen.id, seq + 1 if saved else current.rev))
            expected = after[client] if isinstance(after, dict) else after
            self.assertEqual(self.drive.read_bytes(latest), expected.encode())
            current = latest

    def edit_cli(self, seen: Entry, edits: list[dict[str, Any]], rev: int) -> tuple[int, str]:
        if len(edits) == 1:
            edit = edits[0]
            flags = ["--all"] if edit.get("all") else []
            run = self.cli("edit", seen.path, "--file-id", seen.id, "--old", edit["old"], "--new", edit["new"], *flags)
        else:
            batch = [dict(e, path=seen.path, file_id=seen.id) for e in edits]
            run = self.cli("edit", "--json-edits", "-", data=json.dumps(batch))
        if run.returncode:
            self.assertEqual(run.stdout, "")
        else:
            entry = json.loads(run.stdout)["entry"]
            self.assertEqual((entry["id"], entry["rev"]), (seen.id, rev))
        return run.returncode, run.stderr

    def edit_mcp(self, seen: Entry, edits: list[dict[str, Any]], rev: int) -> tuple[str, str]:
        items = [dict(path=seen.path, file_id=seen.id, old_text=e["old"], new_text=e["new"],
                      replace_all=e.get("all", False)) for e in edits]
        if len(items) == 1:
            status, text = self.mcp.call("edit", **items[0])
        else:
            status, text = self.mcp.call("change", changes=[dict(e, action="edit") for e in items])
        if status == "ok":
            count = f" ({len(items)} edits)" if len(items) > 1 else ""
            self.assertEqual(text.splitlines()[0], f"Edited {seen.path}, rev {rev}{count}.")
        return status, text

    def edit_python(self, seen: Entry, edits: list[dict[str, Any]], rev: int,
                    replay: bool, repeat: bool) -> tuple[str, str]:
        try:
            if repeat:
                self.assertEqual(self.change.commit(), self.receipt)
                return "ok", ""
            if replay:
                # Lose the first reply, then resubmit the same change key over the wire.
                proxy = self.proxy()
                editor = self.connect(proxy.url, self.env["BONITO_TOKEN"], patience=0)
                self.change = editor.change()
                for edit in edits:
                    self.change.edit(seen, **edit)
                proxy.fault = lambda m, p: "drop" if p.endswith("/commits") else None
                with self.assertRaises(Unavailable):
                    self.change.commit()
                self.assertEqual(self.drive.info().seq, rev)
                proxy.fault = lambda *_: None
                proxy.seen.clear()
                self.receipt = self.change.commit()
                self.assertEqual(proxy.seen, [("POST", f"/v1/drives/{editor.id}/commits")])
                self.assertEqual(self.receipt.seq, rev)
                written, = self.receipt.results
            elif len(edits) == 1:
                written = self.editor.edit(seen, **edits[0])
            else:
                with self.editor.change() as change:
                    for edit in edits:
                        change.edit(seen, **edit)
                written, = change.commit().results
            self.assertEqual((written.entry.id, written.entry.rev), (seen.id, rev))
        except BonitoError as error:
            return type(error).__name__, error.message
        return "ok", ""
