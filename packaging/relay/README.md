# Operate a Bonito hosted relay pilot

One process serves several independent drive computers. Each gets its own pair of TCP ports and registration token. Enrollment uses a publicly trusted HTTPS certificate. Registration uses a separate persistent TLS identity. The joining CLI checks the drive key from its invite. The relay sees traffic timing, network addresses and byte counts and forwards encrypted drive traffic.

This is an invite-only pilot. Adding or revoking a drive briefly disconnects every drive on this instance. There is no self-service signup, billing, automatic certificate renewal or per-drive bandwidth quota. Plan capacity and monitor traffic before expanding access.

## Prepare a Linux host

Use a dedicated host with a stable address and DNS. Replace `relay.example.com` below. Install the matching Bonito binary at `/usr/local/bin/bonito`. Create a system user and group named `bonito-relay`. Install a trusted full chain and private key for the DNS name in `/etc/bonito-relay/` as shown in the [systemd unit](bonito-relay.service). Allow the service account to read them. Keep the key private and restart the unit after renewing it.

Open TCP 443 for enrollment. For each drive, allow its public port from joining clients and its control port from the drive computer. These two ports require raw TCP passthrough. Choose unused ports above 1024. The service binds all interfaces unless configured with `--bind IP` for drive traffic and `--listen IP:PORT` for enrollment.

## Issue access

Run the following from this directory. The last command prints a secret once. Share it privately with the drive owner along with the enrollment URL. Keep it out of logs and command arguments.

```sh
sudo install -m 644 bonito-relay.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo install -d -m 700 -o bonito-relay -g bonito-relay /var/lib/bonito-relay
sudo -u bonito-relay /usr/local/bin/bonito relay-service add --data /var/lib/bonito-relay --host relay.example.com --port 7421 --control-port 7422
```

Repeat the last command with a new port pair for each additional drive. Keep a private record of which owner has each public port. Start the service with at least one registration.

```sh
sudo systemctl enable --now bonito-relay
sudo systemctl status bonito-relay
```

Have the owner follow the [hosted relay setup](../../README.md#hosted-relay-pilot) with `https://relay.example.com`. Confirm that a second computer on another network can join, write a file and read it back. Verify that the owner sees the same contents.

## Revoke or recover access

Stop the service before changing registrations. Remove the drive by its public port. This revokes pending codes and the drive registration token. It does not revoke accounts on the drive itself.

```sh
sudo systemctl stop bonito-relay
sudo -u bonito-relay /usr/local/bin/bonito relay-service remove --data /var/lib/bonito-relay --port 7421
```

If an activation response was lost or credentials were exposed, add the drive again with the same ports to generate a fresh code. Start the service with `sudo systemctl start bonito-relay` if any registrations remain. The owner can enroll again with `--replace` and restart the drive with `--hosted`. Codes remain valid until used or revoked.

Keep the state directory private and persistent. It contains the registration tokens and TLS key. Restoring an older registry can reactivate revoked credentials or consumed codes. Reissue affected registrations before reopening access.
