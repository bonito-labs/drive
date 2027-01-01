#!/usr/bin/env bash
# Usage: scripts/release.sh VERSION [OUTDIR]
# BONITO_REPOSITORY=owner/name is the GitHub repository that will hold the downloads.
set -euo pipefail

die() { echo "release: $*" >&2; exit 1; }

[ $# -ge 1 ] && [ $# -le 2 ] || die "usage: scripts/release.sh VERSION [OUTDIR]"
version=${1#v}
[[ $version =~ ^[0-9][0-9A-Za-z.+-]*$ ]] || die "\"$1\" is not a version. Use one like 1.2.3."

repository=${BONITO_REPOSITORY:-}
[[ -z $repository || $repository =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]] ||
	die "BONITO_REPOSITORY must be owner/name, not \"$repository\"."

root=$(cd "$(dirname "$0")/.." && pwd)
out=${2:-$root/dist}
mkdir -p "$out"
out=$(cd "$out" && pwd)
cd "$root"

# The workflow uploads the whole directory. Keep previous builds intact.
for artifact in "$out"/bonito_*; do
	[[ -f $artifact ]] || continue
	if [[ ${artifact##*/} =~ ^bonito_([0-9][0-9A-Za-z.+-]*)(_(darwin|linux)_(amd64|arm64)\.tar\.gz|_windows_amd64\.zip|\.spdx\.json)$ ]] &&
		[[ ${BASH_REMATCH[1]} != "$version" ]]; then
		die "$artifact belongs to another release. Choose a separate output directory."
	fi
done

epoch=${SOURCE_DATE_EPOCH:-}
if [ -z "$epoch" ]; then
	epoch=$(git log -1 --format=%ct 2>/dev/null) || die "cannot read the commit date. Set SOURCE_DATE_EPOCH."
fi
[[ $epoch =~ ^[0-9]+$ ]] || die "SOURCE_DATE_EPOCH must be a number of seconds."

if command -v sha256sum >/dev/null 2>&1; then
	sha() { sha256sum "$@"; }
elif command -v shasum >/dev/null 2>&1; then
	sha() { shasum -a 256 "$@"; }
else
	die "needs sha256sum or shasum. Install one and try again."
fi

work=$(mktemp -d "${TMPDIR:-/tmp}/bonito-release.XXXXXX")
trap 'rm -rf "$work"' EXIT

# Settings from the builder's environment would change the bytes.
export CGO_ENABLED=0 GOFLAGS=-mod=readonly GOAMD64=v1 GOARM64=v8.0 GOEXPERIMENT= GOWORK=off
GOOS= GOARCH= go build -trimpath -o "$work/archive" ./packaging/archive
GOOS= GOARCH= go build -trimpath -o "$work/notices" ./packaging/notices

targets=(darwin/amd64 darwin/arm64 linux/amd64 linux/arm64 windows/amd64)
linked=$(IFS=,; echo "${targets[*]}")
# Every archive carries the licenses. This fails on one that may not ship.
"$work/notices" -targets "$linked" -out "$work/THIRD_PARTY_NOTICES"
docs=(LICENSE "$work/THIRD_PARTY_NOTICES")
if [ -f NOTICE ]; then docs+=(NOTICE); fi

names=()
for target in "${targets[@]}"; do
	os=${target%/*} arch=${target#*/}
	bin=bonito ext=tar.gz
	if [ "$os" = windows ]; then bin=bonito.exe ext=zip; fi
	name=bonito_${version}_${os}_${arch}.$ext
	echo "building $name"
	GOOS=$os GOARCH=$arch go build -trimpath -buildvcs=false \
		-ldflags "-s -w -X github.com/bonito-labs/drive/internal/cli.Version=$version" \
		-o "$work/$os-$arch/$bin" ./cmd/bonito
	files=("$work/$os-$arch/$bin" "${docs[@]}")
	if [ "$os" = windows ]; then files+=(packaging/WINDOWS.txt); fi
	"$work/archive" -out "$out/$name" -epoch "$epoch" "${files[@]}"
	names+=("$name")
done

(cd "$out" && sha "${names[@]}") >"$work/SHA256SUMS"
cp "$work/SHA256SUMS" "$out/SHA256SUMS"

published=(install.sh)
if [ -n "$repository" ]; then
	sum() { awk -v n="bonito_${version}_$1.tar.gz" '$2 == n { print $1 }' "$work/SHA256SUMS"; }
	sed -e "s/@VERSION@/$version/g" \
		-e "s|@REPOSITORY@|$repository|g" \
		-e "s/@SHA_DARWIN_ARM64@/$(sum darwin_arm64)/" \
		-e "s/@SHA_DARWIN_AMD64@/$(sum darwin_amd64)/" \
		-e "s/@SHA_LINUX_ARM64@/$(sum linux_arm64)/" \
		-e "s/@SHA_LINUX_AMD64@/$(sum linux_amd64)/" \
		packaging/homebrew/bonito.rb.tmpl >"$out/bonito.rb"
	sed "s|@REPOSITORY@|$repository|" packaging/install.sh >"$out/install.sh"
	published+=(bonito.rb)
else
	cp packaging/install.sh "$out/install.sh"
	rm -f "$out/bonito.rb"
	echo "release: BONITO_REPOSITORY is not set, so there is no formula, and install.sh downloads only from BONITO_DOWNLOAD_URL." >&2
fi

sbom=bonito_${version}.spdx.json
"$work/notices" -targets "$linked" -sbom "$out/$sbom" -version "$version" -epoch "$epoch" -sums "$work/SHA256SUMS" -repository "$repository"
(cd "$out" && sha "$sbom" "${published[@]}") >>"$out/SHA256SUMS"

echo "wrote $out"
