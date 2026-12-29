# From the cookbook folder, run .\Run.ps1 -Bonito $exe -Recipe 05

# Move three items from bin A to bin B. Keep both counts in sync.
$null = Invoke-Bonito -Arguments @('put', '-', 'atomic-a.txt') -InputText "Bin A = 12`r`n"
$null = Invoke-Bonito -Arguments @('put', '-', 'atomic-b.txt') -InputText "Bin B = 8`r`n"
$readBoth = @('cat', '--json', 'atomic-a.txt', 'atomic-b.txt')
$a, $b = Invoke-BonitoJson -Arguments $readBoth
Assert-Recipe -Condition ($a.id -and $b.id -and $a.id -cne $b.id) -Message 'Each bin has a distinct file ID'

# The first count matches. The second deliberately asks for the wrong count.
$edits = @(
    @{ path = $a.path; file_id = $a.id; old = $a.content; new = "Bin A = 9`r`n" }
    @{ path = $b.path; file_id = $b.id; old = "Bin B = 7`r`n"; new = "Bin B = 11`r`n" }
)
$batch = @('edit', '--json-edits', '-', '--json')
$json = ConvertTo-Json -InputObject $edits -Compress
$failed = Invoke-Bonito -Arguments $batch -InputText $json -ExpectedExitCode 1
Assert-Recipe -Condition (
    $failed.ErrorText.Contains('atomic-b.txt: The old text was not found.')
) -Message 'The second match failed'
Assert-Recipe -Condition ($failed.Text.Length -eq 0) -Message 'No edit was reported as saved'

$stillA, $stillB = Invoke-BonitoJson -Arguments $readBoth
Assert-Recipe -Condition (
    $stillA.id -ceq $a.id -and $stillA.rev -eq $a.rev
) -Message 'Bin A kept its ID and revision'
Assert-Recipe -Condition (
    $stillB.id -ceq $b.id -and $stillB.rev -eq $b.rev
) -Message 'Bin B kept its ID and revision'
Assert-DriveText -Path 'atomic-a.txt' -Expected "Bin A = 12`r`n"
Assert-DriveText -Path 'atomic-b.txt' -Expected "Bin B = 8`r`n"

# Correct just the second match and resubmit both edits with their original IDs.
$edits[1].old = $b.content
$json = ConvertTo-Json -InputObject $edits -Compress
$saved = @(Invoke-BonitoJson -Arguments $batch -InputText $json)
Assert-Recipe -Condition ($saved.Count -eq 2) -Message 'Bonito reported both edits'

# A file revision is the commit number that last changed it.
$afterA, $afterB = Invoke-BonitoJson -Arguments $readBoth
Assert-Recipe -Condition (
    $afterA.id -ceq $a.id -and $afterA.rev -gt $a.rev
) -Message 'Bin A advanced with its original ID'
Assert-Recipe -Condition (
    $afterB.id -ceq $b.id -and $afterB.rev -gt $b.rev
) -Message 'Bin B advanced with its original ID'
Assert-Recipe -Condition (
    $afterA.rev -eq $afterB.rev -and $afterA.rev -eq ($b.rev + 1)
) -Message 'The first commit after setup changed both counts.'
Assert-Recipe -Condition (
    $saved[0].entry.id -ceq $a.id -and $saved[1].entry.id -ceq $b.id -and
    $saved[0].entry.rev -eq $afterA.rev -and $saved[1].entry.rev -eq $afterB.rev
) -Message 'Both receipts match the files read back.'
Assert-DriveText -Path 'atomic-a.txt' -Expected "Bin A = 9`r`n"
Assert-DriveText -Path 'atomic-b.txt' -Expected "Bin B = 11`r`n"
