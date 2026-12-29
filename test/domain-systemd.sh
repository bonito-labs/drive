#!/bin/sh
# Runs "bonito up --domain" on a Linux with systemd, in one privileged container,
# with a local Pebble as the certificate authority. Nothing reaches Let's Encrypt.
# Run it by hand, from the repository root; it is no part of go test:
#   BONITO_TEST_SYSTEMD=1 test/domain-systemd.sh
set -eu

[ "${BONITO_TEST_SYSTEMD:-}" = 1 ] || { echo "skipped: set BONITO_TEST_SYSTEMD=1 (needs Docker)"; exit 0; }

name=bonito-domain-systemd
image=$name:test
base=debian:bookworm-slim
domain=drive.example.test
work=$(mktemp -d "${TMPDIR:-/tmp}/domain-systemd.XXXXXX")
had_base=$(docker images -q "$base")

cleanup() {
	status=$?
	if [ "$status" != 0 ]; then
		docker exec "$name" journalctl -u bonito -n 30 --no-pager 2>/dev/null || true
	fi
	docker rm -f "$name" >/dev/null 2>&1 || true
	docker rmi "$image" >/dev/null 2>&1 || true
	[ -n "$had_base" ] || docker rmi "$base" >/dev/null 2>&1 || true
	chmod -R u+w "$work" 2>/dev/null || true
	rm -rf "$work"
}
trap cleanup EXIT
trap 'exit 130' INT TERM

step() { printf '\n== %s\n' "$*"; }
die() { echo "FAIL: $*" >&2; exit 1; }
has() { case $1 in *"$2"*) ;; *) die "expected \"$2\" in: $1" ;; esac; }
in_box() { docker exec "$name" sh -c "$1"; }

step "build"
arch=$(docker info --format '{{.Architecture}}')
case $arch in aarch64 | arm64) arch=arm64 ;; *) arch=amd64 ;; esac
CGO_ENABLED=0 GOOS=linux GOARCH=$arch go build -o "$work/bonito" ./cmd/bonito
# go install puts a build for another system under GOPATH, and only there.
for p in pebble pebble-challtestsrv; do
	(cd "$work" && GOBIN='' GOPATH="$work/gopath" CGO_ENABLED=0 GOOS=linux GOARCH=$arch go install "github.com/letsencrypt/pebble/v2/cmd/$p@v2.10.3")
done
pebble_bin=$work/gopath/bin/linux_$arch
[ -d "$pebble_bin" ] || pebble_bin=$work/gopath/bin

step "a Linux with systemd"
printf 'FROM %s\nRUN apt-get update && apt-get install -y --no-install-recommends systemd systemd-sysv ca-certificates curl openssl\nCMD ["/sbin/init"]\n' "$base" |
	docker build -q -t "$image" - >/dev/null
docker run -d --name "$name" --privileged --cgroupns=private --add-host "$domain:127.0.0.1" "$image" >/dev/null

booted() {
	for _ in $(seq 100); do
		state=$(docker exec "$name" systemctl is-system-running 2>/dev/null || true)
		case $state in running | degraded) return 0 ;; esac
		sleep 0.2
	done
	die "systemd did not start: $state"
}
booted

docker cp "$pebble_bin/pebble" "$name:/usr/local/bin/pebble"
docker cp "$pebble_bin/pebble-challtestsrv" "$name:/usr/local/bin/pebble-challtestsrv"
in_box 'mkdir -p /etc/pebble /tmp/dl && useradd -m tester && install -d -o tester /home/tester/.local /home/tester/.local/bin'
docker cp "$work/bonito" "$name:/tmp/dl/bonito"
in_box 'chmod 755 /tmp/dl/bonito && install -o tester -m 755 /tmp/dl/bonito /home/tester/.local/bin/bonito'
in_box 'cd /etc/pebble && openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -days 2 -subj /CN=pebble -addext subjectAltName=IP:127.0.0.1 -keyout api.key -out api.crt 2>/dev/null && chmod 644 api.crt'
in_box 'printf %s "{\"pebble\":{\"listenAddress\":\"127.0.0.1:14000\",\"managementListenAddress\":\"127.0.0.1:15000\",\"certificate\":\"/etc/pebble/api.crt\",\"privateKey\":\"/etc/pebble/api.key\",\"httpPort\":80,\"tlsPort\":443}}" >/etc/pebble/config.json'
in_box 'systemd-run -q --unit=challtestsrv pebble-challtestsrv -dnsserver 127.0.0.1:8053 -defaultIPv6 "" -http01 "" -https01 "" -tlsalpn01 "" -doh ""'
in_box 'systemd-run -q --unit=pebble -E PEBBLE_VA_NOSLEEP=1 -E PEBBLE_WFE_NONCEREJECT=0 pebble -config /etc/pebble/config.json -dnsserver 127.0.0.1:8053'
in_box 'curl -sf --retry 20 --retry-connrefused --retry-delay 1 --cacert /etc/pebble/api.crt https://127.0.0.1:15000/roots/0 >/usr/local/share/ca-certificates/pebble-root.crt && update-ca-certificates >/dev/null 2>&1'

acme='BONITO_ACME_URL=https://127.0.0.1:14000/dir BONITO_ACME_CA=/etc/pebble/api.crt'
serial() { in_box "echo | openssl s_client -connect 127.0.0.1:443 -servername $domain -verify_return_error 2>/dev/null | openssl x509 -noout -serial"; }

step "not root"
out=$(docker exec -u tester -e HOME=/home/tester "$name" /home/tester/.local/bin/bonito up --domain $domain 2>&1) && die "up without root worked: $out"
echo "$out"
has "$out" "sudo /home/tester/.local/bin/bonito up --domain $domain"
in_box '! test -e /etc/systemd/system/bonito.service && ! getent passwd bonito' || die "not root changed something"

step "one command"
start=$(date +%s)
line=$(in_box "$acme /tmp/dl/bonito up --domain $domain 2>/tmp/up.log") || die "up failed: $(in_box 'cat /tmp/up.log')"
in_box 'cat /tmp/up.log'
echo "$line"
echo "took $(($(date +%s) - start))s"
has "$line" "bonito join 'https://$domain/signin#"
case $(in_box 'cat /tmp/up.log') in *"Not ready"*) die "no certificate" ;; esac

step "certificate, redirect, permissions"
has "$(in_box "curl -s -o /dev/null -w '%{http_code} %{http_version}' https://$domain/v1/me")" "401 2"
has "$(in_box "curl -s -o /dev/null -w '%{http_code} %{redirect_url}' http://$domain/join")" "301 https://$domain/join"
first=$(serial)
has "$first" serial=
in_box 'systemctl is-enabled bonito && systemctl is-active bonito'
has "$(in_box 'stat -c %U:%a /var/lib/bonito /var/lib/bonito/server/acme')" "bonito:700"
has "$(in_box 'stat -c %U "/proc/$(systemctl show -p MainPID --value bonito)"')" bonito
has "$(in_box 'grep ^ExecStart /etc/systemd/system/bonito.service')" /usr/local/bin/bonito
in_box 'systemd-analyze verify /etc/systemd/system/bonito.service'

step "the line, pasted on another computer"
docker exec -u tester -e HOME=/home/tester -w /home/tester "$name" sh -c "$(printf %s "$line" | sed 's|^bonito|/home/tester/.local/bin/bonito|')"
docker exec -u tester -e HOME=/home/tester -w /home/tester "$name" sh -c 'echo hello >note && .local/bin/bonito put note /note && .local/bin/bonito cat /note'

has "$(in_box 'journalctl -u bonito -o cat')" "with you, Owner, as its owner"

step "root uses the service's server"
has "$(in_box 'bonito status')" "Server: running"
has "$(in_box 'bonito invite --me')" "bonito join 'https://$domain/signin#"
in_box 'bonito invite --role viewer >/dev/null && bonito admin verify && bonito admin drives && mkdir -p /root/backup && bonito admin backup /root/backup && bonito reach'
owned=$(in_box 'find /var/lib/bonito ! -user bonito')
[ -z "$owned" ] || die "not the service user's: $owned"

step "run twice"
line=$(in_box "/usr/local/bin/bonito up --domain $domain")
has "$line" "https://$domain/signin#"
line=$(in_box 'bonito up')
has "$line" "https://$domain/signin#"
in_box 'grep BONITO_ACME_URL /etc/systemd/system/bonito.service >/dev/null' || die "the second run lost the authority"
[ "$(serial)" = "$first" ] || die "a second certificate was ordered"

step "reboot"
docker restart "$name" >/dev/null
booted
in_box "curl -s --retry 30 --retry-all-errors --retry-delay 1 -o /dev/null -w '%{http_code}' https://$domain/v1/me" | grep -q 401 || die "not back after a restart"
[ "$(serial)" = "$first" ] || die "a new certificate after a restart"
docker exec -u tester -e HOME=/home/tester "$name" /home/tester/.local/bin/bonito cat /note

step "a domain that leads nowhere"
out=$(in_box 'bonito up --domain nowhere.example.test 2>&1')
has "$out" "Not ready: nowhere.example.test has no address"
has "$out" "https://nowhere.example.test/signin#"
has "$(in_box 'bonito status')" "Not ready: nowhere.example.test"
in_box "bonito up --domain $domain >/dev/null 2>&1"
[ "$(serial)" = "$first" ] || die "the certificate was not kept"

step "down"
out=$(docker exec -u tester -e HOME=/home/tester/other "$name" bonito down 2>&1) && die "down without root worked: $out"
has "$out" "sudo bonito down"
in_box 'bonito down'
[ "$(in_box 'systemctl is-active bonito || true')" = inactive ] || die "still running"
[ "$(in_box 'systemctl is-enabled bonito || true')" = disabled ] || die "still enabled"
has "$(in_box 'bonito up')" "https://$domain/signin#"

step "passed"
