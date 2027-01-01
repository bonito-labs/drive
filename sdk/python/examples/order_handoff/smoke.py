"""Run both workers on a temporary local server using the repository's test helper."""

from contextlib import closing
from pathlib import Path
import sys

HERE = Path(__file__).resolve().parent
sys.path[:0] = [str(HERE), str(HERE.parents[1] / "tests")]
from support import Server
from bonito_drive import connect_account
from handoff import configure_output, run_handoff


def main() -> None:
    # The helper builds the CLI from this checkout unless BONITO_BIN is set.
    server = Server()
    try:
        name = "print-shop"
        with closing(connect_account(server.url, server.token)) as account:
            account.create_drive(name)
            intake = account.create_token("intake", name, write=True)
            reviewer = account.create_token("reviewer", name, write=True)
        run_handoff(server.url, intake.secret, reviewer.secret, name, "orders")
    finally:
        server.remove()


if __name__ == "__main__":
    configure_output()
    main()
