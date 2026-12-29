# From the cookbook folder, run .\Run.ps1 -Bonito $exe -Recipe 11

# The second save gives us a commit where both files exist.
$agenda = "Doors open at 9 AM.`r`n"
$directions = "Use the north entrance.`r`n"
$first = Invoke-BonitoJson -Arguments @('put', '--json', '-', 'restore/agenda.txt') -InputText $agenda
$second = Invoke-BonitoJson -Arguments @('put', '--json', '-', 'restore/map.txt') -InputText $directions
$at = [string]$second.entry.rev
Assert-Recipe -Condition (
    $first.entry.id -and $second.entry.id -and $first.entry.id -cne $second.entry.id -and
    $second.entry.rev -gt $first.entry.rev
) -Message 'Expected two different files in successive saves.'

# Change the agenda, remove the map and add a new note.
$change = "Doors open at noon.`r`n"
$note = "Bring a badge.`r`n"
$edited = Invoke-BonitoJson -Arguments @(
    'put', '--json', '--file-id', $first.entry.id, '--base', [string]$first.entry.rev, '-', 'restore/agenda.txt'
) -InputText $change
$removed = Invoke-BonitoJson -Arguments @('rm', '--json', '--file-id', $second.entry.id, 'restore/map.txt')
$added = Invoke-BonitoJson -Arguments @('put', '--json', '-', 'restore/note.txt') -InputText $note
Assert-Recipe -Condition (
    $edited.entry.id -ceq $first.entry.id -and $removed.entry.id -ceq $second.entry.id -and
    $removed.entry.deleted -and $added.entry.id -and $added.entry.id -cne $first.entry.id -and
    $added.entry.id -cne $second.entry.id
) -Message 'The edit, deletion and addition must affect distinct files.'
Assert-Recipe -Condition (
    $edited.entry.rev -gt $second.entry.rev -and $removed.entry.rev -gt $edited.entry.rev -and
    $added.entry.rev -gt $removed.entry.rev
) -Message 'Expected all three changes after the chosen commit.'

# The preview should name only the two original files and leave Drive unchanged.
$plan = Invoke-BonitoJson -Arguments @('restore', '--at', $at, '--dry-run', '--json', 'restore')
Assert-Recipe -Condition (
    $plan.commits.Count -eq 0 -and $plan.left.Count -eq 0 -and
    $plan.done.Count -eq 2
) -Message 'Expected two planned changes, no conflicts and no writes.'
Assert-Recipe -Condition (
    $plan.done[0].action -ceq 'reverted' -and $plan.done[0].path -ceq 'restore/agenda.txt' -and
    $plan.done[0].id -ceq $first.entry.id
) -Message 'Expected the earlier agenda.'
Assert-Recipe -Condition (
    $plan.done[1].action -ceq 'restored' -and $plan.done[1].path -ceq 'restore/map.txt' -and
    $plan.done[1].id -ceq $second.entry.id
) -Message 'Expected the deleted map.'
$current = @(Invoke-BonitoJson -Arguments @('ls', '--json', 'restore') | Sort-Object -Property path)
Assert-Recipe -Condition (
    $current.Count -eq 2 -and $current[0].path -ceq 'restore/agenda.txt' -and
    $current[0].rev -eq $edited.entry.rev -and $current[1].path -ceq 'restore/note.txt' -and
    $current[1].rev -eq $added.entry.rev
) -Message 'The dry run changed the folder.'
Assert-DriveText -Path 'restore/agenda.txt' -Expected $change
Assert-DriveText -Path 'restore/note.txt' -Expected $note

# --yes replans without asking. Use it here only on the private throwaway Drive.
# Omitting --exact keeps files added after the selected commit.
$result = Invoke-BonitoJson -Arguments @('restore', '--at', $at, '--yes', '--json', 'restore')
Assert-Recipe -Condition (
    $result.commits.Count -eq 1 -and $result.commits[0] -gt $added.entry.rev -and
    $result.left.Count -eq 0 -and $result.done.Count -eq 2
) -Message 'Expected one new commit for both changes.'
foreach ($index in 0, 1) {
    $step = $result.done[$index]
    $expected = $plan.done[$index]
    Assert-Recipe -Condition (
        $step.id -ceq $expected.id -and $step.path -ceq $expected.path -and
        $step.action -ceq $expected.action
    ) -Message 'The restore differed from the preview.'
}

$files = @(Invoke-BonitoJson -Arguments @('ls', '--json', 'restore') | Sort-Object -Property path)
Assert-Recipe -Condition (
    $files.Count -eq 3 -and $files[0].path -ceq 'restore/agenda.txt' -and
    $files[1].path -ceq 'restore/map.txt' -and $files[2].path -ceq 'restore/note.txt'
) -Message 'Unexpected folder contents.'
Assert-Recipe -Condition (
    $files[0].id -ceq $first.entry.id -and $files[1].id -ceq $second.entry.id -and
    $files[0].rev -eq $result.commits[0] -and $files[1].rev -eq $result.commits[0]
) -Message 'Wrong restored IDs or revisions.'
Assert-Recipe -Condition (
    $files[2].id -ceq $added.entry.id -and $files[2].rev -eq $added.entry.rev
) -Message 'The newer note changed.'
Assert-DriveText -Path 'restore/agenda.txt' -Expected $agenda
Assert-DriveText -Path 'restore/map.txt' -Expected $directions
Assert-DriveText -Path 'restore/note.txt' -Expected $note
