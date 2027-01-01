#!/bin/sh
# The gate every change passes before it lands on main. Keep it under two minutes.
set -eu
cd "$(dirname "$0")/.."
unformatted=$(gofmt -l cmd internal test bench 2>/dev/null || true)
[ -z "$unformatted" ] || { echo "Run gofmt on:"; echo "$unformatted"; exit 1; }
go vet ./...
# Several packages at once are compiled and not linked. scripts/release.sh links every target.
for target in darwin/arm64 linux/amd64 linux/arm64 windows/amd64; do
	GOOS=${target%/*} GOARCH=${target#*/} go build ./cmd/... ./internal/... ./web
done
# A killed process still loses nothing without it, and the tests spend most of their time waiting for the disk.
export BONITO_TEST_NO_SYNC=1
# The tests of internal/cli change the environment, so they run one by one and take longer than all others together.
# Four processes share them. The last takes whatever the others leave out.
out=$(mktemp -d)
trap 'rm -rf "$out"' EXIT
part() {
	name=$1
	shift
	{ go test -short -timeout "${CHECK_TIMEOUT:-90s}" "$@" >"$out/$name" 2>&1 || echo "$name" >>"$out/failed"; } &
}
vfs=$(go list ./internal/mount/vfs)
# TestHostile and FuzzSlow measure wall time. Keep the parallel CLI and VFS
# tests off the runner's cores while the merge package checks its time limits.
part merge ./internal/merge
wait
part cli-1 -run '^TestExportGit' ./internal/cli
part cli-2 -run '^Test[L-P]' ./internal/cli
part cli-3 -run '^Test[Q-T]' ./internal/cli
part cli-4 -skip '^Test(ExportGit|[L-T])' ./internal/cli
# VFS tests wait on timers. Let parallel tests overlap even on one core.
# Split only at top-level names so each test keeps all its subtests.
vfs_first='^Test[A-M]'
part vfs-1 -parallel 4 -run "$vfs_first" "$vfs"
part vfs-2 -parallel 4 -skip "$vfs_first" "$vfs"
part others $(go list ./... | grep -Ev '/internal/(cli|merge)$' | grep -Fvx "$vfs")
wait
cat "$out"/merge "$out"/others "$out"/cli-* "$out"/vfs-*
[ ! -e "$out/failed" ]
