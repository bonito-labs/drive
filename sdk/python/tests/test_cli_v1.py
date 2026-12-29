"""Read minimal v1 requests and saved reviews with the current CLI.

These cases model clients that omit optional fields. The current CLI and
server exercise the v1 protocol and saved JSON, without a database migration.
"""

import base64
import json
import secrets
from typing import Any

from cli_support import CliCase

Record = dict[str, Any]


def put(path: str, data: bytes, base: int = 0, **extra: object) -> Record:
    return {
        "kind": "put", "path": path, "base": base, **extra,
        "content": {"size": len(data), "inline": base64.b64encode(data).decode("ascii")},
    }


class CliCompatibility(CliCase):
    def post(self, endpoint: str, body: Record) -> Record:
        # Submit exactly these fields, even if the SDK would add more.
        return dict(self.drive._client.json("POST", endpoint, body=body, writes=True))

    def commit(self, *ops: Record, **fields: object) -> list[Record]:
        request = {"key": secrets.token_hex(16), "ops": ops, **fields}
        reply = self.post(self.drive._at + "/commits", request)
        self.assertEqual(len(reply["results"]), len(ops))
        for result in reply["results"]:
            self.assertEqual(result["outcome"], "applied")
            self.assertEqual(result["entry"]["rev"], reply["seq"])
        return [result["entry"] for result in reply["results"]]

    def reply(self, *args: str, data: bytes = b"") -> Record:
        return dict(json.loads(self.cli(*args, "--json", data=data)))

    def refused(self, *args: str, code: int = 4, data: bytes = b"") -> str:
        result = self.command(*args, code=code, data=data)
        self.assertEqual(result.stdout, b"")
        return result.stderr.decode("utf-8")

    def test_append_and_replay(self) -> None:
        path, partial = "rows.csv", "partial.csv"
        original = "worker,status\r\nlegacy,café\r\n".encode()
        request = {"key": "seed-rows", "ops": [put(path, original, exec=True), put(partial, b"incomplete")]}
        endpoint = self.drive._at + "/commits"
        seed = self.post(endpoint, request)
        first = seed["results"][0]["entry"]
        expected = original
        batch = "new,雪\r\nnew,done".encode()
        versions = [first["rev"]]
        for flags, data in [((), batch), (("--file-id", first["id"]), batch + b"\n")]:
            entry = self.reply("append", path, *flags, data=data)["entry"]
            self.assertEqual((entry["id"], entry["exec"]), (first["id"], True))
            self.assertGreater(entry["rev"], versions[-1])
            versions.append(entry["rev"])
            expected += batch + b"\n"
            self.assertEqual(self.drive.read_bytes(path), expected)
        self.assertEqual(self.post(endpoint, request), seed)
        self.assertEqual(self.drive.read_bytes(path), expected)
        self.assertEqual(self.drive.read_bytes(path, rev=first["rev"]), original)
        self.assertEqual([e.seq for e in self.drive.history(path)], versions[::-1])
        self.assertIn("newline", self.refused("append", partial, code=1, data=b"more\n"))
        self.assertEqual(self.drive.read_bytes(partial), b"incomplete")

        self.cli("mv", path, "archived.csv")
        self.commit(put(path, expected))
        error = self.refused("append", path, "--file-id", first["id"], data=b"wrong\n")
        self.assertIn("archived.csv", error)
        for name in (path, "archived.csv"):
            self.assertEqual(self.drive.read_bytes(name), expected)

    def test_guard_after_folder_moves(self) -> None:
        old, moved = "current/x.txt", "archive/x.txt"
        first, second = self.commit(put(old, b"original"), put("next/x.txt", b"replacement"))
        self.assertNotEqual(first["id"], second["id"])
        self.assertEqual(first["rev"], second["rev"])
        local = self.local / "read.txt"
        entry = self.reply("get", old, str(local))
        self.assertEqual(local.read_bytes(), b"original")
        guard = ("put", "--base", str(entry["rev"]), "--file-id", entry["id"], "-")

        # Folder moves leave both child revisions unchanged. Only the ID distinguishes them.
        for folder, target in [("current", "archive"), ("next", "current")]:
            parent = self.drive.stat(folder)
            self.commit({"kind": "move", "path": folder, "id": parent.id, "base": parent.rev, "to": target})
        self.assertIn(moved, self.refused(*guard, old, data=b"edited"))
        self.assertEqual(self.drive.read_bytes(moved), b"original")
        saved = self.reply(*guard, moved, data=b"edited")["entry"]
        self.assertEqual(saved["id"], first["id"])
        self.assertEqual(self.drive.stat(old).id, second["id"])
        self.assertEqual(self.drive.read_bytes(moved), b"edited")
        self.assertEqual(self.drive.read_bytes(old), b"replacement")

    def test_metadata_after_rename(self) -> None:
        old, new = "metadata/legacy tool.sh", "metadata/current tool.sh"
        stamp = "2020-02-29T12:34:56Z"
        before, = self.commit(put(old, b"#!/bin/sh\necho legacy\n", exec=True, mod_time=stamp))
        self.assertEqual(self.reply("stat", old), before)
        self.assertEqual((before["exec"], before["mod_time"]), (True, stamp))
        self.cli("mv", old, new)
        after = self.reply("stat", new)
        self.assertEqual(after["path"], new)
        self.assertGreater(after["rev"], before["rev"])
        for field in ("id", "parent", "kind", "cid", "size", "exec", "mod_time"):
            self.assertEqual(after[field], before[field], field)
        self.refused("stat", old, code=3)

    def test_undo_named_session(self) -> None:
        path = "order.txt"
        original = b"copies 10\npaper cotton\nfinish matte\nink blue\n"
        first = original.replace(b"10", b"20")
        second = first.replace(b"20", b"50")
        latest = second.replace(b"blue", b"green")
        seed, = self.commit(put(path, original), session="job-proof")
        a, = self.commit(put(path, first, seed["rev"]), session="job")
        b, = self.commit(put(path, second, a["rev"]), session="job")
        proof, = self.commit(put(path, latest, b["rev"]), session="job-proof")
        rows = self.cli("history", "--session", "job", "--json").splitlines()
        self.assertEqual([json.loads(row)["seq"] for row in rows], [b["rev"], a["rev"]])
        for flag in ("--dry-run", "--yes"):
            result = self.reply("undo", "--session", "job", flag)
            self.assertEqual(result["seqs"], [a["rev"], b["rev"]])
            self.assertEqual(result["left"], [])
            step, = result["done"]
            self.assertEqual((step["id"], step["action"]), (seed["id"], "merged"))
            if flag == "--dry-run":
                self.assertEqual(result["commits"], [])
                self.assertEqual(self.drive.stat(path).rev, proof["rev"])
            else:
                self.assertGreater(result["commits"][0], proof["rev"])
        self.assertEqual(self.drive.read_bytes(path), original.replace(b"blue", b"green"))
        self.assertEqual(self.drive.read_bytes(path, rev=b["rev"]), second)

    def test_preview_without_review_is_display_only(self) -> None:
        path = "plan.txt"
        old, = self.commit(put(path, b"old\n"))
        new, = self.commit(put(path, b"new\n", old["rev"]))
        request = {"seqs": [new["rev"]], "dry_run": True}
        legacy = self.post(self.drive._at + "/undo", request)
        self.assertNotIn("review", legacy)
        reviewed = self.post(self.drive._at + "/undo", dict(request, review=""))
        preview = self.reply("undo", "--dry-run", str(new["rev"]))
        self.assertTrue(reviewed["review"])
        self.assertEqual(preview["review"], reviewed["review"])
        for key in ("seqs", "done", "left", "commits"):
            self.assertEqual(preview[key], legacy[key])
            self.assertEqual(preview[key], reviewed[key])
        for flag in ("--at", "--rev"):
            restore = self.reply("restore", "--dry-run", flag, str(old["rev"]), path)
            self.assertEqual(restore["done"], legacy["done"])
            self.assertEqual(restore["commits"], [])
        saved = self.local / "legacy.json"
        saved.write_text(json.dumps(legacy), encoding="utf-8")
        error = self.refused("undo", "--apply-review", str(saved), code=2)
        self.assertIn("unchanged preview", error)
        self.assertEqual(self.drive.info().seq, new["rev"])
        self.assertEqual(self.drive.read_bytes(path), b"new\n")

    def test_old_acceptance_receipt_after_reopen(self) -> None:
        draft = self.reply("draft", "new", "legacy")["id"]
        folder = self.reply("mkdir", "--drive", draft, "from-wire")["entry"]
        review = self.reply("draft", "show", draft)
        # The request omits the opening and round. The retry must return
        # the original receipt, even if the draft has since been reopened.
        request = {"key": "old-accept", "seq": review["seq"], "base": review["base"]}
        endpoint = f"/v1/drives/{draft}/accept"
        receipt = self.post(endpoint, request)
        self.assertEqual(receipt, {"seq": review["base"] + 1, "accepted": 1, "left": []})
        self.assertEqual(self.drive.stat("from-wire").id, folder["id"])
        self.cli("draft", "drop", draft)
        self.assertEqual(self.post(endpoint, request), receipt)
        self.assertEqual(self.drive.info().seq, receipt["seq"])
        later = self.drive.write("later.txt", b"later").entry
        self.cli("draft", "reopen", draft, "--drive", self.name)
        self.assertEqual(self.post(endpoint, request), receipt)
        self.assertEqual(self.drive.info().seq, later.rev)

    def test_saved_draft_review_requires_round_opening_and_version(self) -> None:
        path = "plan.txt"
        first, = self.commit(put(path, b"original\n"))
        draft = self.reply("draft", "new", "preview")["id"]
        self.cli("put", "--drive", draft, "--replace", "-", path, data=b"reviewed\n")
        review = self.reply("draft", "show", draft)
        self.assertEqual(review["round"], 0)
        self.assertTrue(review["opening"])
        saved = self.local / "saved review.json"
        accept = ("draft", "accept", draft, "--yes", "--review", str(saved))

        def save(fields: Record) -> None:
            saved.write_bytes(json.dumps(fields).encode() + b"\r\n")

        for missing in ("round", "opening"):
            save({key: value for key, value in review.items() if key != missing})
            self.assertIn("draft show --json", self.refused(*accept, code=2))
        self.cli("draft", "drop", draft)
        self.cli("draft", "reopen", draft, "--drive", self.name)
        fresh = self.reply("draft", "show", draft)
        self.assertNotEqual(fresh["opening"], review["opening"])
        self.assertGreater(fresh["round"], review["round"])
        for field in ("id", "drive", "seq", "base", "changed"):
            self.assertEqual(fresh[field], review[field], field)
        for stale in (review, dict(fresh, opening=review["opening"]), dict(fresh, round=review["round"])):
            save(stale)
            self.assertIn("review", self.refused(*accept).lower())

        save(fresh)
        self.cli("put", "--drive", draft, "--replace", "-", path, data=b"revised\n")
        self.assertIn("review", self.refused(*accept).lower())
        self.assertEqual(self.drive.stat(path).rev, first["rev"])
        self.assertEqual(self.drive.read_bytes(path), b"original\n")
        save(self.reply("draft", "show", draft))
        receipt = self.reply(*accept)
        self.assertEqual((receipt["accepted"], receipt["left"]), (1, []))
        self.assertEqual(self.drive.read_bytes(path), b"revised\n")

    def test_restore_binary_revision(self) -> None:
        path = "old report.bin"
        original = b"\xff\x00legacy\r\nv1\x80"
        replacement = b"replacement\r\nsecond line\r\n"
        first, = self.commit(put(path, original))
        second, = self.commit(put(path, replacement, first["rev"]))
        target = str(first["rev"])
        preview = self.reply("restore", "--dry-run", "--rev", target, path)
        self.assertEqual(preview["commits"], [])
        step, = preview["done"]
        self.assertEqual((step["id"], step["action"]), (first["id"], "reverted"))
        missing = str(second["rev"] + 1000000)
        self.assertIn(missing, self.refused("restore", "--rev", missing, path, code=3))
        self.assertEqual(self.drive.stat(path).rev, second["rev"])

        restored = self.reply("restore", "--rev", target, path)
        revision, = restored["commits"]
        self.assertGreater(revision, second["rev"])
        self.assertEqual(self.drive.read_bytes(path), original)
        self.assertEqual(self.drive.read_bytes(path, rev=second["rev"]), replacement)
        self.assertEqual(self.drive.read_bytes(path, rev=first["rev"]), original)
        self.assertEqual(
            [(event.kind, event.seq) for event in self.drive.history(path)],
            [("restore", revision), ("put", second["rev"]), ("put", first["rev"])],
        )

    def test_trash_after_path_only_delete(self) -> None:
        path = "trash/old note.txt"
        original, = self.commit(put(path, b"legacy note"))
        deleted, = self.commit({"kind": "delete", "path": path, "base": original["rev"]})
        self.assertTrue(deleted["deleted"])
        self.assertEqual(deleted["id"], original["id"])
        gone = self.reply("trash", "trash")
        for key in ("id", "path", "kind", "rev", "deleted"):
            self.assertEqual(gone[key], deleted[key], key)
        self.cli("restore", path)
        live = self.reply("stat", path)
        self.assertGreater(live["rev"], deleted["rev"])
        for key in ("id", "path", "size", "cid"):
            self.assertEqual(live[key], original[key], key)
        self.assertEqual(self.cli("cat", path), "legacy note")
        self.assertEqual(self.cli("trash", "--json", "trash"), "")

    def test_guarded_upload_after_inline_write(self) -> None:
        path = "uploads/report.bin"
        original = b"old\x00\xff\r\n"
        seeded, = self.commit(put(path, original))
        local = self.local / "edited report.bin"
        self.cli("get", path, str(local))
        self.assertEqual(local.read_bytes(), original)
        updated = bytes(range(256)) * 16384 + b"!"
        local.write_bytes(updated)
        self.refused("put", str(local), path)
        self.assertEqual(self.drive.info().seq, seeded["rev"])
        args = ("put", "--base", str(seeded["rev"]), str(local), path)
        saved = self.reply(*args)["entry"]
        self.assertEqual(saved["id"], seeded["id"])
        local.write_bytes(b"stale edit")
        self.refused(*args)
        self.assertEqual(self.drive.info().seq, seeded["rev"] + 1)
        self.assertEqual(self.drive.read_bytes(path), updated)
