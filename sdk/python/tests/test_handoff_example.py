"""Run the documented handoff and exercise both files after the review."""

import json
import os
from pathlib import Path
import subprocess
import sys
from typing import Any

from support import Case, binary


SDK = Path(__file__).resolve().parents[1]
EXAMPLE = SDK / "examples" / "order_handoff"


class OrderHandoff(Case):
    def setUp(self) -> None:
        super().setUp()
        self.env = dict(
            os.environ, HOME=self.folder(), BONITO_HOME=self.folder(), PYTHONPATH=str(SDK / "src"),
            BONITO_BIN=binary(), BONITO_URL=self.server.url, BONITO_DRIVE="Drive",
            BONITO_TOKEN=self.account.create_token("intake", self.name, write=True).secret,
        )
        self.env.pop("BONITO_REVIEWER_TOKEN", None)

    def example(self, *args: str, script: str = "handoff.py", ok: bool = True) -> str:
        run = subprocess.run(
            [sys.executable, "-B", str(EXAMPLE / script), *args],
            env=self.env, encoding="utf-8", capture_output=True, timeout=60,
        )
        for key in ("BONITO_TOKEN", "BONITO_REVIEWER_TOKEN"):
            if key in self.env and self.env[key] in run.stdout + run.stderr:
                self.fail("The example printed a token.")
        self.assertEqual(run.returncode == 0, ok, run.stderr)
        return run.stdout

    def cli(self, *args: str) -> str:
        return subprocess.run(
            [binary(), *args, "--drive", self.name], env=self.env, encoding="utf-8",
            capture_output=True, check=True, timeout=30,
        ).stdout

    def inputs(self, path: str) -> dict[str, Any]:
        return dict(json.loads(self.cli("history", "--inputs", "--json", path)))

    def test_explicit_target(self) -> None:
        start = self.drive.info().seq
        self.example("--drive", self.name, ok=False)
        self.example("--confirm-throwaway", ok=False)
        self.example("--drive", "Drive", "--confirm-throwaway", ok=False)
        self.assertEqual(start, self.drive.info().seq)
        output = self.example("--drive", self.name, "--confirm-throwaway")
        self.assertIn("Verified the updated review", output)
        self.assertEqual(len(list(self.drive.list("examples"))), 1)

    def test_two_workers(self) -> None:
        self.env["BONITO_REVIEWER_TOKEN"] = self.account.create_token("reviewer", self.name, write=True).secret
        output = self.example("--drive", self.name, "--confirm-throwaway")
        self.assertIn("-quantity: 400", output)
        self.assertIn("+quantity: 1400", output)
        folder = next(self.drive.list("examples")).path
        report, note = f"{folder}/review.md", f"{folder}/shift.md"
        template = self.drive.stat(f"{folder}/live/order.txt")
        order = self.drive.stat(f"{folder}/print/order.txt")
        self.assertNotEqual(order.id, template.id)
        self.assertEqual(self.drive.read_text(template), "order: 1187\nquantity: 400\nfinish: none\n")
        self.assertEqual(self.drive.read_text(order), "order: 1187\nquantity: 1400\nfinish: none\n")
        self.assertEqual([e.entry.actor.label for e in self.drive.history(report)], ["reviewer", "intake"])
        self.assertEqual(self.inputs(note)["inputs"], [])
        source, = self.inputs(report)["inputs"]
        self.assertEqual((source["id"], source["rev"]), (order.id, order.rev))
        self.assertIn("1400 copies", self.drive.read_text(report))

        # Only a change to the moved order should invalidate the new review.
        self.drive.edit(template, "\nquantity: 400\n", "\nquantity: 999\n")
        self.assertEqual(self.cli("stale", folder), "")
        newer = self.drive.edit(order, "\nquantity: 1400\n", "\nquantity: 1600\n").entry
        warning = self.cli("stale", folder)
        self.assertIn(report, warning)
        self.assertIn(order.path, warning)
        self.assertNotIn(note, warning)

        # An identical save creates no new revision and cannot clear the warning.
        previous = self.drive.stat(report)
        with self.drive.change("Review again") as change:
            change.record_reads(newer)
            change.write(previous, self.drive.read_text(previous))
        self.assertEqual(self.drive.stat(report).rev, previous.rev)
        self.assertTrue(self.inputs(report)["changed"])

    def test_unicode_reviewer_in_cli_output(self) -> None:
        # Exercise a Windows code page for redirected output even on UTF-8 hosts.
        self.env.update(PYTHONUTF8="0", PYTHONIOENCODING="cp1252")
        label = "révision あき"
        self.env["BONITO_REVIEWER_TOKEN"] = self.account.create_token(label, self.name, write=True).secret
        output = self.example("--drive", self.name, "--confirm-throwaway")
        self.assertIn(label, output)
        self.assertIn("Verified the updated review", output)

    def test_smoke_uses_only_a_disposable_drive(self) -> None:
        start = self.drive.info().seq
        output = self.example(script="smoke.py")
        self.assertIn("Verified the updated review against orders/print/order.txt", output)
        self.assertEqual(self.drive.info().seq, start)
