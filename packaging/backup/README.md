# Hourly backups for a Bonito Drive server

The timer keeps the latest 24 successful backups of one **drive server**. Run it where the files live. A relay holds connection state and cannot back up a drive.

Each run writes a new database and identity files. Within a UTC day the runner hard-links the preceding snapshot's immutable large blocks, uses `bonito admin backup --check` to add new or repair damaged blocks, then runs a full `bonito admin verify` against the staged copy. Only a successful verification publishes the timestamped directory and allows older managed snapshots to be removed. Failed runs leave previously published backups in place. The next run after a UTC date change starts a fresh block set so obsolete blocks eventually leave rotation.

Plan for a complete database per generation, daily full block copies, changes and temporary staging space. Verification reads the whole backup. A run that lasts longer than an hour skips overlapping timer events. The timer catches up once after downtime. Retention counts completed backups, not elapsed hours.

## Install

These unit files target Linux with systemd, Python 3.10+, a static `bonito` user and group, `/usr/local/bin/bonito` and the `/var/lib/bonito/server` data folder used by `bonito up --domain`. Adjust the paths and account to your installation before installing. The sample `packaging/bonito.service` uses a dynamic user and a different data path. It needs a stable service account with access to both directories before using this timer.

Mount a separate local filesystem that supports hard links and directory locking at `/mnt/bonito-backups`. The unit refuses to run without the mount. If you change paths, update the unit's mount assertion, mount requirement and writable directories together. Use a dedicated private destination per server and keep an independent off-site copy. Each backup includes the server's private key. Never edit hard-linked blocks in place because other generations share them.

From this directory, run the following after confirming the backup volume is mounted.

```sh
mountpoint -q /mnt/bonito-backups || exit 1
sudo install -d -m 700 -o bonito -g bonito /mnt/bonito-backups/snapshots
sudo install -D -m 755 backup.py /usr/local/lib/bonito/backup.py
sudo install -m 644 bonito-backup.service bonito-backup.timer /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl start bonito-backup.service
sudo journalctl -u bonito-backup.service -n 30
sudo systemctl enable --now bonito-backup.timer
systemctl list-timers bonito-backup.timer
```

Change `--keep 24` in the unit to adjust retention and run `sudo systemctl daemon-reload`. Monitor service failures and the age of the newest completed snapshot. After a forced shutdown, inspect any hidden `.building-*` folders with the timer and service stopped. They are incomplete and never selected for rotation.

## Rehearse recovery

Choose a completed generation and restore to a **new** directory outside the backup volume. Pause the timer and wait for any running backup to finish so rotation cannot remove the selected generation. Substitute the actual generation below.

```sh
sudo systemctl stop bonito-backup.timer
sudo systemctl status bonito-backup.service
sudo -u bonito ls /mnt/bonito-backups/snapshots
sudo -u bonito /usr/local/bin/bonito admin restore --end-all --data /var/lib/bonito/recovery /mnt/bonito-backups/snapshots/GENERATION
sudo -u bonito /usr/local/bin/bonito admin verify --data /var/lib/bonito/recovery
sudo systemctl start bonito-backup.timer
```

`--end-all` ends sign-ins, tokens, links and invitations in the recovered copy. Review restored members and permissions before serving it. Do not start a server inside a snapshot. For an actual recovery, stop the original server before switching to the verified data and update the backup job if the server path changes.

## Tests

Run `python3 -B test_backup.py` for retention and failure tests. Set `BONITO_BIN` to the absolute path of a built Bonito binary to include an isolated local server, two backups, a restore and verification.
