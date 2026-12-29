"""Run python3 -I -S sdk/python/tests/smoke_wheel.py path/to/bonito_drive.whl."""

import sys
from contextlib import closing
from importlib.metadata import distribution
from importlib.resources import files
from pathlib import Path
from tempfile import TemporaryDirectory
from typing import get_type_hints
from zipfile import ZipFile


def check(site: Path) -> None:
    sys.path.insert(0, str(site))
    import bonito_drive as sdk

    assert Path(sdk.__file__).resolve() == site / "bonito_drive" / "__init__.py"
    assert files(sdk).joinpath("py.typed").is_file()
    package = distribution("bonito-drive")
    assert not package.requires
    assert get_type_hints(sdk.Drive.write)["return"] is sdk.Written
    assert get_type_hints(sdk.Drive.stat)["return"] is sdk.Entry
    assert get_type_hints(sdk.Drive.open)["return"] is sdk.FileReader

    # Import the server helper after the wheel and undo its source path insertion.
    isolated = sys.path.copy()
    sys.path.insert(0, str(Path(__file__).resolve().parent))
    from support import Server
    sys.path[:] = isolated

    server = Server()
    try:
        with closing(sdk.connect_account(server.url, server.token)) as account:
            created = account.create_drive("wheel")
        with sdk.connect(server.url, server.token, "wheel") as drive:
            assert drive.info().id == created.id
            assert list(drive.list()) == []
            text = "résumé 日本\n"
            saved = drive.write("order.txt", text)
            assert isinstance(saved, sdk.Written)
        with sdk.connect(server.url, server.token, "wheel") as drive:
            entry = drive.stat("order.txt")
            assert isinstance(entry, sdk.Entry) and entry == saved.entry
            with drive.open(entry) as reader:
                assert isinstance(reader, sdk.FileReader)
                data = bytearray(entry.size)
                assert reader.readinto(data) == entry.size
                assert data == text.encode()
            assert drive.read_text("order.txt") == text
    finally:
        server.remove()
    print("Verified info, list, write, stat, open, readinto and read_text on a temporary drive.")
    assert "buffer" in get_type_hints(sdk.FileReader.readinto)
    print(f"bonito-drive {package.version} passed the wheel smoke test")


if __name__ == "__main__":
    if len(sys.argv) != 2 or not sys.flags.isolated or not sys.flags.no_site or not __debug__:
        raise SystemExit(__doc__)
    with TemporaryDirectory(prefix="bonito-wheel-") as folder:
        with ZipFile(sys.argv[1]) as wheel:
            wheel.extractall(folder)
        check(Path(folder).resolve())
