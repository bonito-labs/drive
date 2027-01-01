#!/usr/bin/env python3
"""Publish verified Bonito server backups and rotate only our own snapshots."""

import argparse
from datetime import datetime, timezone
import os
from pathlib import Path
import re
import shutil
import subprocess
import tempfile


NAME = re.compile(r"bonito-[0-9]{8}T[0-9]{12}Z")
MARKER = ".bonito-verified-v1"


def sync_dir(path):
    if os.name == "posix":
        fd = os.open(path, os.O_RDONLY | os.O_DIRECTORY)
        try:
            os.fsync(fd)
        finally:
            os.close(fd)


def link_block(src, dst):
    if not Path(src).is_file() or Path(src).is_symlink():
        raise ValueError("expected a regular block file")
    os.link(src, dst)


def snapshot(data, root, keep, bonito, now):
    data = data.resolve(strict=True)
    root = root.resolve(strict=True)
    if keep < 1 or data == root or root in data.parents or data in root.parents:
        raise ValueError("keep must be positive and backup and data directories must be separate")
    if os.name == "posix" and (root.stat().st_uid != os.geteuid() or root.stat().st_mode & 0o077):
        raise ValueError("the backup directory must be private and owned by the backup user")

    name = now.astimezone(timezone.utc).strftime("bonito-%Y%m%dT%H%M%S%fZ")
    previous = []
    source = os.fsencode(data)
    for path in sorted(root.iterdir()):
        if not NAME.fullmatch(path.name) or path.is_symlink() or not path.is_dir():
            continue
        marker = path / MARKER
        if marker.is_symlink() or not marker.is_file():
            continue
        if marker.read_bytes() != source:
            raise ValueError("use a separate backup directory for each server")
        previous.append(path)
    if previous and previous[-1].name >= name:
        raise ValueError("backup clock did not advance; check the system time")

    # Only share immutable, content-addressed blocks. Start fresh each day
    # so unreferenced blocks cannot propagate to every later generation.
    with tempfile.TemporaryDirectory(dir=root, prefix=".building-") as temp:
        work = Path(temp) / "snapshot"
        work.mkdir(mode=0o700)
        if previous and previous[-1].name.split("T")[0] == name.split("T")[0]:
            blocks = previous[-1] / "blocks"
            if blocks.is_symlink():
                raise ValueError("unexpected link in backup")
            # Preserve symlinks during traversal so they are never followed.
            shutil.copytree(blocks, work / "blocks", symlinks=True, copy_function=link_block)
            if any(p.is_symlink() for p in (work / "blocks").rglob("*")):
                raise ValueError("unexpected link in backup")
        subprocess.run([bonito, "admin", "backup", "--check", "--data", data, work], check=True)
        subprocess.run([bonito, "admin", "verify", "--data", work], check=True)
        with (work / MARKER).open("xb") as marker:
            marker.write(source)
            marker.flush()
            os.fsync(marker.fileno())
        # Persist hard-link directory entries before allowing retention.
        for folder, _, _ in os.walk(work, topdown=False):
            sync_dir(folder)
        work.rename(root / name)
        sync_dir(root)

    print("Published", root / name, flush=True)
    for expired in previous[:max(0, len(previous) + 1 - keep)]:
        shutil.rmtree(expired)
    return root / name


def main():
    import fcntl

    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--data", type=Path, required=True)
    parser.add_argument("--root", type=Path, required=True)
    parser.add_argument("--keep", type=int, default=24)
    parser.add_argument("--bonito", default="/usr/local/bin/bonito")
    args = parser.parse_args()
    os.umask(0o077)
    # Lock the pre-existing directory itself. A missing mount must fail closed.
    fd = os.open(args.root, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    try:
        fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        snapshot(args.data, args.root, args.keep, args.bonito, datetime.now(timezone.utc))
    finally:
        os.close(fd)


if __name__ == "__main__":
    main()
