# Bonito Drive on Windows (x64)

[Downloads](../README.md#download) · [Everyday use](guide.md) · [Self-hosting](hosting.md)

You can use the browser, command line and connected agents. Windows does not mount a drive as a folder or start Bonito at sign-in.

## Download and verify

Get the ZIP for Windows and `SHA256SUMS` from the [latest release](https://github.com/bonito-labs/drive/releases/latest) and keep them in one folder. Open PowerShell in the download folder. For a newer release, change `0.1.0` to the version in the ZIP name, without a leading `v`.

Paste the whole block at once. It checks the ZIP and extracts it only if the program folder is new.

```powershell
& {
    $ErrorActionPreference = 'Stop'
    $version = '0.1.0'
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

## Run on Windows

In each new PowerShell window, set `$exe` again. Run the lines one at a time. Check that the ZIP build reports the version you downloaded and `windows/amd64` before starting it. A source build reports `dev`.

```powershell
$exe = Join-Path $env:LOCALAPPDATA 'Programs\Bonito Drive\bonito.exe'
& $exe version
& $exe up
& $exe open
```

Run `& $exe help` to see the commands and `& $exe down` to stop the server. If you chose a different data folder, pass it to both `up` and `down`, for example `& $exe down --data 'D:\Bonito Data'`.

Try the [Windows PowerShell cookbook](../examples/windows-cookbook/README.md) to practice a guarded upload, a draft review or an undo on a disposable local drive.

## Upgrade on Windows

If you set `$env:BONITO_HOME` in PowerShell, set it to the same folder in each new session before running `down` or `up`.

[Verify the new ZIP](#download-and-verify). Quit connected agents and [set `$exe`](#run-on-windows) to the old program. Run `& $exe down`, adding `--data` with the same folder you used for `up` if you chose one. Once the server stops, back up your data.

Rename the old program folder and run the download block again. This keeps the same path to `bonito.exe` for connected agents. [Check the version and restart](#run-on-windows) with the same data folder.

## Remove Bonito on Windows

Disconnect each agent first, for example `& $exe disconnect claude`. Quit the agents and run `& $exe down` with the same `BONITO_HOME` and `--data` settings you used for `up`. Once the server stops, remove only the files you extracted or built. Keep your configuration and data. The default home folder is `$env:APPDATA\bonito`, with server data in its `server` folder.
