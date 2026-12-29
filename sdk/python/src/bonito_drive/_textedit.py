"""Exact text replacement, with the rules of the server's internal/textedit."""

from __future__ import annotations

from ._errors import EditAmbiguous, EditNotFound, Invalid


def _crlf(text: str) -> str:
    return text.replace("\r\n", "\n").replace("\n", "\r\n")


def replace(text: str, old: str, new: str, every: bool) -> str:
    if old == new:
        raise Invalid("The old and new text are the same.")
    if not old:
        if text:
            raise Invalid("The old text is empty. Give the text to replace.")
        return new
    find, put = old, new
    lines = text.count("\n")
    # Text typed with plain line ends must not mix them into a CRLF file.
    if lines and text.count("\r\n") == lines and "\r" not in old + new:
        find, put = _crlf(find), _crlf(put)
    first = text.find(find)
    if first < 0:
        find, put = _crlf(find), _crlf(put)
        first = text.find(find)
    if first < 0:
        raise EditNotFound("The old text was not found. " + _hint(text, old))
    if every:
        return text.replace(find, put)
    # Adjacent lines can share a newline. Look one character past the start.
    second = text.find(find, first + 1)
    if second >= 0:
        raise _ambiguous(text, find, first, second)
    return text.replace(find, put, 1)


def _ambiguous(text: str, find: str, first: int, second: int) -> EditAmbiguous:
    # Another start needs another copy of the first character. Check the
    # earliest possible one directly to avoid redoing a long search on runs.
    step = find.find(find[0], 1)
    if step < 0:
        step = len(find)
    line = text.count("\n", 0, first) + 1
    numbers = [str(line)]
    previous, at = first, second
    overlap = False
    while at >= 0:
        if at < previous + len(find):
            overlap = True
        if len(numbers) == 20:
            break
        line += text.count("\n", previous, at)
        numbers.append(str(line))
        previous = at
        at += step
        if not text.startswith(find, at):
            at = text.find(find, at + 1)

    count, more = str(len(numbers)), ""
    if at >= 0:
        more = " and more"
        # Only use count() when matches cannot overlap.
        count = str(text.count(find)) if step == len(find) else "at least 21"
    advice = "Include more of the text around it"
    if overlap:
        advice = "Some matches overlap. Include more of the text around the one you mean"
    elif at < 0 or step == len(find):
        advice += ", or replace all of them"
    return EditAmbiguous(
        f"The old text occurs {count} times (lines {', '.join(numbers)}{more}). {advice}."
    )


def _squeeze(text: str) -> str:
    return " ".join(text.split())


def _differs_only_in_space(text: str, old: str) -> bool:
    needle = _squeeze(old)
    if not needle:
        return False
    # Keep requested boundaries ("1400\n" excludes "14000"). File edges count too.
    if old[0].isspace():
        needle = " " + needle
    if old[-1].isspace():
        needle += " "
    return needle in f" {_squeeze(text)} "


def _hint(text: str, old: str) -> str:
    first = next((s for s in map(_squeeze, old.split("\n")) if s), "")
    line = next((n for n, s in enumerate(text.split("\n"), 1) if first and _squeeze(s) == first), 0)
    if _differs_only_in_space(text, old):
        # The first nonblank line can also start a different block.
        where = f", at line {line}" if line and "\n" not in old.strip() else ""
        return f"It differs only in spaces or line endings{where}. Copy it exactly."
    if line:
        return f"The closest line is {line}. Read the file again and copy the text exactly."
    return "Read the file again and copy the text exactly."
