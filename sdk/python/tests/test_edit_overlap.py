"""A single exact edit needs a unique start, even across a shared newline."""

from support import Case

from bonito_drive import EditAmbiguous
from bonito_drive._textedit import replace


class EditOverlap(Case):
    def test_adjacent_quantities(self) -> None:
        old, new = "\nquantity: 1400\n", "\nquantity: 400\n"
        for path, nl in (("lf", "\n"), ("crlf", "\r\n")):
            with self.subTest(path=path):
                text = nl.join(["order", "quantity: 1400", "quantity: 1400", "end"])
                before = self.drive.write(path, text).entry
                with self.assertRaises(EditAmbiguous) as raised:
                    self.drive.edit(path, old, new)
                self.assertIn("2 times (lines 1, 2)", raised.exception.message)
                self.assertEqual(raised.exception.code, "invalid")
                self.assertEqual(self.drive.stat(path).rev, before.rev)
                self.assertEqual(self.drive.read_bytes(path), text.encode())
                self.drive.edit(path, old, new, all=True)
                self.assertEqual(self.drive.read_bytes(path), text.replace("1400", "400", 1).encode())

    def test_overlapping_and_disjoint_starts(self) -> None:
        with self.assertRaises(EditAmbiguous) as raised:
            replace("ababa\naba", "aba", "X", False)
        self.assertIn("3 times (lines 1, 1, 2)", raised.exception.message)
        self.assertEqual(replace("ababa\naba", "aba", "X", True), "Xba\nX")

    def test_bounded_diagnostics(self) -> None:
        with self.assertRaises(EditAmbiguous) as dense:
            replace("a" * 100_000, "a" * 50_001, "X", False)
        self.assertIn("at least 21 times", dense.exception.message)
        self.assertIn(", ".join(["1"] * 20) + " and more)", dense.exception.message)
        self.assertNotIn("replace all", dense.exception.message)
        with self.assertRaises(EditAmbiguous) as separate:
            replace("old\n" * 30, "old", "new", False)
        self.assertIn("30 times (lines 1, 2, 3", separate.exception.message)
        self.assertIn("20 and more)", separate.exception.message)
