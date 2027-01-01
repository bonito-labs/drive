# Hosting and sharing Bonito Drive

[Install Bonito](../README.md#download) on each computer you want to connect. [Version 0.2.0](releases/v0.2.0.md) includes relay connections, browser setup and persistent drive provisioning.

| What you want | Where to start |
| --- | --- |
| Give a second device or a teammate access on your network | [Send a one-time invitation](#add-another-computer-or-person) |
| Keep working while your laptop is closed | [Deploy on Render](../packaging/render/README.md) or [run your own server](#run-it-on-a-server) |
| Reach a running computer on another network | [Connect through a relay](#connect-through-a-bonito-relay) |
| Use shared storage across your own computers | [Connect a Supabase project or S3 bucket](#use-it-on-several-computers-without-a-server) |
| Give a teammate a drive on a server you manage | [Provision a persistent drive](#give-someone-a-persistent-drive) |
| Let teammates sign in and approve agent access in a browser | [Set up personal drives and MCP OAuth](managed.md) on a source build after v0.2.0 |
| Recover the server | [Back up and restore](#backups) |

Read [how permissions work](guide.md#security) before sharing a drive.

## Add another computer or person

On the computer running your drive, choose one command.

```sh
bonito invite --me    # your other computer
bonito invite         # someone else
```

Bonito asks before it lets your local network reach the server, then prints a `bonito join` command. Install Bonito on the other computer and paste that command there. On macOS or Linux the drive then shows up as a folder. A new teammate appears under the name of their local account. Use `--name` to set another. The link works once.

For computers on different networks, [connect through a Bonito relay](#connect-through-a-bonito-relay) or [run Bonito on a server](#run-it-on-a-server).

## Run it on a server

[Deploy on Render](../packaging/render/README.md) for a hosted HTTPS address and a persistent disk. This option uses a paid service and disk. The guide covers owner sign-in and connecting agents. For a server you already have, use systemd or Docker below.

For a Linux server with systemd, point your domain to the server, open ports 80 and 443, then run this command with your domain.

```sh
sudo "$(command -v bonito)" up --domain drive.example.com
```

This installs a service that starts with the computer and gets a certificate from Let's Encrypt.

To offer browser setup on a **new** deployment of `bonito serve`, supply a random `BONITO_SETUP_CODE` (32–256 characters) through your host’s secret settings before the first start. Set `--domain` or `--url https://drive.example.com` with an HTTPS proxy that preserves the host. The code works only for the first owner session. Setting or changing it later cannot reopen a claimed drive. Ordinary `bonito up` signs in the local computer directly.

### Docker

From the root of this repository, run

```sh
docker compose -f packaging/compose.yaml up -d --build
```

The container answers on `127.0.0.1:7420`. Put a proxy with HTTPS in front of it before you open it to a network.

### S3 storage for large files

To keep large files in S3 or a compatible store, start the server with `bonito serve --bucket "s3://NAME?region=REGION"`. The keys come from `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY`. For a store other than AWS, add `&endpoint=https://HOST`. This option works only before the server has large files on its disk. The database, with the history and small files, stays on the server's disk, and other computers need the server to be on.

For Supabase Storage, make a private bucket and an S3 access key in the project's Storage settings. Use the region shown there.

```sh
export AWS_ACCESS_KEY_ID=... AWS_SECRET_ACCESS_KEY=...
bonito serve --bucket "s3://NAME?region=REGION&endpoint=https://PROJECT.storage.supabase.co/storage/v1/s3"
```

The key can read and change every bucket in the project, so keep it on the server. Bonito needs both variables each time it starts.

An existing server can switch without a restart. In the console, its administrator opens Settings, then Storage, and enters the bucket and its keys. New files go to the bucket at once and the others follow while people work. The server keeps the keys in its data folder, which `bonito admin backup` leaves out. Drives that are in shared storage cannot have such a bucket as well.

### Save space on your computer

With the server on another machine, `bonito mount` shows every file and downloads content as programs read it, sometimes a little ahead. It keeps up to 10 GB on your computer and drops older content to stay under that. `bonito mount --cache 2 Drive` keeps 2 GB. To change the cache size of an existing mount, unmount it first. Changes that are not sent yet stay on your computer until the server has them.

### Backups

For hourly snapshots with verification and retention on Linux, see [scheduled backups](../packaging/backup/README.md).

```sh
bonito admin backup ~/bonito-backup
```

This copies the whole server, with all versions, while it runs. Use a folder on another disk. Repeat it to add what is new. The backup holds the server's private key, so keep it private. On a new computer, restore the backup before starting Bonito.

```sh
bonito admin restore ~/bonito-backup
bonito up
```

### A full disk

Bonito stops taking new content while its disk has less than 1 GB or 5% free, whichever is less. If another program fills the disk completely, the server still starts, and people can read, search, export and delete. It keeps up to 64 MB in its data folder for this. A deleted file keeps its versions, so to make room, delete a drive that nobody needs and remove it with `bonito admin purge`. Saving works again as soon as there is room.

## Give someone a persistent drive

On a Bonito server with persistent storage and a configured HTTPS domain or public HTTPS proxy, a signed-in server administrator can create a new drive and a one-time co-owner invitation in one transaction.

```sh
bonito cloud provision Research
```

LAN sharing and relay connections are ineligible. The operator is responsible for keeping the server online and its storage persistent.

Send the printed `bonito join` command privately. The recipient runs it once within an hour, then can use `bonito ls --drive Research`. The server stores the files and stays available when the recipient closes their laptop. The administrator remains a co-owner with full access. Use this for trusted teams. No public service, separate tenant billing or customer storage quota is included.

Use `--server NAME` to choose a saved server or `--json` for automation. Treat the JSON URL as a secret. An existing drive name is refused. If the response is lost, inspect `bonito drive list` and revoke any outstanding invitation before issuing a replacement.

## Connect through a Bonito relay

### Hosted relay pilot

Use the HTTPS address of a running service. No public Bonito endpoint is bundled. If the operator enabled self-service registration, run this once on the **drive computer** with the actual service URL.

```sh
bonito relay-connect --service https://relay.example.com --signup
```

For an invite-only service, use this command instead and enter your one-time code at the hidden prompt.

```sh
bonito relay-connect --service https://relay.example.com
```

If LAN sharing is on, run `bonito share off` first. Stop an existing server with `bonito down`, then start it with the relay and invite your other computer.

```sh
bonito up --hosted
bonito invite --me
```

Run the printed `bonito join` command on the second computer. Use `bonito invite` for a teammate. The drive computer must stay online. One registration is saved per Bonito home. To replace an expired signup, repeat the `relay-connect` command with `--replace`. The default first-connection window is 24 hours.

### Reconnect after a restart

By default, `--hosted` and `--relay FILE` share for one run. To share each time this drive starts, stop it with `bonito down`, then choose one command.

```sh
bonito up --hosted --remember-relay
bonito up --relay ./relay.json --remember-relay
```

On macOS or Linux, add `--login` to start Bonito when you log in. The same relay flags work with `bonito serve` for a foreground process. Bonito checks the private configuration on each restart. A missing or changed file leaves relay sharing off until you opt in again.

**Stop sharing** with `bonito share off`. This clears the restart preference. `bonito down` just stops the server.

**If the relay goes offline**, you can still use local files, the browser and agents on this computer. Bonito retries the connection. Run `bonito reach` to check before sending an invitation. Existing peers can reconnect at the same address when the relay returns.

[Operator setup and revocation](../packaging/relay/README.md)

### Self-hosted relay

Keep your drive on your computer and invite someone on another network. Both computers need Bonito and a route to a relay you run. The drive computer opens outbound connections, so it needs no inbound firewall rule. It must stay online.

On a reachable server, use a stable DNS name or IP address and run one relay per drive server.

```sh
bonito relay --host relay.example.com
```

Allow incoming TCP on 7421 from clients and 7422 from the drive computer. The relay listens on all interfaces for a non-loopback address. Keep its `bonito-relay` directory across restarts. Use `--data` to choose a separate private directory outside your drive.

Copy **only** `bonito-relay/relay.json` privately to the drive computer, for example with SCP. It contains the relay registration secret. Restrict the file to your account (on Unix, `chmod 600 relay.json`). Never send it to invitees or copy the relay's private key.

On the drive computer, turn off existing LAN sharing with `bonito share off` if enabled, then stop any running server with `bonito down`. Restart it with your relay configuration.

```sh
bonito up --relay ./relay.json
bonito invite --me
```

Run the printed `bonito join` command on your other computer. For a teammate, use `bonito invite`. Keep each invite private. The joining CLI checks the drive's certificate against the invite. The relay forwards encrypted traffic and can see connection metadata.

Use `bonito reach` to see the address and `bonito share off` to disconnect. To reconnect on later starts, [remember this relay](#reconnect-after-a-restart).

## Use it on several computers without a server

This is new. It was tested with a project at supabase.com from one Mac, and not yet with several physical computers. Keep a [backup](#backups) of anything you cannot lose.

`bonito invite --me` needs one computer that is always on. If you have none, your computers can share their drives through a Supabase project of your own. Each computer keeps a full copy of the database and works from that.

Bonito can use a Supabase project or an S3 bucket in two ways. `bonito cloud connect`, described here, keeps everything there for all your computers, and none of them has to stay on. A bucket [linked in Settings](#s3-storage-for-large-files) takes only the large files of one server, and your other computers still need that server on.

1. Make a project at [supabase.com](https://supabase.com). Use one that holds nothing else. You do not have to create any tables or buckets in it.
2. Copy the project URL from the Connect dialog. It looks like `https://abcdefgh.supabase.co`.
3. Copy the secret key from Settings, API Keys. It begins with `sb_secret_`. The publishable key does not work.
4. Run this on the computer that has your files. The prompt hides the key as you type.

```sh
bonito cloud connect https://abcdefgh.supabase.co
```

5. Install Bonito on your next computer, run the same command there and enter the same key. Your drives come down to it, and it is signed in as you.

Say yes when Bonito asks to start when you log in. While it is not running, a computer sends and receives nothing.

While you work, each computer looks for changes every two seconds. The computers do not have to be on at the same time.

If both computers already have files, the second one changes nothing and tells you what you can do. When connecting is interrupted, run the command again.

Without internet you can still read your files, except the content of large ones that this computer has not fetched yet. Opening one of those ends with an error, which can take a minute. Changes you make in the mounted folder wait on the computer and are sent later. Other changes, such as those of an agent through Bonito's tools or in the browser, fail until you are online. If the connection breaks while such a change is on its way, it may still arrive, so check the history before you repeat it. `bonito cloud status` shows when the last change came in and went out, and what is waiting.

### Where the data lives

- The project holds your files, their history and the names and sign-ins of the drives.
- Each computer holds the database with the history and small files, and the large files it has used.
- Of the large files, a computer keeps at most 10 GB, or a tenth of its disk if that is less, and drops the ones used longest ago. A mounted folder keeps up to 1 GB more. `bonito cloud space` shows what is used, and `bonito cloud space --keep 5` sets the limit to 5 GB.
- The computer that had the files first keeps all of its large files. When everything is in the project, `bonito cloud connect` says how much space they take and asks whether to remove them. You can also do that later with `bonito cloud space --keep 5`, and in a script with `bonito cloud connect --free-space`. Only what the project has is removed, and you need the internet to open one of those files again.
- The secret key is saved on each computer in a private file of your account. It is not in backups or in the project.

Anyone with the secret key can read and change everything in the project, past Bonito's own limits and approvals. Use this only between your own computers. A team should [use a server](#run-it-on-a-server). If a key gets out, replace it in the Supabase dashboard and run `bonito cloud connect` on each computer to enter the new one.

A new key does not undo what someone did with the old one. They can have made a sign-in of their own, and it still works after you replace the key. Check your sign-ins with `bonito token list` and use `bonito token revoke ID` to remove any you do not recognize. `bonito member list` shows who is in a drive.

When you revoke a sign-in or remove someone from a drive, your other computers have to hear of it first. A computer that is online but idle can take up to a minute. A computer that is offline goes on showing the files it has to that sign-in until it is online again.

Share links, and opening your drive in a browser from elsewhere, still need a computer that others can reach. Supabase pauses a free project after about a week with little use, and you have to resume it in the dashboard.

If you linked a bucket in Settings before, connecting copies its files into the shared storage and then removes the bucket's keys from this computer. Bonito deletes nothing in the old bucket. After `bonito cloud disconnect` you can link it again.

### Disconnect a computer

```sh
bonito cloud disconnect
```

This first fetches the large files that are missing here, then keeps everything as an ordinary drive on this computer. The project and your other computers stay as they are. If a file cannot be fetched, nothing changes. `--without-missing` lists what you would lose and asks before it goes on.

### Connect to S3, Cloudflare R2 or MinIO

Give the address of a private bucket. Bonito asks for the access key ID and the secret access key.

```sh
bonito cloud connect "s3://NAME?region=REGION&endpoint=https://HOST"
```

Scripts can set `BONITO_CLOUD_KEY`, or pass the key on the input with `--key-stdin`. For S3 they set `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY`.
