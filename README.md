# Bonito Drive

**The open-source alternative to [FlashDrive](https://flashdrive.com/) for AI agents.**

Give your agents a shared folder that survives the end of a session. Claude Code can save a research brief on one machine, Codex can turn it into a report on another, and you can review or undo either agent’s work. Keep code in Git and use the drive for working files, datasets and outputs that change while agents run.

[Start with a persistent drive](#quickstart) · [Try locally](#try-locally) · [Remote access](#connect-through-a-bonito-relay) · [Docker](#run-it-on-a-server) · [Benchmarks](#benchmark-agent-handoffs) · [Python SDK](sdk/python/README.md) · [Apache 2.0](LICENSE)

- **One folder across machines.** Mount it on macOS or Linux. Connect agents over MCP and use the CLI, browser or Python SDK from Windows too.
- **Hand off work between agents.** Give each agent access to the folder it needs. A worker can pick up another worker's output without a Git commit or a manual upload.
- **Recover from mistakes.** Inspect file history, undo one session while keeping independent edits, or [compare drafts](#drafts) before accepting changes.

<p>
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/media/activity-dark.png">
    <img src="docs/media/activity-light.png" width="49%" alt="The Activity page, with the lines Claude changed in Pricing.md and Launch plan.md">
  </picture>
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/media/undo-dark.png">
    <img src="docs/media/undo-light.png" width="49%" alt="The undo dialog, listing the six files that get their earlier content back">
  </picture>
</p>

Bonito is new. The storage format may still change, so keep another copy of anything you care about.

## Quickstart

### Keep working when your laptop is closed

1. [Deploy on Render](packaging/render/README.md) using your own account and a paid disk, or [run Bonito on a server you control](#run-it-on-a-server).
2. On a new Render service, copy `BONITO_SETUP_CODE` from **Environment**. Open the service’s HTTPS address, enter the code and choose **Claim drive**.
3. Choose **Connect an agent**. Give each worker its own access to the folder it needs. Open **Try a first edit** for a prompt that creates `launch-test.md`. End the session and give the handoff prompt to a second agent to turn it into `plan.md`.
4. Open **Activity** to see who changed each file. Before signing out, [sign in a second device](packaging/render/README.md#keep-access).

The server holds the files and must stay online. Bonito is open source and you choose the hosting provider. A [relay](#connect-through-a-bonito-relay) lets other computers reach a drive on your laptop while it’s running.

## Try locally

For Windows, see [Windows (x64)](#windows-x64). The steps below are for macOS and Linux.

On Linux you need FUSE to see the drive as a folder (`sudo apt install fuse3` on Debian and Ubuntu). macOS needs nothing else.

### 1. Install

```sh
curl -fsSL https://github.com/bonito-labs/drive/releases/latest/download/install.sh | sh
```

This puts `bonito` in `~/.local/bin` after checking the download against its published SHA-256 sum. If that folder is not on your `PATH`, the installer prints the line to add.

To build it yourself instead, use [Go](https://go.dev/dl/) 1.26 or newer in a copy of this repository:

```sh
mkdir -p "$HOME/.local/bin"
go build -o "$HOME/.local/bin/bonito" ./cmd/bonito
export PATH="$HOME/.local/bin:$PATH"
```

### 2. Start your drive

```sh
bonito up
```

This starts a server in the background, makes a drive called Drive and shows it as the folder `~/Bonito/Drive`. Only this computer can reach it.

On a terminal, `bonito up` asks once whether to start Bonito when you log in. `bonito up --login` and `bonito up --no-login` change the answer. On a computer that only shows drives of another one, use `bonito mount --login`.

### 3. Hand a file from one agent to another

Use a new folder on a fresh drive. If you already have agents configured, use a separate connection name with `--name` to keep your existing settings.

```sh
bonito mkdir handoff
bonito connect claude --folder handoff
bonito connect codex --folder handoff
```

Restart the agents' MCP processes after setup. Ask Claude Code to save a file.

> Use Bonito's MCP tools to write three ideas for a weekend project to `handoff/ideas.md`.

Once Claude finishes, close its session. Start a fresh Codex session and ask it to continue.

> Read `handoff/ideas.md` using Bonito's MCP tools. Pick one idea and write a three-step plan to `handoff/plan.md`.

Open `~/Bonito/Drive/handoff` or run the following commands to see the result.

```sh
bonito cat handoff/plan.md
bonito history
bonito history --inputs handoff/plan.md
```

History shows who wrote each file. If Codex read the ideas and wrote the plan in one MCP session, the last command also shows whether the ideas have changed since that read. Run `bonito history --stale` to find other files whose recorded inputs have changed.

This handoff uses direct writes. With [automatic drafts](#drafts), accept the first agent's changes before starting the second. Folder limits apply to MCP tools. Programs using your mounted folder have your access.

### 4. Try the same workflow from code

From this repository with Go 1.26+ and Python 3.10+, run the [two-worker example](sdk/python/examples/order_handoff/README.md). It uses a temporary drive and separate worker tokens. No agent subscription or mount is needed.

```sh
python3 sdk/python/examples/order_handoff/smoke.py
```

One worker reviews a print order. Another moves the order and changes the quantity. The first worker can still find the order by ID and see which review needs updating.

### 5. Add another computer or person

```sh
bonito invite --me    # your other computer
bonito invite         # someone else
```

Bonito asks before it lets your local network reach the server, then prints a `bonito join` command. Install Bonito on the other computer as in step 1 and paste that command there. The drive then shows up as a folder on it too. Others see a new person under the name of their account on that computer; `--name` sets another. The link works once.

For computers on different networks, [connect through a Bonito relay](#connect-through-a-bonito-relay) or [run Bonito on a server](#run-it-on-a-server).

### Stop

To remove the two connections from this quickstart, run these optional commands while the drive is running. Reconnect later with the same `bonito connect` commands and folder limits.

```sh
bonito disconnect claude
bonito disconnect codex
```

To stop the server and its mounts, run

```sh
bonito unmount --all
bonito down
```

Your files stay in the server's data folder, which `bonito up` prints. Run `bonito up` to restart the server and mount Drive again.


## Windows (x64)

You can use the browser, command line and connected agents. Windows does not mount a drive as a folder or start Bonito at sign-in.

### Download and verify

Get the ZIP for Windows and `SHA256SUMS` from the [latest release](https://github.com/bonito-labs/drive/releases/latest) and keep them in one folder. Open PowerShell in the download folder. Replace `1.2.3` with the version in the ZIP name, without a leading `v`.

Paste the whole block at once. It checks the ZIP and extracts it only if the program folder is new.

```powershell
& {
    $ErrorActionPreference = 'Stop'
    $version = '1.2.3'
    $zip = "bonito_${version}_windows_amd64.zip"
    $archive = Join-Path $PWD.Path $zip
    $sums = Join-Path $PWD.Path 'SHA256SUMS'
    $hash = (Get-FileHash -LiteralPath $archive -Algorithm SHA256).Hash
    $pattern = '^[0-9a-fA-F]{64} [ *]' + [regex]::Escape($zip) + '$'
    $rows = @(Get-Content -LiteralPath $sums | Where-Object { $_ -cmatch $pattern })
    if ($rows.Count -ne 1 -or $rows[0].Substring(0, 64) -ne $hash) {
        throw 'Could not verify this ZIP.'
    }
    "Verified $zip"
    $bin = Join-Path $env:LOCALAPPDATA 'Programs\Bonito Drive'
    if (Test-Path -LiteralPath $bin) {
        "Found $bin. Follow the upgrade instructions."
        return
    }
    Add-Type -AssemblyName System.IO.Compression.FileSystem
    [IO.Compression.ZipFile]::ExtractToDirectory($archive, $bin)
    "Extracted to $bin"
}
```

If the program folder already exists, follow [Upgrade on Windows](#upgrade-on-windows). Stop if you see an error.

Keep `WINDOWS.txt`, the license and the notices with `bonito.exe`. To build from source instead, use Go 1.26 or newer in a copy of this repository and run `go build -o "$env:LOCALAPPDATA\Programs\Bonito Drive\bonito.exe" ./cmd/bonito`.

### Run on Windows

In each new PowerShell window, set `$exe` again. Run the lines one at a time. Check that the ZIP build reports the version you downloaded and `windows/amd64` before starting it. A source build reports `dev`.

```powershell
$exe = Join-Path $env:LOCALAPPDATA 'Programs\Bonito Drive\bonito.exe'
& $exe version
& $exe up
& $exe open
```

Run `& $exe help` to see the commands and `& $exe down` to stop the server. If you chose a different data folder, pass it to both `up` and `down`, for example `& $exe down --data 'D:\Bonito Data'`.

Try the [Windows PowerShell cookbook](examples/windows-cookbook/README.md) to practice a guarded upload, a draft review or an undo on a disposable local drive.

### Upgrade on Windows

If you set `$env:BONITO_HOME` in PowerShell, set it to the same folder in each new session before running `down` or `up`.

[Verify the new ZIP](#download-and-verify). Quit connected agents and [set `$exe`](#run-on-windows) to the old program. Run `& $exe down`, adding `--data` with the same folder you used for `up` if you chose one. Once the server stops, back up your data.

Rename the old program folder and run the download block again. This keeps the same path to `bonito.exe` for connected agents. [Check the version and restart](#run-on-windows) with the same data folder.

### Remove Bonito on Windows

Disconnect each agent first, for example `& $exe disconnect claude`. Quit the agents and run `& $exe down` with the same `BONITO_HOME` and `--data` settings you used for `up`. Once the server stops, remove only the files you extracted or built. Keep your configuration and data. The default home folder is `$env:APPDATA\bonito`, with server data in its `server` folder.

## Everyday use

| To do this | Run |
|---|---|
| See who changed what | `bonito history`, or `bonito history plan.md` |
| See what a commit changed | `bonito diff --commit 12` |
| Go back to an older version of a file | `bonito restore --rev 12 plan.md`, with the number from `bonito history plan.md` |
| Bring back a deleted file | `bonito trash`, then `bonito restore plan.md`. A file deleted in the folder is listed after a few seconds |
| See a folder as it was after a commit | `bonito ls --as-of 12 docs` |
| Put a folder back to an earlier time | `bonito restore --at "2026-12-24 15:04" docs`; `--exact` also deletes what was added since |
| Undo one commit | `bonito undo 12`. `bonito history plan.md` lists the numbers, and `bonito diff --commit 12` shows all that the commit changed |
| Undo an agent session | `bonito undo --session ID`, with the ID from `bonito history`. It covers every save recorded as that session, including saves by other programs using the same folder |
| Search the text of files | `bonito grep "launch date"` |
| Copy in a large folder | `bonito import ~/work Drive:work` |
| Copy everything out | `bonito export ~/copy Drive`; `--git DIR` makes a git repository with the whole history |

With more than one drive, write the drive in front of a path, as in `bonito ls team:docs`, or add `--drive team`. `bonito help` lists all commands and `bonito COMMAND --help` explains one. Undo and in-place restores with `--at` show what will happen and ask first. Restoring a deleted file or using `--rev` happens at once. All of these are commits too, so you can undo them.

### Share a file with someone outside the drive

Open **Share** in the browser. **This version only** shares the save you were looking at, even if an agent saves again while the dialog is open. To share an earlier save without restoring it, open it in **History** and choose **Share this version**. Choose **Include future edits** on the current file if the recipient should see later saves too.

Anyone with the link can read the file until the link ends. Trashing the file pauses the link. Putting it back can make the link work again, so use **Stop link** to end it permanently.

From a terminal, `bonito link plan.md --rev 12 --for 1h` shares version 12 for an hour. Without `--rev`, the command includes future edits. Use `bonito link list` to find the link and `bonito link revoke ID` to stop it.

### Append to a log from several mounts

For a log of independent events, name the file on **each writer's mount**. Give every record a unique ID and end it with a newline. For example, two connected agents can write through separate folders.

```sh
bonito mount --as claude --append-log events.jsonl Drive ~/Bonito/claude
bonito mount --as codex  --append-log events.jsonl Drive ~/Bonito/codex
echo '{"id":"claude-1","event":"built"}' >> ~/Bonito/claude/events.jsonl
echo '{"id":"codex-1","event":"tested"}' >> ~/Bonito/codex/events.jsonl
```

Repeat `--append-log` for each exact path relative to the folder. To change the list, unmount first. Pass the options again when mounting by hand.

Bonito keeps the order of each writer's lines. An identical line already saved can count as the same event. Use this only for independent UTF-8 records that fit on one line, where order between writers does not matter. If a writer changes earlier text, leaves an unfinished line or adds more than 4 MiB since the shared version, the usual conflict rules apply.

### Remove Bonito

On Windows, follow [Remove Bonito on Windows](#remove-bonito-on-windows).

Close files and stop agents from writing. Check `bonito status` for unsent changes, even on drives you unmounted earlier. Follow its instructions to send them. Remount any folders that may hold local files using the same account and options. **Copy all local-only files you want to keep out of those folders.** “Only on this computer” lists just a few names. An export only includes files on the server.

1. Run `bonito unmount --all`. If it fails or says “Not sent yet” or “Not saved”, keep Bonito and its data. Follow the message, check `bonito status` and try again.
2. While the server is running, [back it up](#backups) or export files from a signed-in computer (for example, `bonito export ~/copy Drive`). Disconnect each agent you connected, for example `bonito disconnect claude`.
3. On a computer that only mounts drives, run `bonito mount --no-login` to turn off start at login. For a personal server on this computer, run `bonito down --no-login` instead. Include `--data DIR` if you started it with that option.

For a Linux service set up with `--domain`, use `sudo bonito down` on the server instead of step 3. This stops the service and disables it at boot. Its files, history and private key stay in `/var/lib/bonito`. Keep that folder unless you intend to erase the server. Remove the generated `/etc/systemd/system/bonito.service` and, if setup copied the program there, `/usr/local/bin/bonito`.

After these steps succeed, remove the program (`~/.local/bin/bonito` in the quickstart). **Deleting Bonito's settings folder also erases the default local server and its history.** Check your backup first. The folder defaults to `~/Library/Application Support/bonito` on macOS and `~/.config/bonito` on Linux. Check `BONITO_HOME` and, on Linux, `XDG_CONFIG_HOME` if you changed the defaults.

### Undo an agent's edits

Use a fresh drive or pick an unused folder name in place of `launch-demo`. For Codex, replace `claude` with `codex`.

```sh
bonito mkdir launch-demo
printf 'Price: $20\n' | bonito put - launch-demo/pricing.md
printf 'Price: $20\n\nLaunch: Monday\n' | bonito put - launch-demo/plan.md
bonito connect claude --folder launch-demo
```

Bonito asks before changing the agent's settings. Reconnecting keeps an existing agent's read-only and automatic draft settings. This undo exercise needs direct edits. If you already use automatic drafts, skip to [Compare two agents' proposals](#compare-two-agents-proposals). If the agent is read-only, use a different agent with write access.

Restart the agent's MCP process and give it this task in a fresh session.

> Use only Bonito's MCP tools. In `launch-demo/pricing.md` and `launch-demo/plan.md`, change the price from `$20` to `$30`. Leave everything else as it is.

`--folder` and `--read-only` limit access through Bonito's tools. An agent working directly in `~/Bonito/Drive` has your access. Bonito cannot undo writers separately if they share a session, as programs using the same mount do.

**Keep a later edit while undoing the price change**

Once the agent finishes, change the launch day yourself and open the console.

```sh
bonito edit launch-demo/plan.md --old Monday --new Friday
bonito open
```

In **Activity**, select the saved price change in the timeline and choose **Undo**. The live agent row shows its current work instead. If the preview lists only one file, choose **Review session**. Confirm only when the preview shows both sample files and nothing else.

Open `launch-demo/plan.md`. The price is back to **$20** and the launch is still **Friday**. To review changes before anyone sees them on the shared drive, give the agent a [draft](#drafts) next time.

### Drafts

A draft is a copy of the drive where an agent can work while the originals stay unchanged.

#### Compare two agents' proposals

With the sample folder from [Undo an agent's edits](#undo-an-agents-edits) and the drive running, connect each agent in draft mode. If you stopped the drive, run `bonito up` first.

```sh
bonito connect claude --folder launch-demo --auto-draft
bonito connect codex --folder launch-demo --auto-draft
```

You can also set this up in the console. In **Connect an agent**, choose a folder and **Can edit**, then continue. Choose **Use the bonito command** and check **Start each MCP process in a new draft** before copying the command.

Restart each agent's MCP process and give both agents the same task.

> Use only Bonito's MCP tools. Rewrite `launch-demo/plan.md` as a short launch announcement. Keep the price and launch day. Check the draft with `review_draft`, then call `ask_review` with its seq and round.

1. Run `bonito open` and open **Review inbox**. Drafts appear as soon as they have changes. Requested reviews appear first for editors.
2. Open a draft and choose **Compare drafts**. Select the other draft and a file. Each column shows changes against that draft's own starting version. Use **Refresh** to check for new edits.
3. Choose **Review** on either side. Open **Share review** and copy the link to the live draft for teammates who already have access. They need to be able to reach the server. The link carries no credentials or file selections.
4. Choose which files to accept. The other draft stays available until you discard it.

**One draft per MCP process.** The first tool call, even a read, starts a draft. If your client reuses the process across chats, restart it for each new task. To turn this off, run `bonito connect claude --auto-draft=false` (or substitute `codex`) and restart the process. For a standalone process, use `bonito mcp --auto-draft`.

On normal exit Bonito asks the server to discard an untouched automatic draft. Edited or reopened drafts stay open. After an abrupt shutdown, or with an older server, empty drafts can still count toward the limit. Check `bonito draft list` and use `bonito draft drop NAME` for drafts you no longer need.

This setting routes the local Bonito MCP tools. Direct HTTP connections, the token's original permissions and mounted folders are unchanged. To restrict an agent to a particular draft, use a draft-only token as shown below.

#### Create a draft by hand

```sh
bonito draft new cleanup
bonito mount Drive/cleanup       # work in it as a folder, or use --drive Drive/cleanup
bonito draft show cleanup        # see what is different
bonito draft accept cleanup      # put that into the drive as one commit
bonito unmount Drive/cleanup
```

`bonito token create --label NAME --drive Drive/cleanup` makes a token for an agent that can work in the draft and nowhere else.

### When two people edit the same file

Every save says which version it started from. If the file has changed since then, Bonito merges the two edits when they do not touch the same place. It knows Markdown, plain text, CSV, JSON, YAML, TOML, XML and most source code. If the edits overlap, or the format is one it cannot merge, your version is saved beside the other as `plan (conflict NAME 2026-12-25).md`, where NAME is the computer or agent that saved it.

If you read a file and edit it later, keep its ID. A teammate could move the file and put a different one at the same path. Pass the ID to `bonito edit --file-id` or use `file_id` in a batch. Bonito checks the ID before it saves.

For example, suppose the second line of `order.txt` says `quantity: 1400`. A search for `1400` also matches `14000`. Include both line breaks to replace the whole line.

```sh
bonito cat --json order.txt > order.json
python3 -c '
import json
order = json.load(open("order.json"))
print(json.dumps([{
    "path": order["path"], "file_id": order["id"],
    "old": "\nquantity: 1400\n", "new": "\nquantity: 400\n"
}]))
' | bonito edit --json-edits -
```

For a local edit, save the `id` and `rev` from `bonito get --json` and upload the edited copy with `bonito put --file-id "$id" --base "$rev"`. If the file moves, both commands stop with exit code 4. When Bonito can find the original, it shows the new path. Read it there and check the ID again before retrying.

### Move or delete the file you read

Save the file's ID when you read it. If someone moves its folder and reuses the old path, keep that original ID on every retry. Both `mv --file-id` and `rm --file-id` act on the file's **current version**. Edits made before the command starts can move or be deleted too.

Try this in an **empty scratch drive** as its owner, with `jq` installed. The first delete should fail.

```sh
(
  set -eu
  echo original | bonito put - inbox/plan.md
  id=$(bonito cat --json inbox/plan.md | jq -er .id)
  readonly id

  bonito mv inbox reviewed
  echo replacement | bonito put - inbox/plan.md
  code=0
  bonito rm --file-id "$id" inbox/plan.md || code=$?
  test "$code" = 4

  test "$(bonito cat --json reviewed/plan.md | jq -er .id)" = "$id"
  bonito mv --file-id "$id" reviewed/plan.md archive/
  bonito rm --file-id "$id" archive/plan.md
  bonito cat inbox/plan.md
)
```

The first `rm` exits 4 and points to `reviewed/plan.md`. Neither file changes. After the ID check, `mv` prints `reviewed/plan.md -> archive/plan.md` and the second `rm` reports `Deleted archive/plan.md.` Both exit 0. The last line is `replacement`.

A guarded move also exits 4 if another file occupies the destination or the destination folder moves after Bonito checks it. Bonito can still create missing folders.

Use `--file-id` with one regular file. A folder as the source with its own ID, multiple sources or `rm -r` with this flag give usage error 2. Ordinary folder moves and recursive deletes still work without it.

### Resume an MCP edit after a restart

Save the File ID and rev from `read`. If a teammate renames a file, another file at its old path can have the same rev. To follow the original, pass `file_id` instead of `path`.

Suppose `read` with `{"path":"live/order.txt"}` returned File ID `ID` and rev `7` before the rename. After restarting, you can resume the edit.

1. Call `read` with `{"file_id":"ID","rev":7}` to recover the exact version you saw.
2. Call `read` with `{"file_id":"ID"}` to check the current path, revision and contents. If the file is unavailable, stop.
3. Suppose the order is now `old/print-order.txt` at rev 10 and the quantity changed to 75. To add foil and keep that quantity, call `write` with `{"path":"old/print-order.txt","file_id":"ID","rev":10,"content":"finish: foil\n\nquantity: 75\n"}`.

### When several agents add rows

Create the file once, then have each writer send only its new lines. For example, start a CSV with a header and add one result from a worker.

```sh
echo 'worker,status' | bonito put - results.csv
echo 'worker-1,done' | bonito append results.csv
```

In MCP, call `write` with `{"path":"results.csv","content":"worker-2,done","append":true}`. Each batch stays together in commit order. Two calls with identical text add two rows.

To keep writing to the file you read, save its `id` from `bonito cat --json results.csv` and use `echo 'worker-3,done' | bonito append results.csv --file-id "$id"`. In MCP, add `"file_id":"ID"` from `read` to the example above, without `rev`. Other writers can still add rows. If someone moves the file or reuses its name, the append stops.

If you lose the reply, **do not resend**. Your rows may still arrive. On the same drive, set `id` and `prev` to the file ID and `prev_rev` from the error message. The ID follows the file through moves and name reuse.

```sh
bonito history --file-id "$id" --json -n 100
```

Increase `-n` for older changes. Look for a `put` with the same `entry.id`, `prev_rev` and `entry.actor.user`. Compare `entry.actor.session` and `message` if available. Set `rev` to the candidate’s `entry.rev` and run `bonito diff --file-id "$id" "$prev" "$rev"`.

In a fresh local directory, save your exact rows as `batch`, including the final newline. If you have whole-drive access and know your user ID and session, set `writer` and `session`. This command looks for revisions after `prev` where the only change was adding those rows under that user and session.

```sh
bonito check-append --file-id "$id" --after "$prev" --user "$writer" --session "$session" < batch
```

**Leave the append unconfirmed.** Exit 0 means you have a report. An incomplete search may miss matches. Even one match could be a different request, and a later edit could have removed the rows.

Above 4 MiB, the diff omits the text. To see the tail, set `size` to the old byte count and run `bonito cat --file-id "$id" --rev "$rev" --bytes "$size-"`. For a full comparison, check both downloads’ IDs and revisions before running `cmp`.

```sh
bonito get --file-id "$id" --json --rev "$prev" before
bonito get --file-id "$id" --json --rev "$rev" after
cat before batch | cmp - after
```

In MCP, use `history` with `{"session":"me"}` and no path. Find the matching change, then call `read` with the original `file_id`, that change’s `rev` and the previous file size as `offset`. Follow any continuation offsets to check all the added rows. If the writer or the exact change is unclear, report the append as unconfirmed.

Use this for independent records. Bonito does not check for duplicate IDs or calculate totals. The file must be empty or end with a newline. Each call accepts up to 64 KiB of UTF-8 text including the final newline, which Bonito adds if missing. The file can grow to 32 MiB. By default, writes through a mounted folder use the normal merge rules.

### What stays on your computer

`.git` and other version control folders, `node_modules`, Python environments, `target` and `.env` files are never sent to the server, also when they are inside the mounted folder. Keep source code in git.

### Large deletes

When an agent, or someone working in the mounted folder, deletes more than 20 files at once, the delete waits until someone allows it from a signed-in device. The same goes for a large part of a small drive. `bonito status` lists what is waiting and prints the `bonito approve` command to run. You can also decide in the browser. This catches mistakes. An agent on your computer could still approve it as you, see [Security](#security).

New files are an exception, because programs make and remove many files of their own. An agent with its own access can delete any number of files that it made in the last hour, as long as nobody else changed them, or moved or brought back a folder they are in. The same goes for your computer and its mounted folder, but for at most 200 files in an hour. After that, new files count like all others.

## Use it on several computers without a server

This is new. It was tested with a project at supabase.com from one Mac, and not yet with several physical computers. Keep a [backup](#backups) of anything you cannot lose.

`bonito invite --me` needs one computer that is always on. If you have none, your computers can share their drives through a Supabase project of your own. Each computer keeps a full copy of the database and works from that.

Bonito can use a Supabase project or an S3 bucket in two ways. `bonito cloud connect`, described here, keeps everything there for all your computers, and none of them has to stay on. A bucket [linked in Settings](#run-it-on-a-server) takes only the large files of one server, and your other computers still need that server on.

1. Make a project at [supabase.com](https://supabase.com). Use one that holds nothing else. You do not have to create any tables or buckets in it.
2. Copy the project URL from the Connect dialog. It looks like `https://abcdefgh.supabase.co`.
3. Copy the secret key from Settings, API Keys. It begins with `sb_secret_`. The publishable key does not work.
4. Start with the computer that has your files. Run this there. It asks for the key and does not show it:

```sh
bonito cloud connect https://abcdefgh.supabase.co
```

5. Install Bonito on your next computer, run the same command there and enter the same key. Your drives come down to it, and it is signed in as you.

Say yes when Bonito asks to start when you log in. While it is not running, a computer sends and receives nothing.

While you work, each computer looks for changes every two seconds. The computers do not have to be on at the same time.

If both computers already have files, the second one changes nothing and tells you what you can do. When connecting is interrupted, run the command again.

Without internet you can still read your files, except the content of large ones that this computer has not fetched yet. Opening one of those ends with an error, which can take a minute. Changes you make in the mounted folder wait on the computer and are sent later. Other changes, such as those of an agent through Bonito's tools or in the browser, fail until you are online. If the connection breaks while such a change is on its way, it may still arrive, so check the history before you repeat it. `bonito cloud status` shows when the last change came in and went out, and what is waiting.

What is stored where:

- The project holds everything: your files, their history, and the names and sign-ins of the drives.
- Each computer holds the database with the history and small files, and the large files it has used.
- Of the large files, a computer keeps at most 10 GB, or a tenth of its disk if that is less, and drops the ones used longest ago. A mounted folder keeps up to 1 GB more. `bonito cloud space` shows what is used, and `bonito cloud space --keep 5` sets the limit to 5 GB.
- The computer that had the files first keeps all of its large files. When everything is in the project, `bonito cloud connect` says how much space they take and asks whether to remove them. You can also do that later with `bonito cloud space --keep 5`, and in a script with `bonito cloud connect --free-space`. Only what the project has is removed, and you need the internet to open one of those files again.
- The secret key is saved on each computer in a private file of your account. It is not in backups or in the project.

Anyone with the secret key can read and change everything in the project, past Bonito's own limits and approvals. Use this only between your own computers. A team should [use a server](#run-it-on-a-server). If a key gets out, replace it in the Supabase dashboard and run `bonito cloud connect` on each computer to enter the new one.

A new key does not undo what someone did with the old one. They can have made a sign-in of their own, and it still works after you replace the key. Also remove sign-ins you do not know: `bonito token list` shows yours and `bonito token revoke ID` ends one. `bonito member list` shows who is in a drive.

When you revoke a sign-in or remove someone from a drive, your other computers have to hear of it first. A computer that is online but idle can take up to a minute. A computer that is offline goes on showing the files it has to that sign-in until it is online again.

Share links, and opening your drive in a browser from elsewhere, still need a computer that others can reach. Supabase pauses a free project after about a week with little use, and you have to resume it in the dashboard.

If you linked a bucket in Settings before, connecting copies its files into the shared storage and then removes the bucket's keys from this computer. Bonito deletes nothing in the old bucket. After `bonito cloud disconnect` you can link it again.

To stop using the project on a computer:

```sh
bonito cloud disconnect
```

This first fetches the large files that are missing here, then keeps everything as an ordinary drive on this computer. The project and your other computers stay as they are. If a file cannot be fetched, nothing changes. `--without-missing` lists what you would lose and asks before it goes on.

For S3, Cloudflare R2 or MinIO, give the address of a private bucket. Bonito asks for the access key ID and the secret access key:

```sh
bonito cloud connect "s3://NAME?region=REGION&endpoint=https://HOST"
```

Scripts can set `BONITO_CLOUD_KEY`, or pass the key on the input with `--key-stdin`. For S3 they set `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY`.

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

If LAN sharing is on, run `bonito share off` first. Stop an existing server with `bonito down`, then run:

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

[Operator setup and revocation](packaging/relay/README.md)

### Self-hosted relay

Keep your drive on your computer and invite someone on another network. Both computers need Bonito and a route to a relay you run. The drive computer opens outbound connections, so it needs no inbound firewall rule. It must stay online.

On a reachable server, use a stable DNS name or IP address and run one relay per drive server:

```sh
bonito relay --host relay.example.com
```

Allow incoming TCP on 7421 from clients and 7422 from the drive computer. The relay listens on all interfaces for a non-loopback address. Keep its `bonito-relay` directory across restarts. Use `--data` to choose a separate private directory outside your drive.

Copy **only** `bonito-relay/relay.json` privately to the drive computer, for example with SCP. It contains the relay registration secret. Restrict the file to your account (on Unix, `chmod 600 relay.json`). Never send it to invitees or copy the relay's private key.

On the drive computer, turn off existing LAN sharing with `bonito share off` if enabled, then stop any running server with `bonito down`. Start it again:

```sh
bonito up --relay ./relay.json
bonito invite --me
```

Run the printed `bonito join` command on your other computer. For a teammate, use `bonito invite`. Keep each invite private. The joining CLI checks the drive's certificate against the invite. The relay forwards encrypted traffic and can see connection metadata.

Use `bonito reach` to see the address and `bonito share off` to disconnect. To reconnect on later starts, [remember this relay](#reconnect-after-a-restart).

## Give someone a persistent drive

On a Bonito server with persistent storage and a configured HTTPS domain or public HTTPS proxy, a signed-in server administrator can create a new drive and a one-time co-owner invitation in one transaction.

```sh
bonito cloud provision Research
```

LAN sharing and relay connections are ineligible. The operator is responsible for keeping the server online and its storage persistent.

Send the printed `bonito join` command privately. The recipient runs it once within an hour, then can use `bonito ls --drive Research`. The server stores the files and stays available when the recipient closes their laptop. The administrator remains a co-owner with full access. Use this for trusted teams. No public service, separate tenant billing or customer storage quota is included.

Use `--server NAME` to choose a saved server or `--json` for automation. Treat the JSON URL as a secret. An existing drive name is refused. If the response is lost, inspect `bonito drive list` and revoke any outstanding invitation before issuing a replacement.

## Run it on a server

[Deploy on Render](packaging/render/README.md) for a hosted HTTPS address and a persistent disk. This option uses a paid service and disk. The guide covers owner sign-in and connecting agents. For a server you already have, use systemd or Docker below.

On a Linux server with systemd and a domain that points to it, with ports 80 and 443 open:

```sh
sudo "$(command -v bonito)" up --domain drive.example.com
```

This installs a service that starts with the computer and gets a certificate from Let's Encrypt.

To offer browser setup on a **new** deployment of `bonito serve`, supply a random `BONITO_SETUP_CODE` (32–256 characters) through your host’s secret settings before the first start. Set `--domain` or `--url https://drive.example.com` with an HTTPS proxy that preserves the host. The code works only for the first owner session. Setting or changing it later cannot reopen a claimed drive. Ordinary `bonito up` signs in the local computer directly.

With Docker, from a copy of this repository:

```sh
docker compose -f packaging/compose.yaml up -d --build
```

The container answers on `127.0.0.1:7420`. Put a proxy with HTTPS in front of it before you open it to a network.

To keep large files in S3 or a compatible store, start the server with `bonito serve --bucket "s3://NAME?region=REGION"`. The keys come from `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY`. For a store other than AWS, add `&endpoint=https://HOST`. This option works only before the server has large files on its disk. The database, with the history and small files, stays on the server's disk, and other computers need the server to be on.

For Supabase Storage, make a private bucket and an S3 access key in the project's Storage settings. Use the region shown there:

```sh
export AWS_ACCESS_KEY_ID=... AWS_SECRET_ACCESS_KEY=...
bonito serve --bucket "s3://NAME?region=REGION&endpoint=https://PROJECT.storage.supabase.co/storage/v1/s3"
```

The key can read and change every bucket in the project, so keep it on the server. Bonito needs both variables each time it starts.

A server that has files already can switch without a restart. In the console, its administrator opens Settings, then Storage, and enters the bucket and its keys. New files go to the bucket at once and the others follow while people work. The server keeps the keys in its data folder, which `bonito admin backup` leaves out. Drives that are in shared storage cannot have such a bucket as well.

### Save space on your computer

With the server on another machine, `bonito mount` shows every file and downloads content as programs read it, sometimes a little ahead. It keeps up to 10 GB on your computer and drops older content to stay under that. `bonito mount --cache 2 Drive` keeps 2 GB. To change the cache size of an existing mount, unmount it first. Changes that are not sent yet stay on your computer until the server has them.

### Backups

For hourly snapshots with verification and retention on Linux, see [scheduled backups](packaging/backup/README.md).

```sh
bonito admin backup ~/bonito-backup
```

This copies the whole server, with all versions, while it runs. Use a folder on another disk. Repeat it to add what is new. The backup holds the server's private key, so keep it private. To start again from it on a new computer:

```sh
bonito admin restore ~/bonito-backup
bonito up
```

### A full disk

Bonito stops taking new content while its disk has less than 1 GB or 5% free, whichever is less. If another program fills the disk completely, the server still starts, and people can read, search, export and delete. It keeps up to 64 MB in its data folder for this. A deleted file keeps its versions, so to make room, delete a drive that nobody needs and remove it with `bonito admin purge`. Saving works again as soon as there is room.

## Security

- The server is reachable only from its own computer until you turn on sharing, set a domain or put a proxy in front.
- Tokens can be limited to one drive or folder, to reading, and to a time. `bonito token revoke` stops one at once. With [cloud storage](#use-it-on-several-computers-without-a-server), your other computers stop it when they next hear from the project.
- Files on the server are not encrypted by Bonito. Anyone who can read its data folder can read your files, so use disk encryption. The same goes for the files a computer with a mounted folder has kept.
- An agent that runs under your account on your computer can act as you. It can change everything in the mounted folder and read your saved sign-in. Limits, rules and approvals stop its mistakes there. To enforce them, run it in a sandbox, as another user or on another computer. `bonito mount --as claude` makes a second folder that has only the access of the connected agent.
- What an agent reads goes to the company that runs its model. Someone who leaves a drive keeps what they copied.
- A drive can hold files that agents, editors or your shell follow or run by themselves, such as `CLAUDE.md`, `.vscode/tasks.json` or `.envrc`. `bonito mount` says so when others or agents wrote such files, and `bonito find --steering` lists them. `bonito status` and the console name those that somebody else changed since you last looked. The list covers the common ones, not every tool, and says nothing about other scripts and programs.
- When more than one person can open a drive or is invited to it, all agents need a person's approval to change those files. In a drive that only you can open, only sandboxes do. `bonito rules` says which of the two holds and how to change it.
- Whoever runs the server can read and change everything on it.
- Text in shared files can try to give instructions to an agent. Bonito tells agents to treat it as data, but it cannot make a model obey. Give an agent only the folder it needs.

## Compared with other tools

[FlashDrive](https://flashdrive.com/) offers a managed shared filesystem for agents and cloud sandboxes. Choose Bonito if you want to run the server yourself, choose where files live and inspect the source. You manage uptime, network access and backups. The default local setup only serves your computer.

Keep source code and pull requests in GitHub. Use Bonito for the files agents need between runs, such as datasets, intermediate results and generated reports.

From their public documentation, read on 2026-12-25. We did not test the other tools. "Not documented" means we did not find it.

| | Bonito Drive | [Syncthing](https://docs.syncthing.net/users/syncing.html) | [Dropbox](https://help.dropbox.com/delete-restore/version-history-overview) | [BearDrive](https://github.com/runbear-io/beardrive) |
|---|---|---|---|---|
| Runs on your hardware | yes, Apache-2.0 | yes, MPL-2.0, needs no server | no | yes, AGPL-3.0, or their cloud |
| Two edits to one file | merged when safe, otherwise both kept | [both kept](https://docs.syncthing.net/users/syncing.html), one renamed | [both kept](https://help.dropbox.com/organize/conflicted-copy), one renamed | last one wins, the other kept beside it |
| Older versions | all | [optional](https://docs.syncthing.net/users/versioning.html), for changes from other devices | 30 to 365 days, by plan | all |
| Undo what an agent did | one session, keeping later edits | not documented | [rewind](https://help.dropbox.com/delete-restore/rewind) of a whole folder | one run |
| Several files in one commit | yes | not documented | not documented | not documented |
| Agents | MCP, tokens for one folder | not documented | [MCP server](https://help.dropbox.com/integrations/connect-dropbox-mcp-server), in beta | MCP, access per project |

Something else may suit you better:

- Syncthing, to keep your own computers in step without a server.
- Dropbox, Google Drive or Nextcloud, if you need phone apps, editing a document together live, or years of proven use.
- git, for source code.

Bonito has no phone interface, no Windows mount, no single sign-on and no end-to-end encryption.

If the process behind a mounted folder crashes on a Mac, a program can be told that its last save worked when it did not, so after `bonito mount` brings the folder back, check what you saved last.

## Benchmark agent handoffs

From a checkout with Go 1.26 or newer, start a temporary server and measure concurrent writes and verified reads.

```sh
go run ./bench/agents -agents 16 -rounds 10 -bytes 1024
```

The [remote benchmark](bench/agents/README.md) can also run against an existing server from multiple machines. Each client writes its own file, then reads a peer's file and checks the revision and contents. The [benchmark guide](bench/agents/README.md) explains the JSON output and workload limits. The [Agent benchmarks workflow](.github/workflows/agent-benchmarks.yml) runs 2 through 1,000 clients on one runner and saves the raw reports. These measurements cover local HTTP traffic. They do not establish capacity across remote machines.

## Develop

Run a [local product check](docs/iteration.md) with Go, Node.js and Python 3.10+. It uses temporary drives and tests the first owner session, handoffs between workers, relay outages and restore. Add `--browser` for the real Chromium and WebKit flow.

```sh
python3 scripts/drivecheck.py --rounds 2
```

For the rest of the test suite, use

```sh
sh scripts/check.sh     # formatting, vet, builds for every platform and the short tests
scripts/gate.sh         # the claims Bonito has to prove, one by one
go run ./bench -target serve -quick   # speed on your machine
```

`test/chaos` kills servers and mounts, cuts the network and then looks for every line that was saved.

## License

[Apache-2.0](LICENSE)
