#!/bin/sh
# Installs bonito. Settings: BONITO_VERSION, BONITO_INSTALL_DIR, BONITO_DOWNLOAD_URL.
# Everything runs inside main, so a download cut off halfway runs none of it.
main() {
	set -eu

	say() { printf '%s\n' "$*"; }
	die() { printf 'bonito install: %s\n' "$*" >&2; exit 1; }
	have() { command -v "$1" >/dev/null 2>&1; }

	fetch() {
		if have curl; then
			curl -fsSL --retry 2 -o "$2" "$1"
		elif have wget; then
			wget -q -O "$2" "$1"
		else
			die "needs curl or wget. Install one and run this again."
		fi
	}

	digest() {
		if have sha256sum; then
			sha256sum <"$1"
		elif have shasum; then
			shasum -a 256 <"$1"
		else
			die "needs sha256sum or shasum to check the download. Install one and run this again."
		fi
	}

	cleanup() {
		if [ -n "$work" ]; then rm -rf "$work"; fi
		if [ -n "$staged" ]; then rm -f "$staged"; fi
	}

	work="" staged=""

	# The release script writes the repository here, as owner/name.
	repository=@REPOSITORY@
	releases=""
	case $repository in
		@*) ;;
		*) releases=https://github.com/$repository/releases ;;
	esac

	system=$(uname -s)
	machine=$(uname -m)
	case $system in
		Darwin) os=darwin ;;
		Linux) os=linux ;;
		MINGW*|MSYS*|CYGWIN*|Windows_NT)
			die "This installer is for macOS and Linux. On Windows x64, get bonito_<version>_windows_amd64.zip and SHA256SUMS from the same build.${releases:+ See $releases.} Verify the ZIP, extract it and open WINDOWS.txt."
			;;
		*) die "there is no build for $system.${releases:+ Download one from $releases}" ;;
	esac
	case $machine in
		x86_64 | amd64) arch=amd64 ;;
		arm64 | aarch64) arch=arm64 ;;
		*) die "there is no build for $machine processors. Builds exist for x86_64 and arm64." ;;
	esac
	# A shell under Rosetta reports x86_64 on an Apple chip.
	if [ "$os" = darwin ] && [ "$arch" = amd64 ] && [ "$(sysctl -n sysctl.proc_translated 2>/dev/null || true)" = 1 ]; then
		arch=arm64
	fi

	dir=${BONITO_INSTALL_DIR:-}
	if [ -z "$dir" ]; then
		[ -n "${HOME:-}" ] || die "HOME is not set. Set BONITO_INSTALL_DIR to the folder to install into."
		dir=$HOME/.local/bin
	fi
	case $dir in
		/*) ;;
		*) dir=$(pwd)/$dir ;;
	esac
	while [ "$dir" != / ] && [ "${dir%/}" != "$dir" ]; do dir=${dir%/}; done

	version=${BONITO_VERSION:-}
	version=${version#v}
	base=${BONITO_DOWNLOAD_URL:-}
	base=${base%/}
	[ -n "$base$releases" ] ||
		die "this copy does not say where releases are. Use the install.sh that comes with a release, or set BONITO_DOWNLOAD_URL to the folder that holds SHA256SUMS and the archives. Nothing was installed."
	if [ -n "$base" ]; then
		from=$base
	elif [ -n "$version" ]; then
		from=$releases/download/v$version
	else
		from=$releases/latest/download
	fi

	work=$(mktemp -d "${TMPDIR:-/tmp}/bonito-install.XXXXXX") || die "cannot make a temporary folder. Check TMPDIR."
	trap cleanup EXIT
	trap 'exit 130' INT
	trap 'exit 143' TERM HUP

	fetch "$from/SHA256SUMS" "$work/SHA256SUMS" ||
		die "could not download $from/SHA256SUMS. Check the address, the version and your network."

	# The line for this system, as: checksum name
	line=$(awk -v want="$version" -v tail="_${os}_${arch}.tar.gz" '
		index($2, "bonito_") == 1 && length($2) > 7 + length(tail) && substr($2, length($2) - length(tail) + 1) == tail {
			v = substr($2, 8, length($2) - 7 - length(tail))
			if (want == "" || v == want) { print $1, $2; exit }
		}' "$work/SHA256SUMS")
	[ -n "$line" ] || die "SHA256SUMS has no checksum for ${version:+version $version on }$os $arch. Nothing was installed."
	expected=${line%% *}
	name=${line#* }
	case $name in
		*[!0-9A-Za-z._+-]*) die "SHA256SUMS holds a strange file name. Nothing was installed." ;;
	esac
	if [ -z "$version" ]; then
		version=${name#bonito_}
		version=${version%"_${os}_${arch}.tar.gz"}
		# A newer release may appear between the two downloads.
		if [ -z "$base" ]; then from=$releases/download/v$version; fi
	fi

	say "Downloading bonito $version for $os $arch"
	fetch "$from/$name" "$work/$name" || die "could not download $from/$name. Run this again."
	actual=$(digest "$work/$name")
	actual=${actual%% *}
	[ "$actual" = "$expected" ] ||
		die "checksum mismatch for $name. The file is damaged or was changed. Nothing was installed. Run this again, and report it if it repeats."

	mkdir "$work/files"
	tar -xzf "$work/$name" -C "$work/files" || die "could not unpack $name. Nothing was installed."
	for file in bonito LICENSE THIRD_PARTY_NOTICES; do
		[ -f "$work/files/$file" ] || die "$name has no $file. Nothing was installed."
	done
	case ${dir%/} in
		*/bin) prefix=${dir%/}; docs=${prefix%/bin}/share/doc/bonito ;;
		*) docs=${dir%/}/bonito-licenses ;;
	esac

	mkdir -p "$dir" || die "cannot create $dir. Set BONITO_INSTALL_DIR to a folder you can write."
	[ ! -d "$dir/bonito" ] || die "$dir/bonito is a folder. Move it, or set BONITO_INSTALL_DIR."
	next=up
	if [ -f "$dir/bonito" ]; then next=help; fi
	staged=$dir/.bonito.new.$$
	cp "$work/files/bonito" "$staged" || die "cannot write to $dir. Set BONITO_INSTALL_DIR to a folder you can write."
	chmod 755 "$staged"
	"$staged" version >/dev/null || die "the downloaded program does not run here. Nothing was installed."
	mkdir -p "$docs" || die "cannot create $docs for the licenses. Nothing was installed. Set BONITO_INSTALL_DIR to a folder you can write."
	for file in LICENSE THIRD_PARTY_NOTICES NOTICE; do
		[ -f "$work/files/$file" ] || continue
		[ ! -d "$docs/$file" ] && cp "$work/files/$file" "$docs/$file" && chmod 644 "$docs/$file" ||
			die "cannot write the licenses to $docs. The program was not changed."
	done
	mv -f "$staged" "$dir/bonito" || die "cannot replace $dir/bonito. The program was not changed."
	staged=""

	say "Installed bonito $version to $dir/bonito"
	say "Licenses are in $docs"
	case $(command -v bonito || true) in
		"$dir/bonito") say "Run: bonito $next" ;;
		*)
			# The line to run has to work as pasted, without the PATH.
			program=$dir/bonito
			case $program in
				*[!A-Za-z0-9/._-]*) program="'$(printf '%s' "$program" | sed "s/'/'\\\\''/g")'" ;;
			esac
			say "Run: $program $next"
			case $dir in
				*:*) say "A folder containing ':' cannot be added to PATH. Use the full path above."; return 0 ;;
			esac
			case ":${PATH:-}:" in
				*":$dir:"*) say "Another bonito takes precedence on your PATH." ;;
				*) say "$dir is not on your PATH." ;;
			esac
			say "To type just bonito in this terminal, paste:"
			escaped=$(printf '%s' "$dir" | sed 's/["$`\\]/\\&/g')
			say "  export PATH=\"$escaped:\$PATH\""
			say "To keep that, add the same line to your shell's startup file."
			;;
	esac
}

main "$@"
