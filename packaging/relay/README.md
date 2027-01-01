# Operate a Bonito hosted relay

One Linux process can serve several independent drives. Each drive has a port pair and registration token. The joining CLI pins the drive key from its invite. The relay sees connection metadata and forwards encrypted drive traffic.

## Deploy with systemd

Use a dedicated host with a stable address. Point a DNS name directly at it. Install the matching Linux Bonito binary at `/usr/local/bin/bonito` and create a system user and group named `bonito-relay`. The [unit](bonito-relay.service) creates a private state directory on first start. It can start with zero drives.

Allow TCP 443 for enrollment and automatic HTTPS. The unit uses `--domain`, which accepts the ACME subscriber terms and obtains and renews a certificate through autocert. Keep 443 directly reachable for TLS challenges. To supply an existing certificate instead, replace `--domain ${RELAY_DOMAIN}` in the unit with `--cert /path/to/fullchain.pem --key /path/to/privkey.pem`, grant the service account read access, and restart after renewing it.

From this directory, copy the example once and replace the example domain before starting the service.

```sh
sudo install -d -m 755 /etc/bonito-relay
sudo install -m 600 relay.env.example /etc/bonito-relay/relay.env
sudoedit /etc/bonito-relay/relay.env
sudo install -m 644 bonito-relay.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now bonito-relay
sudo systemctl status bonito-relay
```

The [example configuration](relay.env.example) defaults to invite-only. Configuration edits require a restart. Adding or revoking individual drives takes effect immediately while other drives stay online.

## Choose how people register

**Self-service.** Set `SIGNUP_HOST` to the same DNS name as `RELAY_DOMAIN`. Open TCP ports 17000 through 17063 with the example settings. Each slot uses two consecutive ports starting at `FIRST_PORT`. Allow raw TCP traffic from clients to the first port and from drive computers to the second. Keep this range outside the host's ephemeral port range. With the default 32 slots, registrations beyond capacity receive HTTP 503.

Anyone who can reach the service can claim a slot without an account when signup is enabled. Attempts are limited to three per minute per IPv4 address or IPv6 /64 and 30 per minute overall. These counters reset on restart. Monitor usage and keep signup disabled if you need verified owners. Clearing `SIGNUP_HOST` disables new public registrations.

Unused self-service signups expire after `SIGNUP_TTL` (CLI `--signup-ttl`, default `24h`, minimum `1s`). Cleanup runs at least once per minute, even when new signups are disabled. After a restart or a busy port clears, a new listener allows up to 30 seconds for a retry before an overdue signup can expire. A drive keeps its assignment after the first authenticated connection, however long it stays offline. Operator invitations and assignments created before expiry tracking stay reserved until revoked.

**Operator invitations.** Reserve two unused ports outside the signup range and allow the same raw TCP traffic. Run the following on the server, replacing the example host. The command prints a one-time code. Deliver it privately with the HTTPS service URL. Codes remain valid until used or revoked.

```sh
sudo -u bonito-relay /usr/local/bin/bonito relay-service add --data /var/lib/bonito-relay --host relay.example.com --port 7421 --control-port 7422
```

Have owners follow the [hosted relay setup](../../docs/hosting.md#hosted-relay-pilot). Verify that a second computer on another network can join and write a file that the drive owner can read.

## Monitor and revoke

Run these on the relay host. The first command prints public and control addresses. The second prints aggregate Prometheus metrics for allocated drives, active streams, waiting hosts, registrations, encrypted bytes, rejections and pairing timeouts. Counters reset on restart. The commands use an authenticated loopback listener. No public monitoring or management endpoint is enabled.

```sh
sudo -u bonito-relay /usr/local/bin/bonito relay-service list --data /var/lib/bonito-relay
sudo -u bonito-relay /usr/local/bin/bonito relay-service metrics --data /var/lib/bonito-relay
```

If an assigned port is busy at startup, the other drives still start. The live list marks the affected addresses with `(port busy, retrying)`. The gauge `bonito_relay_unavailable_drives` counts affected drives. Retries start after half a second and back off to 30 seconds. Free the port to restore access without restarting the service. Removing the assignment cancels the retry.

Each drive allows 256 concurrent public TCP connections by default, including clients waiting for a host. Set `MAX_CONNECTIONS` (CLI `--max-connections`) from 1 to 65535. Additional clients are disconnected at capacity. A single agent can use multiple connections. The limit applies separately to each drive, including new registrations.

Size the relay host for both ends of each stream. Allow up to `2 × MAX_CONNECTIONS + 64 + 2` sockets per drive for traffic, host registrations and listeners, plus headroom for enrollment, monitoring and other files. For example, 32 drives at 1,024 connections can use 67,648 sockets, exceeding the unit's 65,536 file descriptor limit. Raise `LimitNOFILE` in a systemd override and check memory, CPU and the drive host's socket budget before raising concurrency. Test the intended load before rollout.

The default bandwidth cap is 10 MiB/s per drive across all streams and both directions. Set `BYTES_PER_SECOND=0` for unlimited throughput. This limits transfer rate. There is no monthly data allowance or billing system.

To disconnect and revoke one drive, use its public port. This also invalidates pending enrollment codes for that registration. It leaves accounts on the drive intact.

```sh
sudo -u bonito-relay /usr/local/bin/bonito relay-service remove --data /var/lib/bonito-relay --port 7421
```

For lost credentials, revoke and reissue the registration. The owner can run `relay-connect --replace` and restart with `--hosted`. Keep the state directory private and persistent. It contains registration tokens, TLS keys and temporary operator credentials. Restoring an older registry may reactivate revoked registrations or consumed codes. Reissue affected registrations before reopening access.
