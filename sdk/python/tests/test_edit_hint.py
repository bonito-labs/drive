"""Whitespace advice must respect the boundaries in the requested text."""

from support import Case

from bonito_drive import EditNotFound


class EditHint(Case):
    def check_hint(self, path: str, text: str, old: str, hint: str) -> None:
        self.drive.write(path, text)
        with self.assertRaises(EditNotFound) as error:
            self.drive.edit(path, old, "\nquantity: 400\n")
        self.assertEqual(error.exception.message, "The old text was not found. " + hint)

    def test_changed_text(self) -> None:
        retry = "Read the file again and copy the text exactly."
        old = "\nquantity: 1400\n"
        self.check_hint("quantity", "order: 1187\nquantity: 14000\nfinish: foil\n", old, retry)
        self.check_hint("label", "order\r\nprequantity: 1400\r\n", old, retry)
        self.check_hint("unicode", "数量: 14000", "数量: 1400\u00a0", retry)
        self.check_hint("near", "order\nquantity: 14000\n", "order\nquantity: 1400\n", "The closest line is 1. " + retry)
        self.check_hint("blank", "order", " \t", retry)

    def test_spacing_and_file_edges(self) -> None:
        spaces = "It differs only in spaces or line endings"
        self.check_hint("crlf", "order\r\n数量:\u20031400\r\n", "\n数量: 1400\n", spaces + ", at line 2. Copy it exactly.")
        self.check_hint("edges", "quantity: 1400", "\nquantity: 1400\n", spaces + ", at line 1. Copy it exactly.")
        self.check_hint("part", "abc  def", "bc d", spaces + ". Copy it exactly.")

    def test_repeated_header(self) -> None:
        text = "order: 8\nitem: foil\nquantity: 14000\norder: 9\nitem: foil\nquantity:\t1400\n"
        self.check_hint("orders", text, "item: foil\nquantity: 1400\n",
                        "It differs only in spaces or line endings. Copy it exactly.")

    def test_literal_prefix_and_crlf(self) -> None:
        self.drive.write("order", "order\r\nquantity: 14000\r\n")
        self.drive.edit("order", "1400", "400")
        self.assertEqual(self.drive.read_bytes("order"), b"order\r\nquantity: 4000\r\n")
