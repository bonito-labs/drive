#!/bin/sh
# Usage: packaging/test-install.sh. Needs go and python3. INSTALL_SH tests another copy of the installer.
set -eu

root=$(cd "$(dirname "$0")/.." && pwd)
installer=${INSTALL_SH:-$root/packaging/install.sh}
work=$(mktemp -d "${TMPDIR:-/tmp}/bonito test.XXXXXX")
server=""
cleanup() {
	if [ -n "$server" ]; then
		kill "$server" 2>/dev/null || true
		wait "$server" 2>/dev/null || true
	fi
	rm -rf "$work"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM HUP

fail() {
	echo "FAIL: $*" >&2
	if [ -f "$work/log" ]; then sed 's/^/  | /' "$work/log" >&2; fi
	exit 1
}
ok() { echo "ok   $*"; }

export SOURCE_DATE_EPOCH="${SOURCE_DATE_EPOCH:-1700000000}"
export BONITO_REPOSITORY=example/bonito
site="$work/site"
mkdir -p "$site" "$work/tmp dir"

cmp -s "$root/sdk/python/LICENSE" "$root/LICENSE" || fail "sdk/python has no copy of LICENSE to ship"
if python3 -I -c 'import setuptools, sys; sys.exit(int(setuptools.__version__.split(".")[0]) < 77)' 2>/dev/null; then
	# A copy, so that the build leaves nothing in the tree.
	mkdir -p "$work/py/sdk" "$work/py/unpacked"
	cp "$root/LICENSE" "$work/py/"
	cp -R "$root/sdk/python" "$work/py/sdk/python"
	build='import sys; from setuptools import build_meta; getattr(build_meta, sys.argv[1])(sys.argv[2])'
	(cd "$work/py/sdk/python" && python3 -I -c "$build" build_sdist "$work/py/dist") >"$work/log" 2>&1 || fail "the SDK sdist"
	tar -xzf "$work/py/dist/"*.tar.gz -C "$work/py/unpacked"
	# The wheel is made from the sdist, as pip does, away from the repository.
	(cd "$work/py/unpacked/"* && python3 -I -c "$build" build_wheel "$work/py/dist") >"$work/log" 2>&1 || fail "the SDK wheel"
	python3 -I - "$root/LICENSE" "$work/py/dist" <<'END' >"$work/log" 2>&1 || fail "an SDK archive lacks LICENSE"
import glob, sys, tarfile, zipfile
want = open(sys.argv[1], "rb").read()
with tarfile.open(glob.glob(sys.argv[2] + "/*.tar.gz")[0]) as sdist:
    name = sdist.getnames()[0].split("/")[0] + "/LICENSE"
    assert sdist.getmember(name).isfile() and sdist.extractfile(name).read() == want, "sdist"
with zipfile.ZipFile(glob.glob(sys.argv[2] + "/*.whl")[0]) as wheel:
    name = next(n for n in wheel.namelist() if n.endswith(".dist-info/licenses/LICENSE"))
    assert wheel.read(name) == want, "wheel"
END
	ok "the Python SDK's sdist and wheel hold the license"
else
	echo "skip building the Python SDK (no setuptools 77 or newer)"
fi

# The Mac app, built with stand-ins for Apple's tools. codesign keeps what it was given to sign.
fake="$work/mac tools"
mkdir -p "$fake"
cat >"$fake/swift" <<'END'
#!/bin/sh
case "$*" in *--show-bin-path*) : >"$FAKE/Bonito"; echo "$FAKE" ;; esac
END
cat >"$fake/codesign" <<'END'
#!/bin/sh
for last; do :; done
case "$1 $last" in
	--force*.app) cp -R "$last/Contents/Resources" "$FAKE/signed" ;;
esac
END
printf '#!/bin/sh\ncp -R "$1" "$2"\n' >"$fake/ditto"
printf '#!/bin/sh\n' >"$fake/plutil"
cp "$fake/plutil" "$fake/iconutil"
chmod +x "$fake"/*
env -u CODESIGN_IDENTITY -u NOTARY_PROFILE FAKE="$fake" PATH="$fake:$PATH" \
	sh "$root/macos/build.sh" --debug "$work/mac out" >"$work/log" 2>&1 || fail "macos/build.sh"
cmp -s "$fake/signed/LICENSE" "$root/LICENSE" || fail "the signed app has no LICENSE"
grep -q "unmodified apart from import paths and source map comments" "$fake/signed/THIRD_PARTY_NOTICES" 2>/dev/null ||
	fail "the signed app has no notices"
ok "the Mac app holds the licenses when it is signed"
for v in 0.0.1 0.0.2; do
	bash "$root/scripts/release.sh" "$v" "$site/$v" >"$work/log" 2>&1 || fail "release.sh $v"
done

for f in "$site/0.0.1/"*.tar.gz "$site/0.0.1/"*.zip; do
	case $f in
		*.zip) listed=$(python3 -I -c 'import sys, zipfile; print("\n".join(zipfile.ZipFile(sys.argv[1]).namelist()))' "$f") ;;
		*) listed=$(tar -tzf "$f") ;;
	esac
	expected=$(
		echo LICENSE
		if [ -f "$root/NOTICE" ]; then echo NOTICE; fi
		echo THIRD_PARTY_NOTICES
		case $f in
			(*.zip) echo WINDOWS.txt; echo bonito.exe ;;
			(*) echo bonito ;;
		esac
	)
	[ "$(printf '%s\n' "$listed" | tr -d '\r')" = "$expected" ] || fail "unexpected files in ${f##*/}: $listed"
done
grep -qF '"spdxVersion": "SPDX-2.3"' "$site/0.0.1/bonito_0.0.1.spdx.json" || fail "no SBOM"
ok "every archive holds the licenses, and there is an SBOM"

for stale in bonito_0.0.2.spdx.json bonito_0.0.2_windows_amd64.zip bonito_0.0.2_linux_arm64.tar.gz; do
	mkdir "$site/$stale.dir"
	echo original >"$site/$stale.dir/$stale"
	if bash "$root/scripts/release.sh" 0.0.1 "$site/$stale.dir" >"$work/log" 2>&1; then
		fail "release accepted a directory containing $stale"
	fi
	grep -qF "belongs to another release" "$work/log" || fail "unexpected failure for $stale"
	grep -qx original "$site/$stale.dir/$stale" || fail "previous release changed"
done
ok "a release refuses to mix versions and leaves previous files intact"

bash "$root/scripts/release.sh" 0.0.1 "$site/again" >"$work/log" 2>&1 || fail "release.sh again"
cmp "$site/0.0.1/SHA256SUMS" "$site/again/SHA256SUMS" || fail "two builds of one version differ"
ok "a second build gives the same bytes"

for want in bonito_0.0.1.spdx.json install.sh bonito.rb; do
	grep -q "  $want\$" "$site/0.0.1/SHA256SUMS" || fail "SHA256SUMS does not list $want"
done
if command -v sha256sum >/dev/null 2>&1; then check="sha256sum -c"; else check="shasum -a 256 -c"; fi
(cd "$site/0.0.1" && $check SHA256SUMS) >"$work/log" 2>&1 || fail "SHA256SUMS does not match the files"
ok "the checksum list covers the installer and the formula"

if command -v ruby >/dev/null 2>&1; then
	mkdir "$work/brew"
	for f in "$site/0.0.1/"*.tar.gz; do tar -xzf "$f" -C "$work/brew"; done
	got=$(cd "$work/brew" && ruby -e '
		class Formula; def self.method_missing(*a, &block) block && block.call end; def self.test; end; end
		class Folder < Array; alias install push; end
		load ARGV[0]
		docs = Folder.new
		Bonito.class_eval { define_method(:doc) { docs }; define_method(:bin) { Folder.new }; define_method(:pkgshare) { Folder.new } }
		Bonito.new.install
		puts docs.sort.join(" ")' "$site/0.0.1/bonito.rb" 2>"$work/log") || fail "cannot run the formula"
	[ "$got" = "LICENSE THIRD_PARTY_NOTICES" ] || fail "the formula installs into doc: $got"
	ok "the formula installs the licenses"
else
	echo "skip formula install (no ruby)"
fi

# asks INSTALLER: what it says and which address it tries first, with no network.
mkdir "$work/offline"
printf '#!/bin/sh\nfor a; do url=$a; done\necho "asked $url" >&2\nexit 1\n' >"$work/offline/curl"
chmod +x "$work/offline/curl"
asks() {
	if env -i HOME="$work/nobody" PATH="$work/offline:/usr/bin:/bin" TMPDIR="$work/tmp dir" sh "$1" </dev/null >"$work/log" 2>&1; then
		fail "installed with no network"
	fi
}
asks "$site/0.0.1/install.sh"
grep -qx "asked https://github.com/example/bonito/releases/latest/download/SHA256SUMS" "$work/log" ||
	fail "the released installer does not download from the repository"
grep -qF 'url "https://github.com/example/bonito/releases/download/v0.0.1/' "$site/0.0.1/bonito.rb" ||
	fail "the formula does not download from the repository"
grep -qF '"downloadLocation": "https://github.com/example/bonito/releases/download/v0.0.1/' "$site/0.0.1/bonito_0.0.1.spdx.json" ||
	fail "the SBOM does not name the repository"
if grep -E '@REPOSITORY@|github\.com/bonito-labs/' "$site/0.0.1/install.sh" "$site/0.0.1/bonito.rb" "$site/0.0.1/bonito_0.0.1.spdx.json" >"$work/log"; then
	fail "another address is left in the release"
fi
ok "the installer, formula and SBOM name the repository of the build"

env -u BONITO_REPOSITORY bash "$root/scripts/release.sh" 0.0.1 "$site/nowhere" >"$work/log" 2>&1 || fail "release.sh without a repository"
grep -qF "BONITO_REPOSITORY is not set" "$work/log" || fail "a build without a repository does not say so"
[ ! -e "$site/nowhere/bonito.rb" ] || fail "a formula was made with nowhere to download from"
if grep -qF bonito.rb "$site/nowhere/SHA256SUMS"; then fail "SHA256SUMS lists a formula that was not made"; fi
if grep -E 'github\.com/(example|bonito-labs/drive/(releases|spdx))' "$site/nowhere/install.sh" "$site/nowhere/bonito_0.0.1.spdx.json" >"$work/log"; then
	fail "a build without a repository names one"
fi
for f in "$site/nowhere/install.sh" "$root/packaging/install.sh"; do
	asks "$f"
	grep -qF "this copy does not say where releases are" "$work/log" || fail "$f does not say why it cannot download"
	if grep -q "^asked " "$work/log"; then fail "$f tried to download"; fi
done
env -i HOME="$work/file home" PATH=/usr/bin:/bin TMPDIR="$work/tmp dir" BONITO_DOWNLOAD_URL="file://$(printf '%s' "$site/nowhere" | sed 's/ /%20/g')" \
	sh "$site/nowhere/install.sh" </dev/null >"$work/log" 2>&1 || fail "install from local files without a repository"
ok "without a repository nothing is downloaded, and local files still install"

if BONITO_REPOSITORY=https://example.com/x bash "$root/scripts/release.sh" 0.0.1 "$site/bad" >"$work/log" 2>&1; then
	fail "took an address that is not owner/name"
fi
grep -qF "must be owner/name" "$work/log" || fail "a bad repository is not explained"
ok "the repository must be owner/name"

: >"$work/server"
python3 -I -u -m http.server 0 --bind 127.0.0.1 --directory "$site" >"$work/server" 2>&1 &
server=$!
port=""
tries=0
while [ -z "$port" ]; do
	port=$(sed -n 's/.* port \([0-9][0-9]*\) .*/\1/p' "$work/server")
	tries=$((tries + 1))
	[ "$tries" -lt 600 ] || { cat "$work/server" >&2; fail "the file server did not start"; }
	[ -n "$port" ] || sleep 0.1
done
url="http://127.0.0.1:$port"

home="$work/a home"
bin="$home/.local/bin"
path=/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin
shell=sh
# install URL [NAME=VALUE...]
install() {
	from=$1
	shift
	env -i HOME="$home" PATH="$path" TMPDIR="$work/tmp dir" BONITO_DOWNLOAD_URL="$from" "$@" "$shell" "$installer" </dev/null >"$work/log" 2>&1
}
said() { grep -qF -- "$1" "$work/log" || fail "output lacks: $1"; }
is_version() {
	got=$("$1/bonito" version) || fail "$1/bonito does not run"
	case $got in "bonito $2 "*) ;; *) fail "wanted version $2, got: $got" ;; esac
}
no_leftovers() {
	[ -z "$(ls -A "$work/tmp dir")" ] || fail "temporary files left behind"
	[ -z "$(find "$work" -name '.bonito.new.*')" ] || fail "staged binary left behind"
}
# has_licenses FOLDER VERSION: the files of that release, whole.
has_licenses() {
	rm -rf "$work/want"
	mkdir "$work/want"
	for f in "$site/$2/"*.tar.gz; do tar -xzf "$f" -C "$work/want"; done
	for file in LICENSE THIRD_PARTY_NOTICES; do
		cmp -s "$1/$file" "$work/want/$file" || fail "$1/$file is missing or differs"
	done
	grep -q "unmodified apart from import paths and source map comments" "$1/THIRD_PARTY_NOTICES" ||
		fail "the notices lost the vendor statement"
}
docs="$home/.local/share/doc/bonito"
# refused NAME URL MESSAGE: the installed binary must survive untouched.
refused() {
	before=$(cksum <"$bin/bonito")
	if install "$2"; then fail "$1: installer succeeded"; fi
	said "$3"
	[ "$(cksum <"$bin/bonito")" = "$before" ] || fail "$1: installed binary changed"
	no_leftovers
	ok "$1"
}

mkdir -p "$home"
install "$url/0.0.1" || fail "clean install"
is_version "$bin" 0.0.1
said "export PATH=\"$bin:\$PATH\""
# The command it prints runs as pasted, here with a space in the path.
next=$(sed -n "s/^Run: \(.*\) up$/\1/p" "$work/log")
[ -n "$next" ] || fail "no command to run is printed"
env -i HOME="$home" PATH="$path" sh -c "$next version" >/dev/null 2>&1 || fail "the printed command does not run: $next"
[ "$(ls -A "$home")" = .local ] || fail "clean install touched other files in HOME"
no_leftovers
has_licenses "$docs" 0.0.1
said "Licenses are in $docs"
ok "clean install into a path with spaces, with PATH advice"

echo old >"$docs/LICENSE"
install "$url/0.0.2" PATH="$bin:$path" || fail "upgrade"
is_version "$bin" 0.0.2
has_licenses "$docs" 0.0.2
said "Run: bonito help"
no_leftovers
ok "upgrade over an existing binary"

install "$url/0.0.2" || fail "upgrade outside PATH"
said "Run: '$bin/bonito' help"
said "export PATH=\"$bin:\$PATH\""
ok "upgrade outside PATH prints the installed command"

other="$work/other \$build/bin"
install "$url/0.0.1" BONITO_INSTALL_DIR="$other/" PATH="$other:$path" || fail "clean install on PATH"
said "Run: bonito up"
install "$url/0.0.2" BONITO_INSTALL_DIR="$other" PATH="$bin:$other:$path" || fail "shadowed upgrade"
said "Run: '$other/bonito' help"
said "Another bonito takes precedence"
advice=$(sed -n 's/^  export PATH=/export PATH=/p' "$work/log")
[ "$(env -i PATH="$bin:$other:$path" sh -c "$advice
command -v bonito")" = "$other/bonito" ] || fail "PATH advice selects the wrong program"
ok "PATH advice selects the new copy even when another comes first"

install "$url/0.0.1" BONITO_VERSION=v0.0.1 || fail "BONITO_VERSION"
is_version "$bin" 0.0.1
if install "$url/0.0.1" BONITO_VERSION=9.9.9; then fail "unknown version installed"; fi
said "no checksum for version 9.9.9"
ok "BONITO_VERSION picks a version and rejects an unknown one"

install "$url/0.0.2" BONITO_INSTALL_DIR="$work/other place/bin" || fail "BONITO_INSTALL_DIR"
is_version "$work/other place/bin" 0.0.2
has_licenses "$work/other place/share/doc/bonito" 0.0.2
ok "BONITO_INSTALL_DIR with spaces"

install "$url/0.0.2" BONITO_INSTALL_DIR="$work/tools/" || fail "a folder not named bin"
has_licenses "$work/tools/bonito-licenses" 0.0.2
ok "a folder not named bin keeps the licenses inside it"

mkdir -p "$work/blocked/bin"
: >"$work/blocked/share"
if install "$url/0.0.2" BONITO_INSTALL_DIR="$work/blocked/bin"; then fail "installed without room for the licenses"; fi
said "for the licenses. Nothing was installed."
[ -z "$(ls -A "$work/blocked/bin")" ] || fail "a program was installed without its licenses"
no_leftovers
ok "no program without its licenses"

mv "$docs/LICENSE" "$docs/LICENSE.tmp"
mkdir "$docs/LICENSE"
refused "license destination is a directory" "$url/0.0.2" "cannot write the licenses"
[ ! -e "$docs/LICENSE/LICENSE" ] || fail "license copied into a directory"
rmdir "$docs/LICENSE"
mv "$docs/LICENSE.tmp" "$docs/LICENSE"

cp -R "$site/0.0.2" "$site/tampered"
for f in "$site/tampered/"*.tar.gz; do printf x >>"$f"; done
refused "tampered archive refused" "$url/tampered" "checksum mismatch"

cp -R "$site/0.0.2" "$site/cut"
for f in "$site/cut/"*.tar.gz; do
	head -c 1000 "$f" >"$work/part"
	cp "$work/part" "$f"
done
refused "half-downloaded archive refused" "$url/cut" "checksum mismatch"

cp -R "$site/0.0.2" "$site/noline"
grep -v '\.tar\.gz' "$site/0.0.2/SHA256SUMS" >"$site/noline/SHA256SUMS"
refused "missing checksum line refused" "$url/noline" "no checksum"

cp -R "$site/0.0.2" "$site/nosums"
rm "$site/nosums/SHA256SUMS"
refused "missing SHA256SUMS refused" "$url/nosums" "could not download"

mkdir "$work/fake"
printf '#!/bin/sh\nif [ "$1" = -m ]; then echo riscv64; else echo Linux; fi\n' >"$work/fake/uname"
chmod +x "$work/fake/uname"
path="$work/fake:$path"
refused "unsupported processor explained" "$url/0.0.2" "no build for riscv64 processors"
printf '#!/bin/sh\nif [ "$1" = -m ]; then echo x86_64; else echo FreeBSD; fi\n' >"$work/fake/uname"
refused "unsupported system explained" "$url/0.0.2" "no build for FreeBSD"
path=${path#"$work/fake:"}

# only TOOL...: a PATH holding the basics plus exactly these.
only() {
	rm -rf "$work/only"
	mkdir "$work/only"
	for t in sh uname mktemp rm awk sed tar gzip mkdir cp chmod mv sysctl "$@"; do
		real=$(command -v "$t") || { [ "$t" = sysctl ] && continue; fail "no $t on this machine"; }
		ln -s "$real" "$work/only/$t"
	done
}
normal=$path
for sums in sha256sum shasum; do
	command -v "$sums" >/dev/null 2>&1 || { echo "skip $sums (not on this machine)"; continue; }
	for get in curl wget; do
		command -v "$get" >/dev/null 2>&1 || { echo "skip $get with $sums (not on this machine)"; continue; }
		only "$get" "$sums"
		path="$work/only"
		rm -rf "$home"
		install "$url/0.0.2" || fail "$get with $sums"
		is_version "$bin" 0.0.2
		refused "$get with $sums installs and refuses tampering" "$url/tampered" "checksum mismatch"
		path=$normal
	done
done

if command -v dash >/dev/null 2>&1; then
	shell=dash
	rm -rf "$home"
	install "$url/0.0.2" || fail "install under dash"
	is_version "$bin" 0.0.2
	ok "runs under dash"
	shell=sh
fi

# Every prefix that stops short of the final call must do nothing.
rm -rf "$home"
mkdir -p "$home"
size=$(wc -c <"$installer")
last=$(tail -n 1 "$installer" | wc -c)
stop=$((size - last + 3))
whole=$installer
installer="$work/cut.sh"
n=1
while [ "$n" -le "$stop" ]; do
	head -c "$n" "$whole" >"$installer"
	install "$url/0.0.2" || true
	[ -z "$(ls -A "$home")" ] || fail "script cut at byte $n installed something"
	if grep -q Downloading "$work/log"; then fail "script cut at byte $n started a download"; fi
	n=$((n + 1))
done
no_leftovers
ok "script cut off at any of $stop points does nothing"

echo "install.sh: all checks passed"
