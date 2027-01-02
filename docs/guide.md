# Using Bonito Drive

Start with the [local quick start](../README.md#try-locally) or the [Windows guide](windows.md). [Bonito Drive v0.2.0](releases/v0.2.0.md) includes automatic drafts, input checks and persistent drive provisioning.

- [Meet Bonito Drive](#meet-bonito-drive) or [find a file, see history or restore a version](#everyday-use)
- [Share a file](#share-a-file-with-someone-outside-the-drive) or [connect another computer](hosting.md#add-another-computer-or-person)
- [Undo an agent’s edits](#undo-an-agents-edits) or [compare drafts](#drafts)
- [Resolve concurrent edits](#when-two-people-edit-the-same-file) or [append rows](#when-several-agents-add-rows)
- [Understand permissions](#security) and [limits](#compared-with-other-tools)
- [Back up a drive](hosting.md#backups) or [remove Bonito](#remove-bonito)

## Start and stop a local drive

On macOS and Linux, `bonito up` starts a local server, creates your first drive and mounts it at `~/Bonito/Drive`. Run `bonito open` to see it in the browser. The default setup is reachable only on this computer.

On a terminal, `bonito up` asks once whether to start Bonito when you log in. `bonito up --login` and `bonito up --no-login` change the answer. On a computer that only shows drives of another one, use `bonito mount --login`.

Run `bonito unmount --all` and then `bonito down` to stop. Files remain in the server's data folder, which `bonito up` prints.

## Meet Bonito Drive

In this [source build](../README.md#build-from-source), a short welcome shows how two agents can work on the same file across chats. It appears when you sign in as the owner of your first empty drive, before you connect an agent. Choose **Next** to see the example or **Skip to Files** to get straight to work. The welcome creates no sample files.

Choose **Claude Code**, **Codex**, **Cursor** or **More agents** to open the permission screen. Check the drive, folder and permission before choosing **Continue**. Use the setup command or settings in the indicated app. Keep the secret out of your chat. You can also choose **Open Files** and connect later from **Agents and devices**.

To replay the welcome, open the top level of a drive you own and choose **View options → Welcome to Bonito Drive…**. The v0.2.0 download opens directly in Files.

## Everyday use

| To do this | Run |
|---|---|
| See who changed what | `bonito history`, or `bonito history plan.md` |
| See what a commit changed | `bonito diff --commit 12` |
| Go back to an older version of a file | `bonito restore --rev 12 plan.md`, with the number from `bonito history plan.md` |
| Bring back a deleted file | `bonito trash`, then `bonito restore plan.md`. A file deleted in the folder is listed after a few seconds |
| See a folder as it was after a commit | `bonito ls --as-of 12 docs` |
| Put a folder back to an earlier time | `bonito restore --at "2026-12-24 15:04" docs`. Adding `--exact` also deletes what was added since |
| Undo one commit | `bonito undo 12`. `bonito history plan.md` lists the numbers, and `bonito diff --commit 12` shows all that the commit changed |
| Undo an agent session | `bonito undo --session ID`, with the ID from `bonito history`. It covers every save recorded as that session, including saves by other programs using the same folder |
| Search the text of files | `bonito grep "launch date"` |
| Copy in a large folder | `bonito import ~/work Drive:work` |
| Copy everything out | `bonito export ~/copy Drive`. Add `--git DIR` to create a Git repository with the whole history |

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

On Windows, follow [Remove Bonito on Windows](windows.md#remove-bonito-on-windows).

Close files and stop agents from writing. Check `bonito status` for unsent changes, even on drives you unmounted earlier. Follow its instructions to send them. Remount any folders that may hold local files using the same account and options. **Copy all local-only files you want to keep out of those folders.** “Only on this computer” lists just a few names. An export only includes files on the server.

1. Run `bonito unmount --all`. If it fails or says “Not sent yet” or “Not saved”, keep Bonito and its data. Follow the message, check `bonito status` and try again.
2. While the server is running, [back it up](hosting.md#backups) or export files from a signed-in computer (for example, `bonito export ~/copy Drive`). Disconnect each agent you connected, for example `bonito disconnect claude`.
3. On a computer that only mounts drives, run `bonito mount --no-login` to turn off start at login. For a personal server on this computer, run `bonito down --no-login` instead. Include `--data DIR` if you started it with that option.

For a Linux service set up with `--domain`, use `sudo bonito down` on the server instead of step 3. This stops the service and disables it at boot. Its files, history and private key stay in `/var/lib/bonito`. Keep that folder unless you intend to erase the server. Remove the generated `/etc/systemd/system/bonito.service` and, if setup copied the program there, `/usr/local/bin/bonito`.

After these steps succeed, remove the program (`~/.local/bin/bonito` in the quickstart). **Deleting Bonito's settings folder also erases the default local server and its history.** Check your backup first. The folder defaults to `~/Library/Application Support/bonito` on macOS and `~/.config/bonito` on Linux. Check `BONITO_HOME` and, on Linux, `XDG_CONFIG_HOME` if you changed the defaults.

### Undo an agent's edits

Bonito previews the files that an undo will change. This example shows a six-file session. The exercise below uses two files.

<p>
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="media/undo-dark.png">
    <img src="media/undo-light.png" width="100%" alt="The undo dialog, listing the six files that get their earlier content back">
  </picture>
</p>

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

## Security

- The server is reachable only from its own computer until you turn on sharing, set a domain or put a proxy in front.
- Tokens can be limited to one drive or folder, to reading, and to a time. `bonito token revoke` stops one at once. With [cloud storage](hosting.md#use-it-on-several-computers-without-a-server), your other computers stop it when they next hear from the project.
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

Other options depend on how you work.

- Syncthing, to keep your own computers in step without a server.
- Dropbox, Google Drive or Nextcloud, if you need phone apps, editing a document together live, or years of proven use.
- Git, for source code.

Bonito has no phone interface, no Windows mount, no single sign-on and no end-to-end encryption.

If the process behind a mounted folder crashes on a Mac, a program can be told that its last save worked when it did not, so after `bonito mount` brings the folder back, check what you saved last.
