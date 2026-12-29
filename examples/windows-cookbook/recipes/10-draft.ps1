# From the cookbook folder, run .\Run.ps1 -Bonito $exe -Recipe 10

# Test new Saturday hours in a draft while the original note stays on Drive.
$path = 'draft-note.txt'
$original = "Saturday opening time is 9 AM.`r`n"
$proposal = "Saturday opening time is 10 AM.`r`n"
$revised = "Saturday opening time is 10:30 AM.`r`n"
$null = Invoke-Bonito -Arguments @('put', '-', $path) -InputText $original
$draft = Invoke-BonitoJson -Arguments @('draft', 'new', 'hours', '--json')
$draftDrive = 'Drive/hours'
$base = Invoke-BonitoJson -Arguments @('cat', '--drive', $draftDrive, '--json', $path)
$writeDraft = @('put', '--drive', $draftDrive, '--json', '--file-id', $base.id, '--base')
$proposed = Invoke-BonitoJson -Arguments ($writeDraft + @([string]$base.rev, '-', $path)) -InputText $proposal
Assert-DriveText -Path $path -Drive $draftDrive -Expected $proposal
Assert-DriveText -Path $path -Expected $original

# Save the complete review. PowerShell 5.1 would re-encode stdout with >.
$reviewFile = Join-Path $Scratch 'draft-review.json'
$show = @('draft', 'show', $draftDrive, '--json')
$result = Invoke-Bonito -Arguments $show
[IO.File]::WriteAllBytes($reviewFile, $result.Bytes)
$first = ConvertFrom-Json -InputObject $result.Text
Assert-Recipe -Condition (
    $first.id -ceq $draft.id -and $first.base -eq $draft.seq -and
    $first.seq -gt $first.base -and $first.round -eq 0
) -Message 'The first review covers the draft edit in its initial round'
Assert-Recipe -Condition (
    $first.changed.Count -eq 1 -and $first.changed[0].entry.path -ceq $path -and
    $first.changed[0].entry.id -ceq $base.id -and $first.changed[0].entry.rev -eq $proposed.entry.rev
) -Message 'Only the Saturday note changed'

# A later edit invalidates the saved review. Exit 4 can also mean partial
# acceptance, so check for a stale review and the absence of a receipt.
$revision = [string]$proposed.entry.rev
$null = Invoke-Bonito -Arguments ($writeDraft + @($revision, '-', $path)) -InputText $revised
$accept = @('draft', 'accept', $draftDrive, '--review', $reviewFile, '--yes', '--json')
$stale = Invoke-Bonito -Arguments $accept -ExpectedExitCode 4
Assert-Recipe -Condition (
    $stale.ErrorText.Contains('review is out of date') -and $stale.Bytes.Length -eq 0
) -Message 'Bonito refused the outdated review without accepting any changes'
Assert-DriveText -Path $path -Expected $original
Assert-DriveText -Path $path -Drive $draftDrive -Expected $revised

# Check the new version before accepting it with the same command.
$result = Invoke-Bonito -Arguments $show
[IO.File]::WriteAllBytes($reviewFile, $result.Bytes)
$reviewBytes = [IO.File]::ReadAllBytes($reviewFile)
Assert-Bytes -Actual $reviewBytes -Expected $result.Bytes -Message 'Saving the review changed its bytes.'
$fresh = ConvertFrom-Json -InputObject $Utf8.GetString($reviewBytes)
Assert-Recipe -Condition (
    $fresh.id -ceq $first.id -and $fresh.base -eq $first.base -and
    $fresh.seq -gt $first.seq -and $fresh.round -eq $first.round
) -Message 'The draft advanced in the same review round while Drive stayed put'
Assert-Recipe -Condition (
    $fresh.changed.Count -eq 1 -and $fresh.changed[0].kind -ceq 'put' -and
    $fresh.changed[0].entry.path -ceq $path -and $fresh.changed[0].entry.rev -eq $fresh.seq
) -Message 'The latest edit replaces just the Saturday note'

$receipt = Invoke-BonitoJson -Arguments $accept
Assert-Recipe -Condition (
    $receipt.accepted -eq 1 -and $receipt.left.Count -eq 0 -and $receipt.seq -gt $fresh.base
) -Message 'Drive accepted one change and nothing remains in the draft'
$saved = Invoke-BonitoJson -Arguments @('cat', '--json', $path)
Assert-Recipe -Condition (
    $saved.id -ceq $base.id -and $saved.rev -eq $receipt.seq
) -Message 'The same note has the revision from the acceptance receipt.'
Assert-DriveText -Path $path -Expected $revised
