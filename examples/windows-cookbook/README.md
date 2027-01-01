# Bonito Drive cookbook for Windows PowerShell 5.1

Run twelve checked examples on a new, disposable Drive. You can run any
example by itself. Read the corresponding script to see
the commands, the values they return and the checks that follow each change.

## Run the examples

The examples use Windows PowerShell 5.1 and a local temporary folder that
supports hard links. From the repository root, build Bonito with Go 1.26 or
newer, or skip the build and point `$exe` at a trusted Windows x64 build.

```powershell
go build -o .\bonito.exe ./cmd/bonito
if ($LASTEXITCODE -ne 0) { throw 'Build failed.' }
$exe = (Resolve-Path -LiteralPath '.\bonito.exe').ProviderPath
$runner = '.\examples\windows-cookbook\Run.ps1'
powershell.exe -NoProfile -NonInteractive -ExecutionPolicy RemoteSigned -File $runner -Bonito $exe
if ($LASTEXITCODE -ne 0) { throw 'The cookbook stopped at a failed check.' }
```

To try just the quantity correction, use the same two variables.

```powershell
powershell.exe -NoProfile -NonInteractive -ExecutionPolicy RemoteSigned -File $runner -Bonito $exe -Recipe 04
```

`RemoteSigned` applies to that PowerShell process only. Follow your organization's
script policy. If you already run local scripts, you can also use
`& $runner -Bonito $exe -Recipe 04`. No installation, mounted folder, login or
agent connection is needed.

Each successful recipe prints `PASS` and its number of checks. The final line
confirms that the temporary Drive was removed. A failed check stops the run.
The runner still stops its child server and cleans up its temporary files.

## Choose a recipe

| Number | Example | What to look for |
| --- | --- | --- |
| [01](recipes/01-bootstrap.ps1) | Start a temporary Drive | The child process, health check and server status agree on one loopback address. Drive is empty and writable. |
| [02](recipes/02-upload.ps1) | Guard a local upload | Keep `id` and `rev` from the same download. Bare and stale replacements both exit 4. |
| [03](recipes/03-rename.ps1) | Reuse a name after a move | A guarded edit and upload stop at the reused name. History follows the original file to its new path. |
| [04](recipes/04-quantity.ps1) | Correct one quantity | Matching both line breaks changes 1400 to 400, preserves 14000 and keeps CRLF. |
| [05](recipes/05-atomic.ps1) | Transfer inventory between two bins | A bad second match leaves both files untouched. The corrected batch gives them the same revision. |
| [06](recipes/06-append.ps1) | Append a batch of JSON Lines | Find the batch in history and compare the exact UTF-8 rows and final LF at that revision. |
| [07](recipes/07-history.ps1) | Look up a session | The session filter selects one task's saves. `prev_rev` links to the previous file revision across sessions. |
| [08](recipes/08-source.ps1) | Check a report's sources | `history --inputs` shows which source revision the report writer read. `stale` flags the old report after a recount. |
| [09](recipes/09-undo.ps1) | Undo one session | Review the quantity change and apply the saved preview. The order returns to 400 copies. The foil finish and a later save from the selected session survive. |
| [10](recipes/10-draft.ps1) | Review a draft | A stale JSON review exits 4. Accepting a fresh review changes the live note in one commit. |
| [11](recipes/11-restore.ps1) | Restore a folder | Preview and restore an earlier commit. A file added later stays in place. |
| [12](recipes/12-export.ps1) | Export a point in time | Verify the earlier text and binary bytes in a separate folder. The live files stay current. |

## How the runner handles your data

[Run.ps1](Run.ps1) starts `bonito serve --listen 127.0.0.1:0` with a fresh
`BONITO_HOME` below the Windows temporary directory. It waits for
`server\run.json`, verifies the process and address, and stops that instance
after the run. Bonito creates its local owner inside the temporary home.
The child processes inherit no saved Bonito location, token, agent session or
proxy from your shell.

[Bonito.ps1](Bonito.ps1) passes arguments directly to the executable and
checks every exit code. `-Session` sets `BONITO_SESSION` for one command.
Use a distinct session per task and keep related reads and writes together.
Recorded inputs can include unused files or omit earlier reads, so an empty
`stale` result cannot guarantee a report is current.

Windows PowerShell 5.1 can re-encode native output with `>` and add a newline
when piping strings to a program. The helper writes UTF-8 bytes without a BOM
to stdin and captures stdout as bytes, separately from stderr. The examples
specify LF, CRLF or no final newline. `-BytesOnly` skips decoding binary data.
The examples save review JSON with
`[IO.File]::WriteAllBytes` and compare file bytes before reporting success.
The script source uses ASCII so PowerShell 5.1 can read it without a BOM.

For real work, inspect what a preview would change and keep it private.
`undo --apply-review` uses the saved selection. `restore --yes` computes a
fresh plan, so the example uses it only on the isolated drive. With Undo or
draft acceptance, exit 4 can also mean that some changes were saved. Check
the receipt and the remaining work before trying again.
