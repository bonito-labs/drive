"""Exercise the offline CLI against a separate loopback Bonito server.

Set BONITO_BIN to the server executable and pass the newly built client as
the sole argument. Everything lives in temporary directories. Only the two
fixture writers change the server. The client gets read-only access.
"""

from __future__ import annotations

import hashlib
import json
import os
import subprocess
import sys
import tempfile
import threading
import time
from concurrent.futures import ThreadPoolExecutor
from contextlib import ExitStack
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "sdk" / "python" / "tests"))
from support import Proxy, Server, bonito_drive  # noqa: E402


def file_inventory(root: Path) -> dict:
    def signature(path: Path) -> tuple:
        st = path.stat()
        digest = None if path.is_dir() else hashlib.sha256(path.read_bytes()).hexdigest()
        return (st.st_mtime_ns, digest)

    return {p.relative_to(root): signature(p) for p in root.rglob("*")}


def main(client: Path) -> None:
    if not __debug__:
        raise RuntimeError("Run this test without Python optimization.")
    if not os.environ.get("BONITO_BIN") or not client.is_file():
        raise RuntimeError("Set BONITO_BIN and give the path to the client executable.")
    with ExitStack() as stack:
        root = Path(stack.enter_context(tempfile.TemporaryDirectory(prefix="offline-export-"))).resolve()
        server = Server()
        stack.callback(server.remove)
        admin = bonito_drive.connect_account(server.url, server.token)
        stack.callback(admin.close)
        tokens = [admin.create_token(f"writer-{i}", "Drive", write=True) for i in range(2)]
        reader = admin.create_token("offline-reader", "Drive")
        writers = [
            stack.enter_context(bonito_drive.connect(server.url, t.secret, "Drive", session=f"writer-{i}"))
            for i, t in enumerate(tokens)
        ]
        a, b = writers
        names = [
            "clean.txt", "race.txt", "payload.bin", "renamed.txt", "lost.txt",
            "moving.txt", "moving-edit.txt", "parent/child.txt", "reused.txt", "deleted.txt",
            "touch.txt", "CON.txt", "_CON.txt", ".bonito-export", "zero.bin", "café/旅.txt",
        ]
        names.extend(f"items/{i:04d}.txt" for i in range(len(names), 1000))
        fixtures = {f"Trip/{name}": f"file {i}\n".encode() for i, name in enumerate(names)}
        fixtures.update({
            "Trip/clean.txt": b"BASE\n", "Trip/race.txt": b"BASE\n",
            "Trip/payload.bin": bytes(4_194_305), "Trip/zero.bin": b"",
        })
        paths = list(fixtures)
        barrier = threading.Barrier(2, timeout=60)

        def seed(index: int) -> None:
            # Each writer contributes 500 files across five commits.
            for start in range(0, 1000, 200):
                with writers[index].change("offline fixture") as change:
                    for path in paths[start + index:start + 200:2]:
                        change.write(path, fixtures[path])
                    barrier.wait()

        with ThreadPoolExecutor(max_workers=2) as pool:
            list(pool.map(seed, [0, 1]))
        a.mkdir("Trip/empty")
        b.write("Other/cold.txt", b"COLD\n")
        head = a.info()
        original = {e.path: e for e in a.list(recursive=True) if e.path == "Trip" or e.path.startswith("Trip/")}
        assert sum(e.kind == "file" for e in original.values()) == 1000
        for i in range(2):
            assert sum(e.kind == "file" and e.actor.label == f"writer-{i}" for e in original.values()) == 500
        print("seeded 1,000 files with two concurrent writers, 500 each", flush=True)

        work = root / "Travel folder"
        receipt = root / "Travel folder.bonito-offline.json"
        proxy = Proxy(server)
        stack.callback(proxy.close)
        # Each check runs in a separate process. End the test proxy's
        # connection after each reply instead of waiting for a new request
        # after the Windows client process has already exited.
        proxy.http.RequestHandlerClass.protocol_version = "HTTP/1.0"
        durations = {}
        env = {key: val for key, val in os.environ.items() if not key.upper().startswith("BONITO_")}
        env.update(BONITO_HOME=str(root / "client-home"), NO_PROXY="127.0.0.1,localhost,::1")

        def invoke(label, *args, expected=0, online=True, audited=False):
            settings = env.copy()
            if online:
                settings.update(BONITO_URL=proxy.url if audited else server.url, BONITO_TOKEN=reader.secret)
            start = time.monotonic()
            p = subprocess.run([client, "export", "--json", *args], env=settings, cwd=root,
                               capture_output=True, timeout=240)
            durations[label] = round(time.monotonic() - start, 3)
            assert p.returncode == expected, (label, p.returncode, p.stdout[:400], p.stderr[:800])
            assert not p.stderr, (label, p.stderr[:500])
            result = json.loads(p.stdout)
            print(label, "exit", p.returncode, "seconds", durations[label], flush=True)
            return result

        summary = invoke("prepare", "--for-offline", "--drive", "Drive", work, "Trip")
        assert summary["files"] == 1000 and summary["seq"] == head.seq
        assert Path(summary["receipt"]) == receipt and receipt.is_file()
        assert summary["folders"] == len(original) - 1000
        assert a.info() == head
        data = receipt.read_bytes()
        for secret in [server.token, reader.secret, *(t.secret for t in tokens)]:
            assert secret.encode() not in data
        assert b"actor" not in data and b"token" not in data and server.url.encode() not in data
        doc = json.loads(data)
        assert (doc["drive"], doc["epoch"], doc["seq"]) == (head.id, head.epoch, head.seq)
        entries = {e["path"]: e for e in doc["entries"]}
        assert len(doc["entries"]) == len(original) and set(entries) == set(original)
        for path, item in entries.items():
            known = original[path]
            assert (item["id"], item["rev"], item["kind"], item["size"], item.get("cid", "")) == (
                known.id, known.rev, known.kind, known.size, known.cid
            )
            p = work / item["local"]
            if known.kind == "file":
                assert p.read_bytes() == fixtures[path], path
            else:
                assert p.is_dir(), path
        assert entries["Trip/CON.txt"]["local"] == "_CON.txt"
        assert entries["Trip/_CON.txt"]["local"] == "_CON (2).txt"
        assert not (work / ".bonito-export").exists()
        assert not (work / "Other").exists()
        assert {p.relative_to(work).as_posix() for p in work.rglob("*")} == {
            e["local"] for e in entries.values() if e["local"] != "."
        }
        print("verified all local bytes, identities, revisions, CIDs and mapped names", flush=True)

        before = file_inventory(root)
        server.stop()
        clean = invoke("offline_clean", "--check-offline", work, online=False)
        assert not clean["server_checked"] and "server_seq" not in clean
        assert clean["local_counts"] == {"matched": len(original)} and clean["differences"] == 0
        assert file_inventory(root) == before

        # Same length and timestamp as the original, including the final byte
        # of a second block. A separate timestamp-only change must stay clean.
        for name, content in (
            ("clean.txt", b"MINE\n"), ("race.txt", b"OURS\n"),
            ("payload.bin", bytes(4_194_304) + b"\xff"),
        ):
            p = work / name
            stamp = p.stat().st_mtime_ns
            p.write_bytes(content)
            os.utime(p, ns=(stamp, stamp))
            assert p.stat().st_mtime_ns == stamp and p.stat().st_size == original["Trip/" + name].size
        os.utime(work / "touch.txt", (1_500_000_000, 1_500_000_000))
        (work / "renamed.txt").rename(work / "new-name.txt")
        (work / "lost.txt").rename(root / "preserved.txt")
        (work / "new-empty").mkdir()
        (work / "local-extra.txt").write_bytes(b"local only\n")
        before = file_inventory(root)
        local = invoke("offline_edited", "--check-offline", work, expected=1, online=False)
        assert not local["server_checked"] and "server_seq" not in local
        assert local["local_counts"] == {
            "matched": len(original) - 5, "changed": 3, "missing": 2, "extra": 3,
        }, local["local_counts"]
        assert local["differences"] == 8
        assert file_inventory(root) == before and receipt.read_bytes() == data
        assert not proxy.seen
        server.start()
        assert a.info() == head
        assert b.read_bytes("Trip/clean.txt") == b"BASE\n" and b.read_bytes("Trip/race.txt") == b"BASE\n"

        b.write(original["Trip/race.txt"], b"THEIRS\n")
        b.move(original["Trip/moving.txt"], "Other/moved.txt")
        b.move(original["Trip/moving-edit.txt"], "Other/review.txt")
        a.write(a.stat("Other/review.txt"), b"revised after move\n")
        b.move(original["Trip/parent"], "Trip/relocated")
        b.move(original["Trip/empty"], "Other/empty-now")
        # Only the fixture writers change the server.
        b.delete(original["Trip/reused.txt"])
        replacement = b.write("Trip/reused.txt", fixtures["Trip/reused.txt"]).entry
        b.delete(original["Trip/deleted.txt"])
        occupant = a.write("Trip/moving.txt", b"different ID at old path").entry
        # Independent additions with the same name must stay separate.
        addition = a.write("Trip/local-extra.txt", b"server only\n").entry
        current = a.info()
        state = list(a.list(recursive=True))
        result = invoke("compare", "--check-offline", "--compare-server", "--drive", "Drive",
                        work, expected=1, audited=True)
        assert result["server_checked"] and result["server_seq"] == current.seq
        assert result["local_counts"] == local["local_counts"]
        assert result["server_counts"] == {
            "matched": len(original) - 8, "changed": 1, "moved": 4, "moved_changed": 1,
            "missing": 1, "replaced": 1, "extra": 2,
        }, result["server_counts"]
        rows = {row["path"]: row for row in result["rows"] if row.get("id")}
        assert len(rows) == len(original)
        for path, e in original.items():
            row = rows[path]
            assert row["id"] == e.id and row["rev"] == e.rev and row["local"] == entries[path]["local"]
            if row.get("current_id"):
                assert row["current_id"] == e.id
        for name, local_status, server_status in (
            ("clean.txt", "changed", "matched"), ("race.txt", "changed", "changed"),
            ("payload.bin", "changed", "matched"), ("touch.txt", "matched", "matched"),
            ("lost.txt", "missing", "matched"), ("renamed.txt", "missing", "matched"),
            ("moving.txt", "matched", "moved"), ("parent/child.txt", "matched", "moved"),
            ("moving-edit.txt", "matched", "moved_changed"), ("empty", "matched", "moved"),
            ("reused.txt", "matched", "replaced"), ("deleted.txt", "matched", "missing"),
        ):
            row = rows["Trip/" + name]
            assert (row["local_status"], row["server_status"]) == (local_status, server_status), row
        assert rows["Trip/moving.txt"]["replacement_id"] == occupant.id
        assert rows["Trip/moving.txt"]["current_path"] == "Other/moved.txt"
        assert rows["Trip/moving-edit.txt"]["current_path"] == "Other/review.txt"
        assert rows["Trip/parent/child.txt"]["current_path"] == "Trip/relocated/child.txt"
        assert rows["Trip/reused.txt"]["replacement_id"] == replacement.id
        assert rows["Trip/race.txt"]["current_rev"] > rows["Trip/race.txt"]["rev"]
        assert {r["current_path"] for r in result["rows"] if r.get("server_status") == "extra"} == {
            "Trip/moving.txt", "Trip/local-extra.txt"
        }
        local_only, = (r for r in result["rows"] if r.get("local") == "local-extra.txt")
        remote_only, = (r for r in result["rows"] if r.get("current_id") == addition.id)
        assert local_only["local_status"] == "extra" and "current_id" not in local_only
        assert remote_only["server_status"] == "extra" and "local" not in remote_only
        assert "id" not in local_only and "id" not in remote_only
        # Repeat in a fresh process, selecting the stored drive ID automatically.
        again = invoke("compare_repeat", "--check-offline", "--compare-server", work, expected=1, audited=True)
        assert again == result
        assert file_inventory(root) == before and receipt.read_bytes() == data
        assert a.info() == current and list(b.list(recursive=True)) == state
        assert b.read_bytes("Trip/clean.txt") == b"BASE\n" and b.read_bytes("Trip/race.txt") == b"THEIRS\n"
        assert b.read_bytes(addition) == b"server only\n"
        assert proxy.seen and all(method == "GET" for method, _ in proxy.seen)
        assert any("cursor=" in path for _, path in proxy.seen)
        assert all("/blocks/" not in path and "/manifest" not in path for _, path in proxy.seen)
        print(json.dumps({
            "outcome": "pass", "writers": 2, "files": summary["files"], "bytes": summary["bytes"],
            "folders_including_selected": summary["folders"], "receipt_bytes": len(data),
            "seq": head.seq, "server_seq": current.seq, "local": result["local_counts"],
            "server": result["server_counts"], "differing_rows": result["differences"],
            "compare_get_requests": len(proxy.seen), "compare_writes": 0, "seconds": durations,
        }, sort_keys=True), flush=True)


if __name__ == "__main__":
    if len(sys.argv) != 2:
        raise SystemExit("Usage: python test/offline_export.py PATH_TO_CLIENT")
    main(Path(sys.argv[1]).resolve(strict=True))
