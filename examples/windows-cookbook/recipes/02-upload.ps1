# From the cookbook folder, run .\Run.ps1 -Bonito $exe -Recipe 02

# Guard a local edit with both the file ID and the revision you read.
# The scratch volume must support hard links. Give get a new destination.
$drivePath = 'upload.txt'
$localPath = Join-Path -Path $Scratch -ChildPath 'shop hours.txt'
$original = "Caf$([char]0x00E9) opens at 09:00.`r`n"
$created = Invoke-BonitoJson -Arguments @('put', '--json', '-', $drivePath) -InputText $original
Assert-Recipe -Message 'The first upload must create upload.txt.' -Condition (
    $created.outcome -ceq 'applied' -and $created.entry.path -ceq $drivePath -and
    $created.entry.rev -gt 0 -and $created.entry.id.Length -gt 0
)
Assert-DriveText -Path $drivePath -Expected $original

# Keep the id and rev from this single download. Two editors start here.
$download = Invoke-BonitoJson -Arguments @('get', '--json', $drivePath, $localPath)
$fileId = $download.id
$base = [string]$download.rev
$downloaded = [IO.File]::ReadAllBytes($localPath)
Assert-Bytes -Actual $downloaded -Expected $Utf8.GetBytes($original) -Message 'The download changed the file bytes.'
$localText = $Utf8.GetString($downloaded)
Assert-Recipe -Message 'The download must match the original size, ID and revision.' -Condition (
    $download.size -eq $Utf8.GetByteCount($original) -and
    $fileId -ceq $created.entry.id -and $download.rev -eq $created.entry.rev
)

# Change the local copy. A plain put refuses to overwrite different content.
$updated = $localText.Replace('09:00', '08:30')
[IO.File]::WriteAllText($localPath, $updated, $Utf8)
$refused = Invoke-Bonito -Arguments @('put', $localPath, $drivePath) -ExpectedExitCode 4
Assert-Recipe -Message 'The refusal must identify the current revision.' -Condition (
    $refused.Bytes.Length -eq 0 -and $refused.ErrorText.Contains("--base $base")
)
Assert-DriveText -Path $drivePath -Expected $original

# --file-id protects against a different file at the path. --base guards its revision.
$saved = Invoke-BonitoJson -Arguments @(
    'put', '--json', '--file-id', $fileId, '--base', $base, $localPath, $drivePath
)
Assert-Recipe -Message 'The guarded edit must advance the revision of the same file.' -Condition (
    $saved.outcome -ceq 'applied' -and $saved.entry.id -ceq $fileId -and
    $saved.entry.path -ceq $drivePath -and $saved.entry.rev -gt $download.rev
)
Assert-DriveText -Path $drivePath -Expected $updated

# Simulate the other editor using the old revision. On exit 4, read again and reconcile.
$lateEdit = $localText.Replace('09:00', '10:00')
$stale = Invoke-Bonito -InputText $lateEdit -ExpectedExitCode 4 -Arguments @(
    'put', '--file-id', $fileId, '--base', $base, '-', $drivePath
)
Assert-Recipe -Message 'The other editor must receive a stale revision conflict.' -Condition (
    $stale.Bytes.Length -eq 0 -and $stale.ErrorText.Contains('changed since you read it')
)
Assert-DriveText -Path $drivePath -Expected $updated

# History lists newest first. The two refusals must leave no extra revisions.
$changes = @(Invoke-BonitoJson -Arguments @('history', '--json', $drivePath))
Assert-Recipe -Message 'Only the guarded edit and the original upload should appear.' -Condition (
    $changes.Count -eq 2 -and $changes[0].seq -eq $saved.entry.rev -and
    $changes[1].seq -eq $download.rev -and $changes[0].prev_rev -eq $download.rev
)
