#!/bin/sh
# Runs the built app for real, against a throwaway home, without taking the focus.
# Usage: live.sh             the end to end test
#        live.sh shots DIR   pictures the app draws of its own windows, light and dark
# APP=/path/"Bonito Drive.app" uses a build made earlier.
# ONLY="join quit" runs only those parts: e2e join signin quit window older tell kill trouble image.
set -eu
# Always use the bundled helper and keep test builds local.
unset BONITO_BIN CODESIGN_IDENTITY NOTARY_PROFILE
mac=$(cd "$(dirname "$0")/.." && pwd)
work=$(mktemp -d "${TMPDIR:-/tmp}/bonito-live.XXXXXX")
app_pid=
cli=
volume=
real_home=$HOME
# Builds keep the caches of the real home.
builder() { env -u CFFIXED_USER_HOME -u BONITO_HOME HOME="$real_home" "$@"; }

cleanup() {
    status=$?
    set +e
    [ -n "$app_pid" ] && kill "$app_pid" 2>/dev/null
    [ -n "$volume" ] && hdiutil detach -quiet "$volume"
    if [ -x "$cli" ]; then
        "$cli" unmount --all --force >/dev/null 2>&1
        "$cli" down >/dev/null 2>&1
    fi
    # What is left was started here: its id was written under $work, and its program is there too.
    for id in $(cat "$work"/*/data/server/run.json "$work"/*/data/mounts/*/mount.json 2>/dev/null | sed -n 's/.*"pid": *\([0-9]*\).*/\1/p'); do
        case $(ps -o command= -p "$id") in "$work/"*) kill -9 "$id" ;; esac
    done
    mount | grep -F " on $work/" | sed 's/^.* on \(.*\) (.*$/\1/' | while read -r folder; do umount -f "$folder"; done
    [ $status -ne 0 ] && [ -f "$work/log" ] && { echo "--- app log"; tail -60 "$work/log"; }
    # Never delete into a mount that is still there.
    if mount | grep -qF " on $work/"; then echo "Still mounted under $work; left it." >&2; else rm -rf "$work"; fi
    exit $status
}
trap cleanup EXIT
trap 'exit 130' INT TERM

if [ -n "${APP:-}" ]; then
    mkdir "$work/out" && ditto "$APP" "$work/out/Bonito Drive.app"
else
    sh "$mac/build.sh" --debug "$work/out" >"$work/build.log" 2>&1 || { tail -30 "$work/build.log"; exit 1; }
fi
app="$work/out/Bonito Drive.app/Contents/MacOS/Bonito Drive"
port=$(python3 -I -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])')

fresh() {
    export HOME="$work/$1" CFFIXED_USER_HOME="$work/$1" BONITO_HOME="$work/$1/data" BONITO_NOBROWSE=1
    export BONITO_APP_QUIET=1 BONITO_APP_LISTEN="127.0.0.1:$port"
    unset BONITO_URL BONITO_TOKEN BONITO_DRIVE BONITO_SESSION BONITO_APP_ANSWERS
    # Simulate opening the app from Finder. An agent's shell has different
    # permissions, and has to read config.json even for a guarded shutdown.
    unset CODEX_SESSION_ID CODEX_THREAD_ID GEMINI_CLI CURSOR_AGENT OPENCODE COPILOT_CLI CLAUDECODE CLAUDE_CODE_SESSION_ID
    mkdir -p "$HOME"
    # Cleanup can stop services only after we have a throwaway home.
    cli="$work/out/Bonito Drive.app/Contents/Helpers/bonito"
    folder="$HOME/Bonito/Field notes"
}

fail() { echo "FAIL: $*" >&2; exit 1; }

# wait_for SECONDS COMMAND...: until the command succeeds.
wait_for() {
    limit=$(($1 * 10)); shift
    n=0
    until "$@" >/dev/null 2>&1; do
        n=$((n + 1))
        [ $n -lt $limit ] || fail "waited for: $*"
        sleep 0.1
    done
}

start() {
    BONITO_APP_DO=$1 "$app" 2>"$work/log" &
    app_pid=$!
}

logged() { grep -q "$1" "$work/log"; }
mounted() { mount | grep -qF " on $folder ("; }
gone() { ! kill -0 "$app_pid" 2>/dev/null; }
server_pid() { sed -n 's/.*"pid": *\([0-9]*\).*/\1/p' "$BONITO_HOME/server/run.json"; }
mount_pid() { cat "$BONITO_HOME"/mounts/*/mount.json | sed -n 's/.*"pid": *\([0-9]*\).*/\1/p'; }
has() { [ "$("$cli" cat "$1" 2>/dev/null)" = "$2" ]; }
new_server() { p=$(server_pid) && [ -n "$p" ] && [ "$p" != "$old" ] && kill -0 "$p" && "$cli" ls; }
new_mount() { p=$(mount_pid) && [ -n "$p" ] && [ "$p" != "$1" ] && kill -0 "$p" && mounted; }
now() { python3 -I -c 'import time; print(time.time())'; }
since() { python3 -I -c 'import sys, time; print("%.1f s" % (time.time() - float(sys.argv[1])))' "$1"; }

if [ "${1:-}" = shots ]; then
    mkdir -p "$2"
    shots=$(cd "$2" && pwd)
    for look in light dark; do
        fresh "$look"
        export BONITO_APP_LOOK=$look
        picture="shot:$shots/w2-mac"
        start "sleep:1.5,$picture-setup-$look.png,setup:Field notes,sleep:1.5,$picture-done-$look.png,wait:$work/$look.1,open,sleep:6,$picture-console-$look.png,quit"
        wait_for 60 logged "^step wait"
        printf 'Plan for the week\n' >"$folder/plan.md"
        mkdir "$folder/Photos"
        wait_for 20 "$cli" cat plan.md
        : >"$work/$look.1"
        wait_for 60 gone
        app_pid=
        [ "$(grep -c '^shot ' "$work/log")" = 3 ] || fail "a picture is missing"
        echo "pictures: $look"
    done
    exit 0
fi

part_e2e() {
    fresh e2e
    mkdir -p "$work/in/two folder"
    echo one >"$work/in/one.txt"
    echo inside >"$work/in/two folder/inside.txt"
    start "setup:Field notes,wait:$work/add,add:$work/in/one.txt,add:$work/in/two folder,wait:$work/quit,quit"

    wait_for 60 logged "^ready Field notes"
    wait_for 10 mounted
    echo "ok: set up, and the folder is mounted: $(mount | grep -F " on $folder (")"
    [ "$(stat -f %Lp "$BONITO_HOME")" = 700 ] || fail "BONITO_HOME is open to others"

    echo "written in the folder" >"$folder/hello.txt"
    wait_for 20 has hello.txt "written in the folder"
    echo "ok: a file written there reached the server"

    old=$(server_pid)
    began=$(now)
    kill -9 "$old"
    wait_for 10 new_server
    echo "ok: server back after kill -9 in $(since "$began")"

    wait_for 10 mounted
    old=$(mount_pid)
    began=$(now)
    kill -9 "$old"
    wait_for 15 new_mount "$old"
    echo "ok: mount back after kill -9 in $(since "$began")"
    echo "after the crash" >"$folder/again.txt"
    wait_for 20 has again.txt "after the crash"
    echo "ok: the new mount takes writes"

    : >"$work/add"
    wait_for 30 has one.txt one
    wait_for 30 has "two folder/inside.txt" inside
    wait_for 10 logged "line=Added "
    echo "ok: two files dropped by script are in the drive"

    echo "just before quitting" >"$folder/last.txt"
    : >"$work/quit"
    wait_for 60 gone
    app_pid=
    logged "^quit true" || fail "the app did not say it quit"
    if mount | grep -qF " on $work/"; then fail "still mounted after quit"; fi
    left=$(pgrep -fl "$work/" || true)
    [ -z "$left" ] || fail "still running after quit: $left"
    echo "ok: quit, nothing runs and nothing is mounted"
    "$cli" up >/dev/null
    has last.txt "just before quitting" || fail "the last write is missing"
    echo "ok: the write made just before quitting is there"
    grep -E "^(do|failed|unmount|down|quit) " "$work/log" | sed "s|$work|\$work|g"
    tidy
}

said() { grep -qF -- "$1" "$work/log"; }
count() { grep -cF -- "$1" "$work/log" || true; }
free_port() { python3 -I -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])'; }
# A part gets a home and a port of its own.
part() { port=$(free_port); fresh "$1"; flags=0; }
# flag: a new file for a script to wait for, in $gate.
flag() { flags=$((flags + 1)); gate="$HOME/go$flags"; }
reached() { wait_for "${2:-60}" said "step wait(\"$1\")"; }
ended() { wait_for 90 gone; app_pid=; }
tidy() { "$cli" unmount --all --force >/dev/null 2>&1 || true; "$cli" down >/dev/null 2>&1 || true; }
processes() { pgrep -f "$work/.*Helpers/bonito $1" | wc -l | tr -d ' '; }

# Another person's server, shared on 127.0.0.1 with a certificate of its own.
owner() { env HOME="$work/owner" CFFIXED_USER_HOME="$work/owner" BONITO_HOME="$work/owner/data" "$cli" "$@"; }
owner_start() {
    mkdir -p "$work/owner"
    [ -n "${owner_port:-}" ] || { owner_port=$(free_port); share_port=$(free_port); }
    env HOME="$work/owner" CFFIXED_USER_HOME="$work/owner" BONITO_HOME="$work/owner/data" "$cli" serve \
        --listen "127.0.0.1:$owner_port" --lan "127.0.0.1:$share_port" --name studio --drive Shared 2>>"$work/owner.log" &
    owner_pid=$!
    wait_for 15 owner ls
}
owner_stop() { kill "$owner_pid"; wait "$owner_pid" 2>/dev/null || true; }
invite() { owner invite --drive Shared --role editor --json | sed -n 's/.*"link": "\(.*\)",/\1/p'; }
owner_has() { [ "$(owner cat "$1" 2>/dev/null)" = "$2" ]; }

part_join() {
    part join
    folder="$HOME/Bonito/Shared"
    owner_start
    one=$(invite) two=$(invite)
    echo "from the owner" >"$work/theirs"
    owner put "$work/theirs" theirs.txt >/dev/null
    flag; bad=$gate; flag; off=$gate; flag; end=$gate
    # The first name is the owner's, so another one is asked for.
    taken=$(owner person list | sed -n '2s/  .*//p')
    start "as:$taken,join:$one,as:Mara,join:$one,wait:$bad,join:$one,join:${one%.*}x.${one##*.},join:not a link,wait:$off,join:$two,wait:$end,quit"
    wait_for 60 logged "^ready Shared"
    wait_for 10 mounted
    wait_for 20 has theirs.txt "from the owner"
    [ "$(cat "$folder/theirs.txt")" = "from the owner" ] || fail "the owner's file is not in the folder"
    echo "from the app" >"$folder/mine.txt"
    wait_for 20 owner_has mine.txt "from the app"
    said "setup says Someone here is already called" || fail "a name that is taken"
    owner person list | grep -q "^Mara " || fail "joined under another name"
    echo "ok: joined with a name of its own, and files go both ways"
    : >"$bad"; reached "$off"
    said "setup says That invite was used or has expired." || fail "a used link"
    said "setup says That is not a Bonito link." || fail "a wrong link"
    said "setup says That is not an invite link." || fail "no link"
    owner_stop
    : >"$off"; reached "$end"
    said "setup says Cannot reach the Bonito server at" || fail "the server is off"
    echo "ok: used, wrong and unreachable links are said on the setup page"
    : >"$end"; ended
    tidy
}

part_signin() {
    part signin
    folder="$HOME/Bonito/Shared"
    owner_start
    one=$(invite) two=$(invite)
    flag; removed=$gate; flag; end=$gate
    start "as:Noor,join:$one,wait:$removed,click:Sign in to studio again…,wait:$end,quit"
    wait_for 60 logged "^ready Shared"
    wait_for 10 mounted
    owner person remove --yes Noor >/dev/null
    echo "made while signed out" >"$folder/unsent.txt"
    wait_for 30 said "line=Signed out. 1 change waits on this Mac."
    : >"$removed"; reached "$end"
    said "setup window ask studio" || fail "the click did not open the page to sign in"
    : >"$end"; ended
    said "goes out after you sign in again" || fail "quitting did not say what waits"
    flag; end=$gate
    start "as:Noor,join:$two,wait:$end,quit"
    wait_for 60 logged "^ready Shared"
    wait_for 30 owner_has unsent.txt "made while signed out"
    wait_for 20 said "line=Everything is saved"
    echo "ok: access removed: the change waited through a quit and went out after signing in again"
    : >"$end"; ended
    tidy; owner_stop

    part own
    flag; removed=$gate; flag; end=$gate
    start "setup:Field notes,wait:$removed,click:Sign in to your drive again…,wait:$end,quit"
    wait_for 60 logged "^ready Field notes"
    wait_for 10 mounted
    "$cli" token revoke "$("$cli" token list | sed -n 's/^\(tok_[a-z0-9]*\).*/\1/p' | head -1)" >/dev/null
    echo "after" >"$folder/mine.txt"
    wait_for 30 said "line=Signed out. 1 change waits on this Mac."
    : >"$removed"
    wait_for 30 has mine.txt after
    echo "ok: this Mac's own sign-in comes back with one click"
    : >"$end"; ended
    tidy
}

part_quit() {
    part sharing
    share=$(free_port)
    "$cli" serve --data "$BONITO_HOME/server" --drive "Field notes" --listen "127.0.0.1:$port" --lan "127.0.0.1:$share" 2>>"$work/shared.log" &
    shared_pid=$!
    wait_for 15 "$cli" ls
    "$cli" mount "Field notes" >/dev/null
    external_mount=$(mount_pid)
    start "setup:Field notes,sleep:11,quit"
    ended
    ! said "alert Other people use the drive" || fail "asked to stop an external server"
    [ "$(server_pid)" = "$shared_pid" ] && [ "$(mount_pid)" = "$external_mount" ] && mounted && "$cli" ls >/dev/null || fail "quit touched an external service"
    tidy
    echo "ok: quit leaves a separately started shared server and folder alone"

    part busy
    export BONITO_APP_ANSWERS="Try Again,Quit Anyway"
    flag; end=$gate
    start "setup:Field notes,wait:$end,quit"
    reached "$end"
    wait_for 10 mounted
    printf 'held open' >"$folder/held.txt"
    (exec 3<"$folder/held.txt"; exec sleep 120) &
    holder=$!
    mv "$BONITO_HOME/config.json" "$work/busy-config"
    echo '{' >"$BONITO_HOME/config.json"
    wait_for 20 logged "line=Bonito Drive is not working"
    : >"$end"; ended
    kill "$holder" 2>/dev/null || true
    if mounted; then fail "damaged config left the folder mounted"; fi
    if [ -f "$BONITO_HOME/server/run.json" ]; then fail "damaged config left the server running"; fi
    grep -qx '{' "$BONITO_HOME/config.json" || fail "quit rewrote the settings"
    mv "$work/busy-config" "$BONITO_HOME/config.json"
    [ "$(count "alert sleep still uses your drive")" = 2 ] || fail "the program that holds a file is not named"
    said "unmount $folder --force" || fail "Quit Anyway did not force"
    "$cli" up >/dev/null
    has held.txt "held open" || fail "the held file is missing"
    tidy
    echo "ok: a busy folder and damaged settings: Try Again, Quit Anyway, nothing lost"

    part logout
    folder="$HOME/Bonito/Shared"
    owner_start
    one=$(invite)
    flag; go=$gate
    start "as:Lee,join:$one,wait:$go,logout"
    wait_for 60 logged "^ready Shared"
    wait_for 10 mounted
    kill -STOP "$owner_pid"
    head -c 3000000 /dev/urandom >"$work/big"
    cp "$work/big" "$folder/big.bin"
    began=$(now)
    : >"$go"; ended
    took=$(since "$began")
    kill -CONT "$owner_pid"
    ! said "alert " && said "quit true" || fail "a logout asked something"
    [ "${took%%.*}" -lt 17 ] || fail "a logout took $took"
    echo "ok: logout with a server that hangs: no questions, gone in $took"
    flag; end=$gate
    start "wait:$end,quit"
    wait_for 60 mounted
    owner_got() { owner cat big.bin | cmp -s - "$work/big"; }
    wait_for 60 owner_got
    echo "ok: and the bytes arrive after the next start"
    : >"$end"; ended
    tidy; owner_stop
}

part_window() {
    part window
    mkdir -p "$HOME/Downloads"
    cat >"$work/session.js" <<'JS'
if (!document.querySelector("dialog.settings-window[open] main.view-people")) throw Error("People did not open");
sessionStorage.setItem("window-test-page", location.pathname);
return (await fetch("/v1/session", { method: "DELETE", headers: { "Bonito-Console": "1" } })).status;
JS
    cat >"$work/where.js" <<'JS'
const settings = document.querySelector("dialog.settings-window[open]");
if (!settings?.querySelector("main.view-people")) throw Error("People did not reopen");
settings.querySelector(".settings-close").click();
for (let i = 0; i < 50 && settings.open; i++) await new Promise((r) => setTimeout(r, 50));
if (settings.open || location.pathname !== sessionStorage.getItem("window-test-page")) throw Error("Lost the workspace");
return "people " + (await fetch("/v1/me")).status;
JS
    cat >"$work/download.js" <<'JS'
document.querySelector(`a[href^="/files/"]`).click();
await new Promise((r) => setTimeout(r, 1500));
[...document.querySelectorAll(".row a")].find((a) => a.textContent.includes("small.txt")).click();
await new Promise((r) => setTimeout(r, 1500));
document.querySelector('[aria-label="More actions"]').click();
await new Promise((r) => setTimeout(r, 300));
[...document.querySelectorAll("button")].find((b) => b.textContent.trim() === "Download").click();
const other = Object.assign(document.createElement("a"), { href: "https://example.com/elsewhere", target: "_blank" });
document.body.append(other);
other.click();
JS
    cat >"$work/upload.js" <<'JS'
document.querySelector(`a[href^="/files/"]`).click();
await new Promise((r) => setTimeout(r, 1500));
const bytes = new Uint8Array(200 << 20);
for (let i = 0; i < bytes.length; i++) bytes[i] = (Math.imul(i, 2654435761) >>> 24) ^ (i >>> 16);
const { sha256Hex } = await import("/assets/lib/sha256.js");
const expected = await sha256Hex(bytes);
// Hold one real block until the app has cancelled Quit and hidden the window.
const blocked = new Promise((ready) => {
    const send = window.fetch;
    window.fetch = async (url, init) => {
        if (init?.method === "POST" && String(url).endsWith("/blocks/missing")) {
            window.fetch = send;
            const gate = new Promise((resolve) => { window.resumeUpload = resolve; });
            ready();
            await gate;
        }
        return send.call(window, url, init);
    };
});
const transfer = new DataTransfer();
transfer.items.add(new File([bytes], "big.bin"));
const input = document.querySelector("input[type=file]");
input.files = transfer.files;
input.dispatchEvent(new Event("change", { bubbles: true }));
await blocked;
return "upload held " + expected;
JS
    cat >"$work/resume.js" <<'JS'
window.resumeUpload();
delete window.resumeUpload;
return "upload resumed";
JS
    export BONITO_APP_ANSWERS="Keep Uploading"
    flag; go=$gate; flag; ask=$gate; flag; close=$gate; flag; end=$gate
    start "setup:Field notes,wait:$go,open,sleep:4,click:Invite Someone…,sleep:3,js:$work/session.js,click:Open Field notes,sleep:5,js:$work/where.js,js:$work/download.js,sleep:3,js:$work/upload.js,wait:$ask,quit,wait:$close,close,js:$work/resume.js,wait:$end,quit"
    wait_for 60 logged "^ready Field notes"
    wait_for 10 mounted
    echo small >"$folder/small.txt"
    wait_for 20 has small.txt small
    : >"$go"
    reached "$ask" 120
    expected=$(sed -n 's/^js upload held \([0-9a-f]\{64\}\)$/\1/p' "$work/log")
    [ -n "$expected" ] || fail "the upload did not reach the block request"
    wait_for 10 logged "^uploads 1$"
    : >"$ask"
    wait_for 20 logged "^quit "
    said "alert 1 file is still uploading." && said "quit false" || fail "quitting during an upload"
    "$cli" token list | grep -q "Bonito Drive on Mac" || fail "the window's access has no name of its own"
    said "js 204" && said "js people 200" || fail "the ended session did not come back to People over the same workspace"
    [ "$(cat "$HOME/Downloads/small.txt")" = small ] || fail "the download"
    said "open outside https://example.com/elsewhere" || fail "a link to another site"
    ! logged "^uploads 0$" || fail "the upload ended while a block was held"
    : >"$close"
    reached "$end"
    said "step close" && said "js upload resumed" || fail "the upload did not resume in the hidden window"
    wait_for 180 logged "^uploads 0$"
    began=$(now)
    ! said "window gone" || fail "the page went before the upload ended"
    wait_for 100 said "window gone"
    took=$(since "$began")
    "$cli" cat big.bin | python3 -I -c 'import hashlib, sys
data = sys.stdin.buffer.read()
ok = len(data) == 200 << 20 and all(data[i] == ((i * 2654435761 & 0xffffffff) >> 24 ^ i >> 16) & 255 for i in range(0, len(data), 99991))
sys.exit(not ok or hashlib.sha256(data).hexdigest() != sys.argv[1])' "$expected" || fail "the 200 MB file differs"
    echo "ok: window: session, download, outside link, 200 MB finished after closing, page gone $took later"
    : >"$end"; ended
    tidy
}

part_older() {
    part older
    mkdir "$work/old"
    (cd "$mac/.." && builder env CGO_ENABLED=0 go build -ldflags "-X github.com/bonito-labs/drive/internal/cli.Version=0.0.9" -o "$work/old/bonito" ./cmd/bonito)
    "$work/old/bonito" up --drive "Field notes" >/dev/null --listen "127.0.0.1:$port"
    "$work/old/bonito" mount "Field notes" >/dev/null
    kill -STOP "$(server_pid)"
    echo "unsent" >"$folder/unsent.txt"
    kill -CONT "$(server_pid)"
    old_server=$(server_pid)
    old_mount=$(mount_pid)
    flag; end=$gate
    start "wait:$end,quit"
    wait_for 30 said "An older Bonito is running"
    wait_for 20 has unsent.txt unsent
    : >"$end"; ended
    [ "$(server_pid)" = "$old_server" ] && [ "$(mount_pid)" = "$old_mount" ] && mounted || fail "the old services were replaced"
    tidy
    flag; end=$gate
    start "wait:$end,quit"
    # The folder appears in the mount table before mount.json has the new PID.
    wait_for 30 new_mount "$old_mount"
    wait_for 20 has unsent.txt unsent
    case $(ps -o command= -p "$(mount_pid)") in "$work/out/"*) ;; *) fail "the new mount did not start" ;; esac
    : >"$end"; ended
    if mounted || [ -f "$BONITO_HOME/server/run.json" ]; then fail "the new services were left running"; fi
    echo "ok: external services wait for manual restart, the change is kept"
    tidy
}

part_tell() {
    part tell
    flag; look=$gate; flag; end=$gate
    start "setup:Field notes,wait:$look,menu,click:plan.txt has a second version…,sleep:4,wait:$end,quit"
    wait_for 60 logged "^ready Field notes"
    wait_for 10 mounted
    for i in 1 2 3 4 5 6 7 8 9 10; do
        mkdir "$folder/d$i"
        for j in $(seq 21); do echo x >"$folder/d$i/$j"; done
    done
    echo first >"$folder/plan.txt"
    wait_for 60 has plan.txt first
    wait_for 60 has d10/21 x
    url=$(sed -n 's/.*"url": *"\([^"]*\)".*/\1/p' "$BONITO_HOME/server/run.json")
    for i in 1 2 3 4 5 6 7 8 9 10; do
        token=$("$cli" token create --kind agent --label "Helper $i" --drive "Field notes" --json | sed -n 's/.*"secret": *"\([^"]*\)".*/\1/p')
        BONITO_URL=$url BONITO_TOKEN=$token "$cli" rm -r "d$i" >/dev/null 2>&1 || true
    done
    wait_for 40 logged "^notify "
    echo theirs >"$work/theirs"
    rev=$("$cli" stat plan.txt | sed -n 's/^rev: *//p')
    echo mine | "$cli" put --replace - plan.txt >/dev/null
    "$cli" put --base "$rev" --on-conflict copy "$work/theirs" plan.txt >/dev/null
    wait_for 40 said "notify plan.txt has a second version"
    sleep 12
    [ "$(count "notify ")" = 2 ] && [ "$(grep '^notify ' "$work/log" | head -1 | grep -o 'wants to delete' | wc -l | tr -d ' ')" = 10 ] || fail "told more than once, or not together"
    : >"$look"; reached "$end"
    said "page /needs/" || fail "the entry did not open the second versions"
    echo "ok: ten holds make one notice, a second version one more, and the menu opens its page"
    : >"$end"; ended
    tidy
}

part_kill() {
    for delay in 0.4 1.5; do
        part "kill$delay"
        start "setup:Field notes"
        sleep "$delay"
        kill -9 "$app_pid"; wait "$app_pid" 2>/dev/null || true
        sleep 3
        flag; end=$gate
        start "setup:Field notes,wait:$end,quit"
        reached "$end"
        wait_for 10 mounted
        [ "$(processes serve)" = 1 ] && [ "$(processes mount-process)" = 1 ] || fail "a second server or mount after kill -9"
        : >"$end"; ended
        tidy
    done
    echo "ok: the app killed during setup: the next start makes no second server or mount"

    part two
    flag; end=$gate
    start "setup:Field notes,wait:$end,quit"
    wait_for 60 logged "^ready Field notes"
    BONITO_APP_DO="quit" "$app" 2>"$work/second.log" &
    second=$!
    second_gone() { ! kill -0 "$second" 2>/dev/null; }
    wait_for 10 second_gone
    grep -q "^already running" "$work/second.log" || fail "a second copy ran"
    [ "$(processes app)" = 1 ] && mounted || fail "the second copy touched something"
    echo "ok: a second copy leaves at once"
    : >"$end"; ended
    tidy
}

part_image() {
    part image
    builder sh "$mac/build.sh" --debug --dmg "$work/disk" >"$work/image.log" 2>&1 || { tail -30 "$work/image.log"; fail "no disk image"; }
    volume=$(hdiutil attach -nobrowse -noautoopen -readonly "$work/disk/Bonito Drive.dmg" 2>/dev/null | sed -n 's/^.dev.*Apple_HFS[[:space:]]*//p')
    [ -n "$volume" ] || fail "the image does not open"
    [ "$(readlink "$volume/Applications")" = /Applications ] || fail "the image has no link to /Applications"
    BONITO_APP_DO="menu,quit" "$volume/Bonito Drive.app/Contents/MacOS/Bonito Drive" 2>"$work/log" &
    app_pid=$!
    ended
    said "setup window misplaced" || fail "it does not say to move it"
    ! grep "^menu " "$work/log" | grep -q "Open at Login" || fail "it offers to open at login from the image"
    [ ! -e "$BONITO_HOME" ] || fail "it started something from the image"
    hdiutil detach -quiet "$volume"; volume=
    echo "ok: from the disk image it says to move it, and starts nothing"
}

part_trouble() {
    part trouble
    owner_start
    one=$(invite)
    flag; end=$gate
    start "setup:Field notes,as:Kim,join:$one,wait:$end,quit"
    reached "$end"
    : >"$end"; ended
    # A server that hangs keeps the app from hearing what it has started itself.
    kill -STOP "$owner_pid"
    start "" ; wait_for 30 logged "^do up"
    kill -TERM "$app_pid" 2>/dev/null || true; wait "$app_pid" 2>/dev/null || true
    app_pid=
    # The helper can outlive the killed app and mount a folder after tidy.
    # A new app must leave a folder it did not start alone.
    [ "$HOME" = "$work/trouble" ] && [ "$BONITO_HOME" = "$HOME/data" ] || fail "wrong home before the startup check"
    up_finished() { [ "$(processes 'up --json')" = 0 ]; }
    wait_for 60 up_finished
    tidy
    if mount | grep -qF " on $HOME/"; then fail "a folder was still mounted before restarting"; fi
    [ "$(processes serve)" = 1 ] || fail "a server was left before restarting"
    start "sleep:0.3,quit"
    ended
    logged "^do up" || fail "it was not starting when it quit"
    kill -CONT "$owner_pid"
    if mount | grep -qF " on $HOME/"; then fail "a folder is left after quitting while starting"; fi
    [ "$(processes serve)" = 1 ] || fail "a server is left after quitting while starting"
    echo "ok: quitting while a server hangs leaves nothing running"
    owner_stop

    part gone
    "$cli" up --drive "Field notes" --listen "127.0.0.1:$port" >/dev/null
    "$cli" drive create Side >/dev/null
    mkdir "$work/project"
    echo note >"$work/project/notes.txt"
    : >"$work/project/$(printf 'Icon\r')"
    : >"$work/project/$(printf 'two\nlines')"
    side="$HOME/Bonito/Side"
    flag; go=$gate; flag; again=$gate; flag; end=$gate
    start "wait:$go,add:$work/project,sleep:4,menu,wait:$again,wait:$end,quit"
    side_on() { mount | grep -qF " on $side ("; }
    wait_for 60 mounted; wait_for 60 side_on
    : >"$go"
    wait_for 30 has project/notes.txt note
    wait_for 10 said "1 file was not added. twolines: File names cannot contain"
    echo "ok: one bad name does not hold back the rest of a dropped folder"
    reached "$again"
    mv "$BONITO_HOME/config.json" "$work/config.json"
    echo "{" >"$BONITO_HOME/config.json"
    wait_for 20 logged "line=Bonito Drive is not working"
    mv "$work/config.json" "$BONITO_HOME/config.json"
    wait_for 60 sh -c "tail -4 '$work/log' | grep -q 'line=Everything is saved'"
    echo "ok: a damaged config is said, and is over when it is whole again"
    kill -STOP "$(server_pid)"
    echo late >"$side/late.txt"
    "$cli" drive delete --yes Side >/dev/null 2>&1 &
    deleting=$!
    kill -CONT "$(server_pid)"
    wait "$deleting" || true
    : >"$again"
    wait_for 40 sh -c "tail -6 '$work/log' | grep -q 'needs=.*Side is not there any more\|mounts=.\"Field notes:on\".$'"
    : >"$end"; ended
    echo "ok: a deleted drive is said or its empty folder goes"
    tidy
}

for name in ${ONLY:-e2e join signin quit window older tell kill trouble image}; do
    port=$(free_port)
    "part_$name"
done
