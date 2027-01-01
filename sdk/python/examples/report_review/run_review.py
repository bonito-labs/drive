"""Run the report review example on a disposable loopback server."""

from contextlib import closing
from pathlib import Path
import sys

HERE = Path(__file__).resolve().parent
sys.path[:0] = [str(HERE), str(HERE.parents[1] / "tests")]
from support import Server
from bonito_drive import connect_account
from review import REPORT, REVIEW, TALLY, flag, reply


def main() -> None:
    server = Server()
    try:
        name = "dispatch"
        with closing(connect_account(server.url, server.token)) as owner:
            owner.create_drive(name)
            editor = owner.create_token("editor", name, write=True)
            analyst = owner.create_token("analyst", name, write=True)

        with (
            closing(connect_account(server.url, editor.secret, session="review")) as reviewer,
            closing(connect_account(server.url, analyst.secret, session="correction")) as worker,
        ):
            drive = worker.open(name)
            drive.write(TALLY, "418\n")
            quote = "We shipped 481 orders."
            original = drive.write(REPORT, f"# This week\n\n{quote}\nReturns stayed flat.\n").entry
            review = flag(reviewer, name, original, quote)
            corrected = reply(worker, name, review)
            print(REVIEW, drive.read_text(REVIEW), sep="\n")
            print(REPORT, drive.read_text(corrected), sep="\n")
            source, = drive.inputs(corrected).inputs
            print("Recorded source", source.path, "revision", source.rev, source.state)
    finally:
        server.remove()


if __name__ == "__main__":
    main()
