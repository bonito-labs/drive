# From the cookbook folder, run .\Run.ps1 -Bonito $exe -Recipe 08

$sourcePath = 'source-count.txt'
$reportPath = 'source-report.md'
$initial = "12`r`n"
$recount = "17`r`n"
$null = Invoke-Bonito -Arguments @('put', '-', $sourcePath) -InputText $initial

# Keep the read and the report write in the same session across CLI calls.
$source = Invoke-BonitoJson -Arguments @('cat', '--json', $sourcePath) -Session 'source-writer'
Assert-DriveText -Path $sourcePath -Expected $initial
$summary = "# Stock report`r`n`r`n$($source.content.Trim()) units available.`r`n"
$null = Invoke-Bonito -Arguments @('put', '-', $reportPath) -InputText $summary -Session 'source-writer'
$report = Invoke-BonitoJson -Arguments @('cat', '--json', $reportPath)
Assert-Recipe -Condition (
    $report.id -and $source.id -and $report.id -cne $source.id -and $report.rev -gt $source.rev
) -Message 'The report is a separate, later write.'
Assert-DriveText -Path $reportPath -Expected "# Stock report`r`n`r`n12 units available.`r`n"

$historyArgs = @('history', '--inputs', '--json', $reportPath)
$staleArgs = @('stale', '--json', $reportPath)
$origin = Invoke-BonitoJson -Arguments $historyArgs
Assert-Recipe -Condition (
    $origin.commit.actor.session -ceq 'source-writer' -and $origin.commit.seq -eq $report.rev
) -Message 'History identifies the report writer and commit.'
Assert-Recipe -Condition (
    -not $origin.changed -and $origin.inputs.Count -eq 1 -and
    $origin.inputs[0].state -ceq 'current'
) -Message 'The report has one current input.'
$recorded = $origin.inputs[0]
Assert-Recipe -Condition (
    $recorded.id -ceq $source.id -and $recorded.rev -eq $source.rev
) -Message 'The report recorded the exact revision read.'
$warnings = @(Invoke-BonitoJson -Arguments $staleArgs)
Assert-Recipe -Condition ($warnings.Count -eq 0) -Message 'No warning before the recount.'

# A different session updates the source. The report still says 12.
$update = @('put', '--file-id', $source.id, '--base', $source.rev, '-', $sourcePath)
$null = Invoke-Bonito -Arguments $update -InputText $recount -Session 'source-counter'
$current, $unchanged = Invoke-BonitoJson -Arguments @('cat', '--json', $sourcePath, $reportPath)
Assert-Recipe -Condition (
    $current.id -ceq $source.id -and $current.rev -gt $report.rev
) -Message 'The recount advanced the same source file.'
Assert-Recipe -Condition (
    $unchanged.id -ceq $report.id -and $unchanged.rev -eq $report.rev
) -Message 'The report revision stayed put.'
Assert-DriveText -Path $sourcePath -Expected $recount
Assert-DriveText -Path $reportPath -Expected $summary

# Both commands should identify the same report, the original read and the new count.
$history = Invoke-BonitoJson -Arguments $historyArgs
$warnings = @(Invoke-BonitoJson -Arguments $staleArgs)
Assert-Recipe -Condition ($warnings.Count -eq 1) -Message 'One warning after the recount.'
foreach ($result in @($history, $warnings[0])) {
    Assert-Recipe -Condition (
        $result.entry.id -ceq $report.id -and $result.entry.rev -eq $report.rev -and
        $result.entry.path -ceq $reportPath
    ) -Message 'The warning concerns the original report.'
    Assert-Recipe -Condition (
        $result.changed -and $result.inputs.Count -eq 1 -and $result.inputs[0].state -ceq 'changed'
    ) -Message 'One recorded source changed.'
    $change = $result.inputs[0]
    Assert-Recipe -Condition (
        $change.path -ceq $sourcePath -and $change.id -ceq $source.id -and $change.rev -eq $source.rev
    ) -Message 'The warning preserves the original read.'
    Assert-Recipe -Condition (
        $change.now.id -ceq $current.id -and $change.now.rev -eq $current.rev -and
        $change.now.actor.session -ceq 'source-counter'
    ) -Message 'The warning identifies the recount and its session.'
}
