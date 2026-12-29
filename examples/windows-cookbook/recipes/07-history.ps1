# From the cookbook folder, run .\Run.ps1 -Bonito $exe -Recipe 07

# -Session sets BONITO_SESSION for one command. Two sessions edit one notice.
$editor = 'history-editor'
$reviewer = 'history-reviewer'
$notice = 'history-notice.txt'
$log = 'history-review.txt'
$draft = "Draft - Doors open at 8 AM.`r`n"
$correction = "Draft - Doors open at 9 AM.`r`n"
$published = "Doors open at 9 AM.`r`n"
$note = "Opening time confirmed.`r`n"

$first = Invoke-BonitoJson -Session $editor -InputText $draft -Arguments @('put', '--json', '-', $notice)
$fixed = Invoke-BonitoJson -Session $reviewer -InputText $correction -Arguments @(
    'put', '--json', '--file-id', $first.entry.id, '--base', [string]$first.entry.rev, '-', $notice
)
$final = Invoke-BonitoJson -Session $editor -InputText $published -Arguments @(
    'put', '--json', '--file-id', $fixed.entry.id, '--base', [string]$fixed.entry.rev, '-', $notice
)
$record = Invoke-BonitoJson -Session $reviewer -InputText $note -Arguments @('put', '--json', '-', $log)
$noticeId = $first.entry.id
Assert-Recipe -Condition (
    $noticeId -and $fixed.entry.id -ceq $noticeId -and $final.entry.id -ceq $noticeId -and
    $record.entry.id -and $record.entry.id -cne $noticeId
) -Message 'The notice keeps its ID and the review log gets a different ID.'

# Query the whole drive. Each result must skip the other session's commits.
$edits = @(Invoke-BonitoJson -Arguments @('history', '--session', $editor, '--json'))
$reviews = @(Invoke-BonitoJson -Arguments @('history', '--session', $reviewer, '--json'))
Assert-Recipe -Condition (
    $edits.Count -eq 2 -and $edits[0].entry.actor.session -ceq $editor -and
    $edits[1].entry.actor.session -ceq $editor -and $edits[0].seq -gt $edits[1].seq -and
    $edits[0].seq -eq $final.entry.rev -and $edits[1].seq -eq $first.entry.rev -and
    $edits[0].entry.id -ceq $noticeId -and $edits[1].entry.id -ceq $noticeId
) -Message 'Editor history contains only the published notice and the original draft, newest first.'
Assert-Recipe -Condition (
    $reviews.Count -eq 2 -and $reviews[0].entry.actor.session -ceq $reviewer -and
    $reviews[1].entry.actor.session -ceq $reviewer -and $reviews[0].seq -gt $reviews[1].seq -and
    $reviews[0].seq -eq $record.entry.rev -and $reviews[1].seq -eq $fixed.entry.rev -and
    $reviews[0].entry.id -ceq $record.entry.id -and $reviews[1].entry.id -ceq $noticeId
) -Message 'Reviewer history contains only the review log and the correction, newest first.'

# prev_rev follows the file, even when the previous writer is outside the filter.
Assert-Recipe -Condition (
    $edits[0].prev_rev -eq $reviews[1].seq -and $reviews[1].prev_rev -eq $edits[1].seq
) -Message 'The reviewer corrected the draft before the editor published it.'
$original = Invoke-Bonito -Arguments @('cat', '--raw', '--rev', [string]$edits[1].seq, $notice)
$previous = Invoke-Bonito -Arguments @('cat', '--raw', '--rev', [string]$edits[0].prev_rev, $notice)
Assert-Bytes -Actual $original.Bytes -Expected $Utf8.GetBytes($draft) -Message 'Original draft bytes differ.'
Assert-Bytes -Actual $previous.Bytes -Expected $Utf8.GetBytes($correction) -Message 'Corrected draft bytes differ.'
Assert-DriveText -Path $notice -Expected $published
Assert-DriveText -Path $log -Expected $note
