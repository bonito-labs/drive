#!/usr/bin/env bash
# Usage: test/linux/run.sh [STEP...]
# Checks a clean export of a commit on Linux, in one container, and prints a table.
# Steps: check test test-root race chaos chaos-disk fuse fuse-root apps apps-gate package image (default: all)
# Settings: REV (HEAD), CHAOS_ROUNDS (5, of one minute each), PATCH (a Python script run in the export), LOGS (a new folder), KEEP_CACHE=1 keeps the Go caches,
# OVERLAY (files of the working tree laid over the export).
set -uo pipefail

name=bonito-quality-linux
cache=bonito-quality-go
data=$name-data
image=$name:drive
root=$(cd "$(dirname "$0")/../.." && pwd)
rev=${REV:-HEAD}
chaos_rounds=${CHAOS_ROUNDS:-5}
overlay=${OVERLAY:-}
steps=${*:-check test test-root race chaos chaos-disk fuse fuse-root apps apps-gate package image}

die() { echo "linux: $*" >&2; exit 1; }
heavy=$(command -v heavy || true)
# slow COMMAND... takes one of the machine's slots for heavy work, where there are any.
slow() { if [ -n "$heavy" ]; then "$heavy" "$@"; else "$@"; fi; }

docker info >/dev/null 2>&1 || die "docker info fails; Docker must already be running."
[ -z "$(docker ps -aq --filter "name=^$name\$")" ] || die "a container named $name exists already."

src=$(mktemp -d "${TMPDIR:-/tmp}/quality-linux-src.XXXXXX")
logs=${LOGS:-$(mktemp -d "${TMPDIR:-/tmp}/quality-linux-logs.XXXXXX")}
mkdir -p "$logs"
made="" volumes="" built=""
cleanup() {
	if [ -n "$made" ]; then docker rm -f "$name" >/dev/null 2>&1; fi
	if [ -n "$built" ]; then docker image rm "$image" >/dev/null 2>&1; fi
	if [ -n "$volumes" ]; then
		docker volume rm "$data" >/dev/null 2>&1
		[ -n "${KEEP_CACHE:-}" ] || docker volume rm "$cache" >/dev/null 2>&1
	fi
	rm -rf "$src"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM HUP

commit=$(git -C "$root" rev-parse "$rev") || die "no commit $rev"
epoch=$(git -C "$root" log -1 --format=%ct "$commit")
git -C "$root" archive "$commit" | tar -x -C "$src" || die "cannot export $commit"
for f in $overlay; do cp "$root/$f" "$src/$f" || die "cannot lay $f over the export"; done
if [ -n "${PATCH:-}" ]; then (cd "$src" && python3 -I "$PATCH") || die "the patch $PATCH does not apply"; fi
volumes=1
echo "commit $commit; logs in $logs"

start_container() {
	slow docker run -d --init --name "$name" --memory 3g --cpus 4 \
		--device /dev/fuse --cap-add SYS_ADMIN --security-opt apparmor=unconfined \
		--tmpfs /disk:size=600m,mode=1777 -v "$cache:/cache" golang:1.26 sleep infinity >/dev/null || die "cannot start $name"
	made=1
	slow docker exec "$name" bash -ec '
		export DEBIAN_FRONTEND=noninteractive
		apt-get update -qq
		apt-get install -qq -y --no-install-recommends fuse3 python3 git curl sqlite3 ripgrep zip unzip attr nodejs npm ffmpeg rsync vim neovim >/dev/null
		useradd -m -u 1000 tester
		mkdir -p /cache/tester /cache/root /src
		chown tester /cache /cache/tester' >"$logs/setup.log" 2>&1 || die "setup failed, see $logs/setup.log"
	COPYFILE_DISABLE=1 tar --no-xattrs -c -C "$src" . | docker exec -i "$name" bash -ec 'tar -x --no-same-owner -C /src; chown -R tester /src' ||
		die "cannot copy the source into $name"
	docker exec -i "$name" bash -c 'cat >/usr/local/bin/remount; chmod +x /usr/local/bin/remount' <<-'EOF'
		#!/bin/bash
		# remount: mount /tmp/back on /tmp/mnt with the FUSE server, replacing an earlier mount.
		fusermount3 -u /tmp/mnt 2>/dev/null || fusermount3 -uz /tmp/mnt 2>/dev/null
		: >/tmp/fuse.ready
		BONITO_FUSE_HELPER=serve setsid /tmp/fuse.test /tmp/back /tmp/mnt >/tmp/fuse.ready 2>>/tmp/fuse.log </dev/null &
		for _ in $(seq 100); do grep -q ready /tmp/fuse.ready && exit 0; sleep 0.1; done
		cat /tmp/fuse.log >&2
		exit 1
	EOF
}

# in_box USER SCRIPT runs a script in the source tree of the container. Each user
# has its own caches, so that root leaves nothing the other cannot write.
in_box() {
	local home=/home/tester dir=tester
	if [ "$1" = root ]; then home=/root dir=root; fi
	slow docker exec -u "$1" -w /src -e HOME="$home" -e GOCACHE="/cache/$dir/build" -e GOMODCACHE="/cache/$dir/mod" \
		-e GOFLAGS="-buildvcs=false -p=4" -e SOURCE_DATE_EPOCH="$epoch" "$name" bash -ec "$2"
}

table=""
# record NAME COMMAND... runs one step and keeps its result.
record() {
	local step=$1 from=$SECONDS result=pass
	shift
	echo "== $step"
	"$@" >"$logs/$step.log" 2>&1 || result=FAIL
	table+=$(printf '%-12s %-5s %5ss' "$step" "$result" $((SECONDS - from)))$'\n'
	if [ "$result" = FAIL ]; then
		docker exec "$name" sh -c 'cat /tmp/bonito-chaos-*/log.txt 2>/dev/null' >"$logs/$step-chaos.log" 2>/dev/null
		grep -E '^ *(--- FAIL|FAIL|panic:|fatal error:)|WARNING: DATA RACE' "$logs/$step.log" | head -30
		docker info >/dev/null 2>&1 || die "docker info stopped working."
	fi
}

mount_apps='
	go test -c -o /tmp/fuse.test ./internal/mount/fuse
	rm -rf /tmp/back /tmp/mnt; mkdir /tmp/back /tmp/mnt
	echo "--- control: a local folder"
	go test -count=1 -timeout 30m ./test/apps -run TestRealApps -v -args -apps.json=/tmp/control.json || echo "control failed"
	echo "--- the FUSE mount"
	remount || exit 1
	grep " /tmp/mnt " /proc/mounts || { echo "/tmp/mnt is not mounted"; exit 1; }
	status=0
	go test -count=1 -timeout 45m ./test/apps -run TestRealApps -v -args -apps.dir=/tmp/mnt \
		-apps.baseline=/tmp/control.json -apps.reopen=remount || status=$?
	grep " /tmp/mnt " /proc/mounts || echo "the mount was gone after the checks"
	fusermount3 -uz /tmp/mnt || true
	cat /tmp/fuse.log
	exit $status'

package='
	sh packaging/test-install.sh
	sh packaging/test-upgrade.sh
	bash scripts/release.sh 0.0.0-quality /tmp/dist
	cd /tmp/dist
	sha256sum -c SHA256SUMS
	rm -rf /tmp/dist'

# chaos_run ARGS... runs each round by itself, because the test stops at its
# first failing round.
chaos_run() {
	echo "status=0
	for seed in \$(seq $chaos_rounds); do
		$* go test -count=1 -timeout 30m ./test/chaos -run Server -v -args -chaos.for 1m -chaos.round 1m -chaos.seed \$seed \$disk || status=1
	done
	exit \$status"
}

check_image() {
	slow docker build -f "$src/packaging/Dockerfile" --build-arg VERSION=0.0.0-quality -t "$image" "$src" || return 1
	built=1
	docker run -d --name "$name" --memory 3g --cpus 4 --read-only -v "$data:/data" -p 127.0.0.1::7420 "$image" >/dev/null || return 1
	made=1
	answers() {
		local i url code
		# The port may change when the container restarts.
		url=http://$(docker port "$name" 7420/tcp | head -1) || return 1
		for i in $(seq 50); do
			code=$(curl -s -o /dev/null -w '%{http_code}' "$url/v1/me")
			[ "$code" = 401 ] && break
			sleep 0.2
		done
		echo "GET /v1/me: $code"
		curl -sf -o /dev/null "$url/" && echo "GET /: console served" && [ "$code" = 401 ]
	}
	box() { docker exec -i "$name" /usr/local/bin/bonito "$@"; }
	answers && box drive create Team && printf 'kept\n' | box put - notes.md || { docker logs "$name"; return 1; }
	docker restart "$name" >/dev/null && answers || { docker logs "$name"; return 1; }
	[ "$(box cat notes.md)" = kept ] && echo "data survived the restart" || { docker logs "$name"; return 1; }
	docker rm -f "$name" >/dev/null
	docker run -d --name "$name" --memory 3g --cpus 4 --read-only -v "$data:/data" -p 127.0.0.1::7420 "$image" >/dev/null || return 1
	answers && [ "$(box cat notes.md)" = kept ] && echo "data survived a new container"
}

for step in $steps; do
	if [ "$step" != image ] && [ -z "$made" ]; then start_container; fi
	case $step in
	check) record check in_box tester 'CHECK_TIMEOUT=5m scripts/check.sh' ;;
	test) record test in_box tester 'go test -count=1 -timeout 20m ./...' ;;
	test-root) record test-root in_box root 'go test -count=1 -timeout 20m ./...' ;;
	# The store and mount race binaries together exceed 3 GiB. Keep the
	# parallel tests within each package and run one package at a time.
	race) record race in_box tester 'CGO_ENABLED=1 go test -p=1 -count=1 -race -short -timeout 20m ./...' ;;
	chaos) record chaos in_box tester "disk=; $(chaos_run)" ;;
	chaos-disk) record chaos-disk in_box tester "export BONITO_CHAOS_DISK=/disk; disk=-chaos.disk; $(chaos_run)" ;;
	fuse) record fuse in_box tester 'BONITO_TEST_MOUNT=1 go test -count=1 -timeout 10m -v ./internal/mount/fuse' ;;
	# TestNormalUser runs the test binary as another user, who cannot enter go test's own folder.
	fuse-root) record fuse-root in_box root 'go test -c -o /tmp/fuse-root.test ./internal/mount/fuse; BONITO_TEST_MOUNT=1 /tmp/fuse-root.test -test.v -test.timeout 10m' ;;
	apps) record apps in_box tester "$mount_apps" ;;
	apps-gate) record apps-gate in_box tester 'go test -count=1 -timeout 45m -v ./test/apps -run TestGate -args -apps.gate' ;;
	package) record package in_box tester "$package" ;;
	image)
		if [ -n "$made" ]; then docker rm -f "$name" >/dev/null; made=""; fi
		record image check_image
		if [ -n "$made" ]; then docker rm -f "$name" >/dev/null; made=""; fi
		;;
	*) die "unknown step $step" ;;
	esac
done

printf '\n%-12s %-5s %6s\n%s' step result time "$table"
echo "logs: $logs"
case $table in *FAIL*) exit 1 ;; esac
