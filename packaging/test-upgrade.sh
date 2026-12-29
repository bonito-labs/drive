#!/bin/sh
# Usage: packaging/test-upgrade.sh [OLD_BINARY NEW_BINARY]
# Upgrades with install.sh while a server holds data, then checks that the new
# build serves all of it. Without binaries, both are built from this tree.
# Needs go, curl or wget, and python3.
set -eu

root=$(cd "$(dirname "$0")/.." && pwd)
work=$(mktemp -d "${TMPDIR:-/tmp}/bonito upgrade.XXXXXX")
server="" web=""
stop_server() {
	if [ -n "$server" ]; then
		kill "$server" 2>/dev/null || true
		wait "$server" 2>/dev/null || true
		server=""
	fi
}
cleanup() {
	stop_server
	if [ -n "$web" ]; then
		kill "$web" 2>/dev/null || true
		wait "$web" 2>/dev/null || true
	fi
	rm -rf "$work"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM HUP

fail() {
	echo "FAIL: $*" >&2
	for log in "$work/log" "$work/serve.log"; do
		if [ -f "$log" ]; then sed 's/^/  | /' "$log" >&2; fi
	done
	exit 1
}
ok() { echo "ok   $*"; }

case $# in
	0)
		old="$work/build/old" new="$work/build/new"
		(
			cd "$root"
			for v in old:0.0.1 new:0.0.2; do
				CGO_ENABLED=0 go build -ldflags "-X github.com/bonito-labs/drive/internal/cli.Version=${v#*:}" \
					-o "$work/build/${v%:*}" ./cmd/bonito
			done
		) || fail "cannot build from $root"
		;;
	2) old=$1 new=$2 ;;
	*) fail "usage: packaging/test-upgrade.sh [OLD_BINARY NEW_BINARY]" ;;
esac

case $(uname -s) in Darwin) os=darwin ;; *) os=linux ;; esac
case $(uname -m) in x86_64 | amd64) arch=amd64 ;; *) arch=arm64 ;; esac

# publish FOLDER VERSION BINARY: lays it out the way a release is downloaded.
publish() {
	name=bonito_$2_${os}_${arch}.tar.gz
	mkdir -p "$work/site/$1" "$work/stage/$1"
	cp "$3" "$work/stage/$1/bonito" || fail "cannot read $3"
	cp "$root/LICENSE" "$work/stage/$1/LICENSE"
	echo notices >"$work/stage/$1/THIRD_PARTY_NOTICES"
	tar -czf "$work/site/$1/$name" -C "$work/stage/$1" bonito LICENSE THIRD_PARTY_NOTICES
	if command -v sha256sum >/dev/null 2>&1; then
		(cd "$work/site/$1" && sha256sum "$name" >SHA256SUMS)
	else
		(cd "$work/site/$1" && shasum -a 256 "$name" >SHA256SUMS)
	fi
}
publish old 0.0.1 "$old"
publish new 0.0.2 "$new"

free_port() { python3 -I -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])'; }

webport=$(free_port)
python3 -I -u -m http.server "$webport" --bind 127.0.0.1 --directory "$work/site" >"$work/web.log" 2>&1 &
web=$!

home="$work/a home"
bin="$home/.local/bin/bonito"
data="$work/server data"
port=$(free_port)
mkdir -p "$home" "$work/files/tree/sub" "$work/tmp"

run() { env -i HOME="$home" PATH=/usr/local/bin:/usr/bin:/bin BONITO_HOME="$home/bonito" TMPDIR="$work/tmp" "$@"; }
bonito() { run "$bin" "$@"; }

# install_from FOLDER BINARY
install_from() {
	tries=0
	until run BONITO_DOWNLOAD_URL="http://127.0.0.1:$webport/$1" sh "$root/packaging/install.sh" >"$work/log" 2>&1; do
		tries=$((tries + 1))
		[ "$tries" -lt 20 ] || fail "install of the $1 build"
		sleep 0.2
	done
	cmp -s "$bin" "$2" || fail "the installed file is not the $1 build"
}

start_server() {
	# exec, so that $! is the server and not a shell around it.
	(exec env -i HOME="$home" PATH=/usr/bin:/bin BONITO_HOME="$home/bonito" \
		"$bin" serve --data "$data" --listen "127.0.0.1:$port") >"$work/serve.log" 2>&1 &
	server=$!
	tries=0
	until bonito drive list >"$work/log" 2>&1; do
		kill -0 "$server" 2>/dev/null || fail "the server stopped"
		tries=$((tries + 1))
		[ "$tries" -lt 100 ] || fail "the server did not answer"
		sleep 0.1
	done
}

# same REMOTE LOCAL [cat options]: the drive holds exactly the local bytes.
same() {
	remote=$1 local=$2
	shift 2
	bonito cat "$@" "$remote" >"$work/got" 2>"$work/log" || fail "cannot read $remote"
	cmp -s "$work/got" "$local" || fail "$remote differs"
}

check_all() {
	same notes.md "$work/files/notes.v2"
	same notes.md "$work/files/notes.v1" --rev "$first"
	same big.bin "$work/files/big.bin"
	same "tree/a file.txt" "$work/files/tree/a file.txt"
	same tree/sub/b.json "$work/files/tree/sub/b.json"
}

install_from old "$old"
start_server
ok "old build installed and serving"

cd "$work/files"
printf 'first version\n' >notes.v1
printf 'first version\nsecond line\n' >notes.v2
# Larger than one block and than what is kept inside the database.
python3 -I -c 'import random, sys; sys.stdout.buffer.write(random.Random(1).randbytes(12 << 20))' >big.bin
printf 'a\n' >"tree/a file.txt"
printf '{"b": 1}\n' >tree/sub/b.json

bonito drive create Team >"$work/log" 2>&1 || fail "drive create"
bonito put notes.v1 notes.md >"$work/log" 2>&1 || fail "put"
first=$(bonito stat --json notes.md | python3 -I -c 'import json, sys; d = json.load(sys.stdin); d = d[0] if isinstance(d, list) else d; print(d["rev"])') || fail "stat"
bonito put --replace notes.v2 notes.md >"$work/log" 2>&1 || fail "replace"
bonito put big.bin big.bin >"$work/log" 2>&1 || fail "put a large file"
bonito put -r tree tree >"$work/log" 2>&1 || fail "put a folder"
check_all
ok "old build holds files and history"

install_from new "$new"
check_all
ok "installed the new build while the old one was serving"

stop_server
start_server
if grep -q "Made a new server" "$work/serve.log"; then fail "the new build did not find the old data"; fi
check_all
ok "new build reads every file and the earlier revision, with the same sign-in"

printf 'after\n' >after.txt
bonito put after.txt after.txt >"$work/log" 2>&1 || fail "write after the upgrade"
stop_server
start_server
same after.txt after.txt
check_all
ok "new build writes to the old data, and it survives a restart"

echo "upgrade: all checks passed"
