# From the cookbook folder, run .\Run.ps1 -Bonito $exe -Recipe 03

# Save week one's report, then read its ID and revision together.
$current = 'rename/current.txt'
$archive = 'rename/week-one.txt'
$draft = "Week 1 draft`n"
$final = "Week 1 final`n"
$next = "Week 2 draft`n"
$first = Invoke-BonitoJson -Arguments @('put', '--json', '-', $current) -InputText $draft
$read = Invoke-BonitoJson -Arguments @('cat', '--json', $current)
Assert-Recipe -Condition (
    $first.outcome -ceq 'applied' -and $read.id -and $read.id -ceq $first.entry.id -and
    $read.rev -gt 0 -and $read.rev -eq $first.entry.rev -and $read.content -ceq $draft
) -Message 'The first read returns the original ID, revision and draft.'

# A teammate archives the report and puts a new draft under the old name.
# --file-id guards its identity. The move takes the file's current revision.
$move = Invoke-BonitoJson -Arguments @('mv', '--json', '--file-id', $read.id, $current, $archive)
$second = Invoke-BonitoJson -Arguments @('put', '--json', '-', $current) -InputText $next
Assert-Recipe -Condition (
    $move.outcome -ceq 'applied' -and $move.entry.path -ceq $archive -and
    $move.entry.id -ceq $read.id -and $move.entry.rev -gt $read.rev -and
    $move.entry.cid -ceq $first.entry.cid
) -Message 'Renaming preserves the file ID and content and advances the revision.'
Assert-Recipe -Condition (
    $second.outcome -ceq 'applied' -and $second.entry.path -ceq $current -and
    $second.entry.id -and $second.entry.id -cne $read.id -and $second.entry.rev -gt $move.entry.rev
) -Message 'Reusing current.txt creates a different file.'

# Both reports contain "draft". Guarding the edit by ID prevents a wrong match.
$blockedEdit = Invoke-Bonito -ExpectedExitCode 4 -Arguments @(
    'edit', $current, '--file-id', $read.id, '--old', 'draft', '--new', 'final'
)
$blockedPut = Invoke-Bonito -ExpectedExitCode 4 -InputText $final -Arguments @(
    'put', '--file-id', $read.id, '--base', [string]$read.rev, '-', $current
)
$hint = "That file is now at $archive."
Assert-Recipe -Condition (
    $blockedEdit.Bytes.Length -eq 0 -and $blockedEdit.ErrorText.Contains("no longer at $current.") -and
    $blockedEdit.ErrorText.Contains($hint)
) -Message 'The stale edit exits 4 and points to week-one.txt.'
Assert-Recipe -Condition (
    $blockedPut.Bytes.Length -eq 0 -and $blockedPut.ErrorText.Contains("$current is not the file with that --file-id.") -and
    $blockedPut.ErrorText.Contains($hint)
) -Message 'The stale upload exits 4 and points to week-one.txt.'
$files = @(Invoke-BonitoJson -Arguments @('ls', '--json', 'rename'))
Assert-Recipe -Condition ($files.Count -eq 2) -Message 'Neither refusal leaves an extra copy.'
Assert-DriveText -Path $archive -Expected $draft
Assert-DriveText -Path $current -Expected $next

# Read the suggested path first. Retry only after checking the ID and contents.
$fresh = Invoke-BonitoJson -Arguments @('cat', '--json', $archive)
Assert-Recipe -Condition (
    $fresh.id -ceq $read.id -and $fresh.rev -eq $move.entry.rev -and $fresh.content -ceq $draft
) -Message 'The archive still holds the exact draft we intended to edit.'
$saved = Invoke-BonitoJson -InputText $final -Arguments @(
    'put', '--json', '--file-id', $fresh.id, '--base', [string]$fresh.rev, '-', $archive
)
Assert-Recipe -Condition (
    $saved.outcome -ceq 'applied' -and $saved.entry.id -ceq $read.id -and
    $saved.entry.path -ceq $archive -and $saved.entry.rev -gt $second.entry.rev
) -Message 'The guarded retry updates week one.'
Assert-DriveText -Path $archive -Expected $final
Assert-DriveText -Path $current -Expected $next

# A snapshot uses the names from that time. Live history follows each file ID.
$before = @(Invoke-BonitoJson -Arguments @('ls', '--json', '--as-of', [string]$read.rev, 'rename'))
Assert-Recipe -Condition (
    $before.Count -eq 1 -and $before[0].path -ceq $current -and $before[0].id -ceq $read.id
) -Message 'The original snapshot shows week one under current.txt.'
$weekOne = @(Invoke-BonitoJson -Arguments @('history', '--json', $archive))
$weekTwo = @(Invoke-BonitoJson -Arguments @('history', '--json', $current))
Assert-Recipe -Condition (
    $weekOne.Count -eq 3 -and $weekOne[0].kind -ceq 'put' -and $weekOne[0].seq -eq $saved.entry.rev -and
    $weekOne[0].entry.id -ceq $read.id -and $weekOne[0].entry.path -ceq $archive -and
    $weekOne[0].prev_rev -eq $move.entry.rev -and
    $weekOne[1].kind -ceq 'move' -and $weekOne[1].seq -eq $move.entry.rev -and
    $weekOne[1].entry.id -ceq $read.id -and $weekOne[1].prev_rev -eq $read.rev -and
    $weekOne[1].from -ceq $current -and $weekOne[1].entry.path -ceq $archive -and
    $weekOne[2].kind -ceq 'put' -and $weekOne[2].seq -eq $read.rev -and
    $weekOne[2].entry.id -ceq $read.id -and $weekOne[2].entry.path -ceq $current
) -Message 'Week one records exactly its final edit, rename and initial upload, newest first.'
Assert-Recipe -Condition (
    $weekTwo.Count -eq 1 -and $weekTwo[0].kind -ceq 'put' -and $weekTwo[0].seq -eq $second.entry.rev -and
    $weekTwo[0].entry.id -ceq $second.entry.id -and $weekTwo[0].entry.path -ceq $current
) -Message 'The new current.txt records only the week two upload.'

# Request the original draft through both live names. Only the archive owns it.
$prior = Invoke-BonitoJson -Arguments @('cat', '--json', '--rev', [string]$read.rev, $archive)
Assert-Recipe -Condition (
    $prior.id -ceq $read.id -and $prior.rev -eq $read.rev -and $prior.content -ceq $draft
) -Message 'The archive can still read the original draft by revision.'
$missing = Invoke-Bonito -Arguments @('cat', '--rev', [string]$read.rev, $current) -ExpectedExitCode 3
Assert-Recipe -Condition (
    $missing.Bytes.Length -eq 0 -and $missing.ErrorText.Contains("$current has no rev $($read.rev).")
) -Message 'The reused name rejects the original revision with exit 3 and no content.'
