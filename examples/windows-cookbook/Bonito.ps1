# Each child gets a private home. Nothing changes in the calling shell.
$Utf8 = [Text.UTF8Encoding]::new($false, $true)

function Start-BonitoProcess {
    param([string[]]$Arguments, [string]$Session)
    $start = [Diagnostics.ProcessStartInfo]::new()
    $start.FileName = $Bonito
    $start.WorkingDirectory = $Scratch
    $start.UseShellExecute = $false
    $start.CreateNoWindow = $true
    $start.RedirectStandardInput = $true
    $start.RedirectStandardOutput = $true
    $start.RedirectStandardError = $true
    $start.StandardErrorEncoding = $Utf8
    $start.EnvironmentVariables.Clear()
    $start.EnvironmentVariables['SystemRoot'] = $env:SystemRoot
    $start.EnvironmentVariables['WINDIR'] = $env:SystemRoot
    $start.EnvironmentVariables['TEMP'] = $Scratch
    $start.EnvironmentVariables['TMP'] = $Scratch
    $start.EnvironmentVariables['HOME'] = $BonitoHome
    $start.EnvironmentVariables['USERPROFILE'] = $BonitoHome
    $start.EnvironmentVariables['BONITO_HOME'] = $BonitoHome
    if ($Session) { $start.EnvironmentVariables['BONITO_SESSION'] = $Session }

    # .NET Framework takes a single argument string. Double backslashes before
    # a quote or the closing delimiter, then escape embedded quotes.
    $quoted = foreach ($value in $Arguments) {
        '"' + ($value -replace '(\\*)"', '$1$1\"' -replace '(\\+)$', '$1$1') + '"'
    }
    $start.Arguments = $quoted -join ' '
    [Diagnostics.Process]::Start($start)
}

function Invoke-Bonito {
    param(
        [string[]]$Arguments,
        [string]$InputText = '',
        [string]$Session,
        [int]$ExpectedExitCode = 0,
        [switch]$BytesOnly
    )
    $process = Start-BonitoProcess -Arguments $Arguments -Session $Session
    $output = [IO.MemoryStream]::new()
    try {
        # Drain both pipes while the command runs. Write stdin as bytes so
        # PowerShell 5.1 cannot add a newline or encode the text as ASCII.
        $copy = $process.StandardOutput.BaseStream.CopyToAsync($output)
        $errors = $process.StandardError.ReadToEndAsync()
        $payload = $Utf8.GetBytes($InputText)
        $process.StandardInput.BaseStream.Write($payload, 0, $payload.Length)
        $process.StandardInput.Close()
        if (-not $process.WaitForExit(30000)) {
            throw "Timed out running bonito $($Arguments[0])."
        }
        [void]$copy.GetAwaiter().GetResult()
        $diagnostic = $errors.GetAwaiter().GetResult()
        if ($process.ExitCode -ne $ExpectedExitCode) {
            throw "bonito $($Arguments -join ' ') exited $($process.ExitCode), expected $ExpectedExitCode. $diagnostic"
        }
        $bytes = $output.ToArray()
        $text = if (-not $BytesOnly) { $Utf8.GetString($bytes) }
        [pscustomobject]@{
            ExitCode = $process.ExitCode
            Bytes = $bytes
            Text = $text
            ErrorText = $diagnostic
        }
    } finally {
        if (-not $process.HasExited) {
            $process.Kill()
            $process.WaitForExit()
        }
        $process.Dispose()
        $output.Dispose()
    }
}

function Invoke-BonitoJson {
    param(
        [string[]]$Arguments,
        [string]$InputText = '',
        [string]$Session,
        [int]$ExpectedExitCode = 0
    )
    $result = Invoke-Bonito @PSBoundParameters
    # status and drive list indent a single JSON document. File commands
    # print one object per line and may legitimately return no rows.
    if ($Arguments[0] -in @('status', 'drive')) {
        ConvertFrom-Json -InputObject $result.Text
    } else {
        foreach ($line in $result.Text.Split("`n")) {
            if ($line.Length) { ConvertFrom-Json -InputObject $line }
        }
    }
}

function Assert-Recipe {
    param([bool]$Condition, [string]$Message)
    if (-not $Condition) { throw "Check failed. $Message" }
    $Stats.Checks++
}

function Assert-Bytes {
    param([byte[]]$Actual, [byte[]]$Expected, [string]$Message)
    Assert-Recipe -Condition ([Collections.StructuralComparisons]::StructuralEqualityComparer.Equals(
        $Actual, $Expected
    )) -Message $Message
}

function Assert-DriveText {
    param([string]$Path, [string]$Expected, [string]$Drive = 'Drive')
    $read = Invoke-Bonito -BytesOnly -Arguments @('cat', '--raw', '--drive', $Drive, $Path)
    Assert-Bytes -Actual $read.Bytes -Expected $Utf8.GetBytes($Expected) -Message "Unexpected bytes in $Drive/$Path."
}
