"""Review a print job on a disposable loopback server."""

from __future__ import annotations

import argparse
from contextlib import closing
from pathlib import Path
import sys

HERE = Path(__file__).resolve().parent
sys.path[:0] = [str(HERE), str(HERE.parents[1] / "tests")]
from support import Server
from bonito_drive import BonitoError, Drive, Stale, connect, connect_account
from jobs import Job, Recording, review


def prepare(agent: Drive, colleague: Drive) -> tuple[Job, Job]:
    original = colleague.write("order.txt", "order: 1187\nquantity: 400\npaper: cotton\nfinish: matte\n").entry
    order = Recording(agent, "order-1187")
    text = agent.read_text(original).replace("\nquantity: 400\n", "\nquantity: 1400\n")
    updated = order.write(original, text, original)

    # A separate job runs between two saves on the same connection.
    shift = Recording(agent, "shift-note")
    shift.write("shift.txt", "Press warmup complete.\n")
    note = shift.finish()

    fields = dict(line.split(": ", 1) for line in agent.read_text(updated).splitlines())
    order.write("packing.txt", f"Pack {fields['quantity']} copies for order {fields['order']}.\n", updated)
    ticket = order.finish()

    foil = colleague.edit(updated, "finish: matte", "finish: foil").entry
    moved = colleague.move(foil, "press/order.txt").entry
    colleague.write(original.path, colleague.read_bytes(moved))
    return ticket, note


def files(drive: Drive) -> dict[str, tuple[str, bytes]]:
    return {e.path: (e.id, drive.read_bytes(e)) for e in drive.list(recursive=True) if e.kind == "file"}


def run(server: Server, name: str, undo: bool, late_edit: bool) -> None:
    with closing(connect_account(server.url, server.token)) as account:
        drive = account.create_drive("print-shop").id
        planner = account.create_token("Planner", drive, write=True)
        press = account.create_token("Press", drive, write=True)
    with (
        connect(server.url, planner.secret, drive, session="morning") as agent,
        connect(server.url, press.secret, drive, session="press") as colleague,
    ):
        tickets = {job["name"]: job for job in prepare(agent, colleague)}

    with connect(server.url, server.token, drive, session="supervisor") as supervisor:
        order_id = tickets["order-1187"]["saves"][0]["id"]
        checked = review(supervisor, tickets.pop(name))
        expected = files(supervisor)
        for other in tickets.values():
            for save in other["saves"]:
                current = next(supervisor.history(id=save["id"])).entry
                print(f"  Keep {other['name']} #{save['seq']} at {current.path} [{current.id}]")
        replacement, contents = expected["order.txt"]
        moved, queued = expected["press/order.txt"]
        if moved != order_id or moved == replacement or contents != queued:
            raise ValueError("Expected the original order in the print queue and an identical copy at its old name.")
        print(f"  Keep the identical replacement at order.txt [{replacement}]")
        if name == "order-1187":
            print("Reduce the order from 1,400 to 400 copies. Keep the move and the foil finish.")
            expected["press/order.txt"] = order_id, b"order: 1187\nquantity: 400\npaper: cotton\nfinish: foil\n"
            del expected["packing.txt"]
        else:
            del expected["shift.txt"]
        if not undo:
            print("Preview only. Run with --undo to confirm.")
            return
        try:
            answer = input(f"Type 'undo {name}' to apply this review: ")
        except EOFError:
            answer = ""
        if late_edit and answer == f"undo {name}":
            with connect(server.url, press.secret, drive, session="press") as editor:
                editor.edit(next(editor.history(id=moved)).entry, "quantity: 1400", "quantity: 800")
            print("Press changed the quantity to 800 while the review was open.", flush=True)
        result = checked.confirm(supervisor, answer)
        if result is None:
            print("Cancelled.")
            return
        if files(supervisor) != expected:
            raise ValueError("The resulting files differ from the expected order. Check history.")
        undone = ", ".join(f"#{seq}" for seq in result.seqs)
        saved = ", ".join(f"#{seq}" for seq in result.commits)
        print(f"Undid {undone} in {saved}. Verified IDs and contents.")
        print(supervisor.read_text("press/order.txt"), end="")


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--job", choices=("order-1187", "shift-note"), default="order-1187")
    parser.add_argument("--undo", action="store_true", help="Ask for confirmation after review.")
    parser.add_argument("--late-edit", action="store_true", help="Simulate an edit just before undo.")
    args = parser.parse_args()
    if args.late_edit and (not args.undo or args.job != "order-1187"):
        parser.error("Use --late-edit with --undo on order-1187.")
    try:
        server = Server()
    except RuntimeError:
        raise SystemExit("Could not start the temporary server.") from None
    try:
        run(server, args.job, args.undo, args.late_edit)
    except Stale as error:
        raise SystemExit(f"Stale review. Stop and check history. Saved undo commits: {error.commits or 'none'}") from None
    except BonitoError as error:
        raise SystemExit(f"Stopped ({error.code}). Check history before retrying. Saved: {error.commits}") from None
    except ValueError as error:
        raise SystemExit(str(error)) from None
    finally:
        server.remove()


if __name__ == "__main__":
    main()
