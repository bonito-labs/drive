<p align="center">
  <img src="web/static/favicon.svg" width="96" alt="Bonito Drive" />
</p>

<h1 align="center">Bonito Drive</h1>

<p align="center">
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-Apache--2.0-blue" alt="Apache 2.0 license" /></a>
  <a href="#download"><img src="https://img.shields.io/badge/platform-macOS%20%7C%20Linux%20%7C%20Windows-lightgrey" alt="macOS, Linux and Windows" /></a>
  <a href="https://github.com/bonito-labs/drive/releases/latest"><img src="https://img.shields.io/github/v/release/bonito-labs/drive?sort=semver" alt="Latest release" /></a>
  <a href="https://github.com/bonito-labs/drive/actions/workflows/check.yml"><img src="https://img.shields.io/github/actions/workflow/status/bonito-labs/drive/check.yml?branch=main" alt="Build and tests on main" /></a>
</p>

<p align="center">
  <strong>The open-source alternative to <a href="https://flashdrive.com/">FlashDrive</a> for AI agents.</strong><br />
  One shared folder for your agents. Keep the files on your own machine or server.
</p>

<p align="center">
  <a href="#download">Download</a> &middot;
  <a href="#try-locally">Quick start</a> &middot;
  <a href="#run-it-on-a-server">Self-host</a> &middot;
  <a href="#documentation">Docs</a> &middot;
  <a href="sdk/python/README.md">Python SDK</a>
</p>

---

Claude Code saves a research brief. You close the chat. Tomorrow, Codex reads the brief and writes a report. When the source material changes, Bonito shows you which reports may need another look.

Keep code and pull requests in Git. Use Bonito for the datasets, drafts and results your agents share between runs.

## Download

On macOS and Linux, the installer checks the download against its published SHA-256 sum and puts `bonito` in `~/.local/bin`.

```sh
curl -fsSL https://github.com/bonito-labs/drive/releases/latest/download/install.sh | sh
```

For a manual install, choose a [v0.2.0](https://github.com/bonito-labs/drive/releases/tag/v0.2.0) archive and verify it against [SHA256SUMS](https://github.com/bonito-labs/drive/releases/download/v0.2.0/SHA256SUMS).

| Platform | Download | How to open your drive |
| --- | --- | --- |
| macOS | [Apple silicon](https://github.com/bonito-labs/drive/releases/download/v0.2.0/bonito_0.2.0_darwin_arm64.tar.gz) · [Intel](https://github.com/bonito-labs/drive/releases/download/v0.2.0/bonito_0.2.0_darwin_amd64.tar.gz) | Finder, browser or CLI |
| Linux | [x64](https://github.com/bonito-labs/drive/releases/download/v0.2.0/bonito_0.2.0_linux_amd64.tar.gz) · [ARM64](https://github.com/bonito-labs/drive/releases/download/v0.2.0/bonito_0.2.0_linux_arm64.tar.gz) | Mounted folder with FUSE 3, browser or CLI |
| Windows | [x64 ZIP](https://github.com/bonito-labs/drive/releases/download/v0.2.0/bonito_0.2.0_windows_amd64.zip) | [Browser or PowerShell](docs/windows.md) |

[What’s new in v0.2.0](docs/releases/v0.2.0.md) · Compare agent drafts, check a report’s inputs from a script, and set up a persistent server in your browser.

Bonito is early software. The storage format may change. Keep a separate copy of important files.

## Features

- **Share a folder across sessions.** Connect Claude Code, Codex, Cursor and other MCP clients. Give each one access to just the folder it needs.
- **See what changed.** Open Activity to review edits by agent, file or session. [Undo a session](docs/guide.md#undo-an-agents-edits) while keeping independent edits made later.
- **Compare drafts.** Let two agents work on separate copies, then [review their proposals](docs/guide.md#compare-two-agents-proposals) before changing the original.
- **Catch outdated work.** Run `bonito history --stale` to find files whose recorded inputs changed.
- **Work from a script.** Give a remote worker temporary access to a folder and [read or write files from Python](sdk/python/README.md).

<p>
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/media/activity-dark.png">
    <img src="docs/media/activity-light.png" width="100%" alt="Activity shows Claude’s price changes and launch date edits, with an option to undo all six files">
  </picture>
</p>

## Try locally

You can follow along with Claude Code and Codex, or [try two Python workers](sdk/python/examples/order_handoff/README.md) without a model account.

On macOS or Linux, [install Bonito](#download) or build it below. Make sure `~/.local/bin` is on your `PATH`. On Debian and Ubuntu, install FUSE with `sudo apt install fuse3`. For Windows, follow the [PowerShell guide](docs/windows.md).

### Build from source

<details>
<summary>Show build commands for the latest changes on <code>main</code></summary>

Clone this repository or [download the source](https://github.com/bonito-labs/drive/archive/refs/heads/main.zip) and extract it. From the project root with [Go 1.26 or newer](https://go.dev/dl/), run

```sh
mkdir -p "$HOME/.local/bin"
go build -o "$HOME/.local/bin/bonito" ./cmd/bonito
export PATH="$HOME/.local/bin:$PATH"
```

</details>

In this source build, run `bonito open` after starting your drive for a [short welcome](docs/guide.md#meet-bonito-drive). You can connect an agent or open Files right away.

### Hand a file from Claude Code to Codex

Start with a fresh drive. If an agent already uses Bonito, add `--name example` to its connect and disconnect commands to preserve your existing setup.

```sh
bonito up
bonito mkdir handoff
bonito connect claude --folder handoff
bonito connect codex --folder handoff
```

Bonito mounts `~/Bonito/Drive` and asks before changing either agent’s settings. Use direct edits for this example. The folder limit applies to Bonito’s MCP tools. Programs using the mount have your access.

Start a new **Claude Code** session and ask it to save a file.

> Use Bonito’s MCP tools to write three weekend project ideas to `handoff/ideas.md`.

Once the file is saved, close that session. Ask **Codex** to continue in a fresh session.

> Use Bonito’s MCP tools to read `handoff/ideas.md`. Pick one idea and write a three-step plan to `handoff/plan.md`.

```sh
bonito cat handoff/plan.md
bonito history
bonito history --inputs handoff/plan.md
```

You should see the plan and both authors. The last command shows whether the ideas have changed since Codex read them, provided Codex read and wrote the files in one MCP session. Run `bonito open` to review the edits in your browser.

<details>
<summary>Disconnect the agents and stop the local drive</summary>

```sh
bonito disconnect claude
bonito disconnect codex
bonito unmount --all
bonito down
```

Your files stay on disk. Run `bonito up` to mount the drive again.

</details>

## Run it on a server

To keep a drive available when your laptop is closed, run Bonito on an always-on server. The software is free. You provide hosting, storage and [backups](docs/hosting.md#backups).

| Setup | What you need |
| --- | --- |
| [Render](packaging/render/README.md) | A paid service and disk. Use the generated setup code to claim the drive in your browser. |
| [Docker](docs/hosting.md#docker) | A host with Docker Compose and an HTTPS proxy for remote access. |
| [Linux service](docs/hosting.md#run-it-on-a-server) | A Linux server with systemd, a domain pointing to it and ports 80 and 443 open. |

For the Linux service, install Bonito on the server and replace `drive.example.com` with your domain.

```sh
sudo "$(command -v bonito)" up --domain drive.example.com
```

On [`main`](#build-from-source) after v0.2.0, you can also [give each teammate a private drive on first sign-in and let them approve an agent in the browser](docs/managed.md). Both options are off by default.

Prefer to keep files on your computer? A [relay](docs/hosting.md#connect-through-a-bonito-relay) lets other machines reach it while it’s running. You need a relay operator or your own relay.

## Documentation

- [Everyday commands, sharing and recovery](docs/guide.md)
- [Two Python workers, one print order](sdk/python/examples/order_handoff/README.md) · Try a handoff without an AI subscription or mount.
- [Remote access, storage and backups](docs/hosting.md)
- [Agent permissions and security](docs/guide.md#security)
- [Design](DESIGN.md) · [Agent benchmarks](bench/agents/README.md)

## Contributing

The [Go binary](cmd/bonito) serves the [web console](web/static) and [MCP tools](internal/mcp). With Go 1.26+, Node.js and Python 3.10+, run the [local checks](docs/iteration.md) against temporary drives. They cover setup, agent handoffs, relay outages and backup recovery.

```sh
python3 scripts/drivecheck.py --rounds 2
```

## License

[Apache 2.0](LICENSE)
