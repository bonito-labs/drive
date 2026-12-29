#!/bin/bash
# Run the real mount tests in one small Linux container.
#   [PKG=./internal/mount] container.sh [go test flags, e.g. -test.run TestFiles]
set -euo pipefail
cd "$(dirname "$0")/../../../.."
name=bonito-mount-test
if ! docker image inspect "$name" >/dev/null 2>&1; then
	printf '%s\n' 'FROM debian:stable-slim' \
		'RUN apt-get update && apt-get install -y --no-install-recommends fuse3 git sqlite3 ripgrep && rm -rf /var/lib/apt/lists/* && useradd -u 1000 tester' |
		docker build -t "$name" -
fi
arch=$(docker version --format '{{.Server.Arch}}')
work=$(mktemp -d "${TMPDIR:-/tmp}/mount-test.XXXXXX")
made=
trap 'if [ -n "$made" ]; then docker rm -f "$name" >/dev/null; fi; rm -rf "$work"' EXIT
GOOS=linux GOARCH="$arch" go test -c -o "$work/fuse.test" "${PKG:-./internal/mount/fuse}"
docker create --name "$name" --memory 1g --cpus 4 \
	--device /dev/fuse --cap-add SYS_ADMIN --security-opt apparmor=unconfined \
	-e BONITO_TEST_MOUNT=1 "$name" \
	timeout -s KILL 600 /fuse.test -test.v -test.timeout 8m "$@" >/dev/null
made=1
docker cp "$work/fuse.test" "$name:/fuse.test"
docker start -a "$name"
