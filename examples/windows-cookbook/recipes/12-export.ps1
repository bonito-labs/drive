# From the cookbook folder, run .\Run.ps1 -Bonito $exe -Recipe 12

# Upload binary data from a file so it never passes through a text encoding.
$sample = Join-Path $Scratch 'sample.bin'
$binary = [byte[]](0, 255, 128, 13, 10, 26, 0, 42)
[IO.File]::WriteAllBytes($sample, $binary)
$upload = Invoke-BonitoJson -Arguments @('put', '--json', $sample, 'export/sample.bin')

# The note's first revision identifies a commit that contains both files.
$original = "Caf$([char]0x00E9) sample A`r`n"
$note = Invoke-BonitoJson -InputText $original -Arguments @('put', '--json', '-', 'export/note.txt')
$commit = $note.entry.rev
Assert-Recipe -Condition (
    $upload.outcome -ceq 'applied' -and $note.outcome -ceq 'applied' -and $commit -gt $upload.entry.rev
) -Message 'The sample must be on Drive before the note is saved.'

# A save without a final newline should also round-trip exactly.
$current = 'Sample A approved.'
$updated = Invoke-BonitoJson -InputText $current -Arguments @(
    'put', '--json', '--base', [string]$commit, '--file-id', $note.entry.id, '-', 'export/note.txt'
)
$later = "Ready to ship.`r`n"
$added = Invoke-BonitoJson -InputText $later -Arguments @('put', '--json', '-', 'export/later.txt')
Assert-Recipe -Condition (
    $added.entry.rev -gt $updated.entry.rev -and $updated.entry.rev -gt $commit
) -Message 'Both changes must come after the chosen commit.'

# Bonito creates this folder and puts the contents of Drive:export directly inside.
$destination = Join-Path $Scratch 'Earlier samples'
$receipt = Invoke-BonitoJson -Arguments @(
    'export', '--at', [string]$commit, '--json', $destination, 'Drive:export'
)
Assert-Recipe -Condition (
    $receipt.to -ceq $destination -and $receipt.seq -eq $commit -and
    $receipt.files -eq 2 -and $receipt.written -eq 2 -and
    $receipt.bytes -eq ($Utf8.GetByteCount($original) + $binary.Length)
) -Message 'The export receipt must account for both files at the chosen commit.'

$noteBytes = [IO.File]::ReadAllBytes((Join-Path $destination 'note.txt'))
$sampleBytes = [IO.File]::ReadAllBytes((Join-Path $destination 'sample.bin'))
Assert-Bytes -Actual $noteBytes -Expected $Utf8.GetBytes($original) -Message 'Original UTF-8 note bytes differ.'
Assert-Bytes -Actual $sampleBytes -Expected $binary -Message 'Exported binary sample bytes differ.'
Assert-Recipe -Condition (
    -not (Test-Path -LiteralPath (Join-Path $destination 'later.txt'))
) -Message 'The new file must be absent from the earlier copy.'

# The marker records a completed export. The live Drive keeps its latest commit.
$markerPath = Join-Path $destination '.bonito-export'
$marker = ConvertFrom-Json -InputObject ([IO.File]::ReadAllText($markerPath, $Utf8))
$drive = @(Invoke-BonitoJson -Arguments @('drive', 'list', '--json'))[0]
Assert-Recipe -Condition (
    $marker.done -eq $true -and $marker.drive -ceq $drive.id -and $marker.folder -ceq 'export' -and
    $marker.seqs.Count -eq 1 -and $marker.seqs[0] -eq $commit
) -Message 'The marker must identify the completed folder export.'
Assert-Recipe -Condition ($drive.seq -eq $added.entry.rev) -Message 'Export must leave Drive at the latest commit.'
Assert-DriveText -Path 'export/note.txt' -Expected $current
Assert-DriveText -Path 'export/later.txt' -Expected $later
$live = Invoke-Bonito -BytesOnly -Arguments @('cat', '--raw', 'export/sample.bin')
Assert-Bytes -Actual $live.Bytes -Expected $binary -Message 'The live binary sample changed.'
