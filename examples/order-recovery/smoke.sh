#!/bin/bash
# Run the example against a new, private server.
set -euo pipefail
umask 077
unset CDPATH
here=$(cd "$(dirname "$0")" && pwd)
command -v jq >/dev/null || { echo "This example needs jq." >&2; exit 1; }

work=$(mktemp -d "${TMPDIR:-/tmp}/bonito-order.XXXXXXXX")
server=
cleanup() {
    if [[ -n $server ]]; then
        kill "$server" 2>/dev/null || true
        wait "$server" || true
    fi
    rm -rf -- "$work"
}
trap cleanup EXIT
trap 'exit 130' HUP INT TERM

work=$(cd "$work" && pwd)
bin=${BONITO_BIN:-}
if [[ -z $bin ]]; then
    bin="$work/bonito"
    (cd "$here/../.." && go build -o "$bin" ./cmd/bonito)
elif [[ $bin != /* ]]; then
    bin="$PWD/$bin"
fi

# Neither the server nor the writers should inherit a sign-in or a proxy.
clean=(env -i PATH="$PATH" HOME="$work" TMPDIR="$work" BONITO_HOME="$work/owner")
"${clean[@]}" "$bin" serve --listen 127.0.0.1:0 --drive Print --data "$work/server" \
    >"$work/server.log" 2>&1 &
server=$!

# Wait for the server to announce its assigned loopback port.
for ((i = 0; i < 200; i++)); do
    kill -0 "$server" 2>/dev/null || break
    if [[ -s $work/server.log ]]; then
        url=$(awk '/^Serving / {print $NF; exit}' "$work/server.log")
        if [[ $url =~ ^http://127\.0\.0\.1:[0-9]+$ ]]; then
            "${clean[@]}" /bin/bash "$here/order.sh" "$work" "$bin" "$url"
            exit
        fi
    fi
    sleep 0.05
done
echo "The temporary Bonito server did not start." >&2
exit 1
