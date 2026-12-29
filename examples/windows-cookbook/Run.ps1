#requires -Version 5.1
[CmdletBinding()]
param(
    [Parameter(Mandatory)][string]$Bonito,
    [ValidatePattern('\A(all|0[1-9]|1[0-2])\z')][string]$Recipe = 'all'
)

$ErrorActionPreference = 'Stop'
Set-StrictMode -Version Latest
. (Join-Path $PSScriptRoot 'Bonito.ps1')
$Bonito = (Get-Item -LiteralPath $Bonito -ErrorAction Stop).FullName
if (-not [IO.File]::Exists($Bonito)) { throw 'Specify the path to bonito.exe.' }
$recipes = @(
    '01-bootstrap', '02-upload', '03-rename', '04-quantity',
    '05-atomic', '06-append', '07-history', '08-source',
    '09-undo', '10-draft', '11-restore', '12-export'
)
if ($Recipe -ne 'all') {
    $recipes = @($recipes | Where-Object { $_.StartsWith("$Recipe-") })
}

# Let Windows allocate a free loopback port. A fresh home keeps this server
# and every client separate from your normal Bonito installation.
$tempRoot = [IO.Path]::GetFullPath([IO.Path]::GetTempPath())
$leaf = 'bonito-cookbook-' + [guid]::NewGuid().ToString('N')
$Scratch = Join-Path $tempRoot $leaf
$BonitoHome = Join-Path $Scratch 'home'
$Data = Join-Path $BonitoHome 'server'
$runFile = Join-Path $Data 'run.json'
$Server = $null
$RunInfo = $null
$Stats = @{ Checks = 0 }
[void](New-Item -ItemType Directory -Path $Scratch)
try {
    $Server = Start-BonitoProcess -Arguments @('serve', '--listen', '127.0.0.1:0')
    $Server.StandardInput.Close()
    $log = $Server.StandardError.ReadToEndAsync()
    $null = $Server.StandardOutput.ReadToEndAsync()
    $timer = [Diagnostics.Stopwatch]::StartNew()
    while (-not [IO.File]::Exists($runFile)) {
        if ($Server.HasExited) { throw "Bonito exited during startup. $($log.Result)" }
        if ($timer.Elapsed.TotalSeconds -gt 20) { throw 'Timed out waiting for run.json.' }
        Start-Sleep -Milliseconds 50
    }
    $record = ConvertFrom-Json -InputObject ([IO.File]::ReadAllText($runFile, $Utf8))
    if ($record.pid -ne $Server.Id -or $Server.HasExited -or
        $record.url -cnotmatch '\Ahttp://127\.0\.0\.1:[1-9][0-9]{0,4}\z' -or
        [string]::IsNullOrWhiteSpace($record.instance)) {
        throw 'The temporary server did not announce its own loopback address and instance.'
    }
    $RunInfo = $record
    foreach ($name in $recipes) {
        $before = $Stats.Checks
        try {
            & (Join-Path $PSScriptRoot "recipes\$name.ps1")
        } catch {
            throw "Recipe $name failed. $($_.Exception.Message)"
        }
        if ($Stats.Checks -le $before) { throw "No checks ran in $name." }
        Write-Output "PASS $name ($($Stats.Checks - $before) checks)"
    }
} finally {
    try {
        if ($null -ne $Server -and -not $Server.HasExited -and $null -ne $RunInfo) {
            $null = Invoke-Bonito -Arguments @('down', '--data', $Data, '--if-instance', $RunInfo.instance)
        }
    } finally {
        if ($null -ne $Server) {
            # Startup or shutdown may have failed. Only end the child we own.
            if (-not $Server.HasExited) { $Server.Kill() }
            $Server.WaitForExit()
            $Server.Dispose()
        }
        $resolved = (Resolve-Path -LiteralPath $Scratch).ProviderPath
        if (-not [IO.Path]::IsPathRooted($resolved) -or
            $resolved -ne [IO.Path]::GetFullPath((Join-Path $tempRoot $leaf))) {
            throw "Unexpected cleanup path $resolved."
        }
        Remove-Item -LiteralPath $resolved -Recurse -Force
    }
}
$label = if ($recipes.Count -eq 1) { 'recipe' } else { 'recipes' }
Write-Output "Passed $($recipes.Count) $label and $($Stats.Checks) checks. Temporary Drive removed."
