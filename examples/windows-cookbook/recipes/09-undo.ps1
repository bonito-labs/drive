# From the cookbook folder, run .\Run.ps1 -Bonito $exe -Recipe 09

# Two sessions edit separate lines of the same order.
$path = 'undo-order.txt'
$original = "order: 1187`nquantity: 400`npaper: matte`nfinish: none`n"
$created = Invoke-BonitoJson -Arguments @('put', '--json', '-', $path) -InputText $original
$id = $created.entry.id
$quantity = Invoke-BonitoJson -Session 'undo-quantity' -Arguments @(
    'edit', '--json', $path, '--file-id', $id,
    '--old', "`nquantity: 400`n", '--new', "`nquantity: 1400`n"
)
$foil = Invoke-BonitoJson -Session 'undo-foil' -Arguments @(
    'edit', '--json', $path, '--file-id', $id,
    '--old', "`nfinish: none`n", '--new', "`nfinish: foil`n"
)

# Accept only a merge of the quantity commit into this order.
$preview = Invoke-Bonito -Arguments @('undo', '--session', 'undo-quantity', '--dry-run', '--json')
$plan = ConvertFrom-Json -InputObject $preview.Text
Assert-Recipe -Condition (
    $plan.selection.session -ceq 'undo-quantity' -and
    $plan.seqs.Count -eq 1 -and $plan.seqs[0] -eq $quantity.entry.rev
) -Message 'Wrong session or commit.'
Assert-Recipe -Condition (
    $plan.done.Count -eq 1 -and $plan.done[0].id -ceq $id -and
    $plan.done[0].path -ceq $path -and $plan.done[0].action -ceq 'merged'
) -Message 'Expected one merge.'
Assert-Recipe -Condition (
    $plan.left.Count -eq 0 -and $plan.commits.Count -eq 0
) -Message 'Expected a clean preview.'
Assert-DriveText -Path $path -Expected "order: 1187`nquantity: 1400`npaper: matte`nfinish: foil`n"

# Save the original stdout bytes. Undo checks its own JSON representation.
$receipt = Join-Path $Scratch 'undo-review.json'
[IO.File]::WriteAllBytes($receipt, $preview.Bytes)
Assert-Bytes -Actual ([IO.File]::ReadAllBytes($receipt)) -Expected $preview.Bytes -Message 'Review bytes changed.'

# The same session makes another save after we reviewed its work. Applying
# the saved selection should leave this later commit alone.
$latePath = 'undo-addendum.txt'
$extra = "Confirm delivery.`n"
$late = Invoke-BonitoJson -Session 'undo-quantity' -InputText $extra -Arguments @('put', '--json', '-', $latePath)
$applied = Invoke-BonitoJson -Arguments @('undo', '--apply-review', $receipt, '--json')
Assert-Recipe -Condition (
    $applied.seqs.Count -eq 1 -and $applied.seqs[0] -eq $quantity.entry.rev -and
    $applied.left.Count -eq 0
) -Message 'Undo did not cover the reviewed commit.'
Assert-Recipe -Condition (
    $applied.commits.Count -eq 1 -and
    $applied.commits[0] -gt $late.entry.rev
) -Message 'Expected one new undo commit.'
Assert-Recipe -Condition (
    $applied.done.Count -eq 1 -and $applied.done[0].id -ceq $id -and
    $applied.done[0].action -ceq 'merged'
) -Message 'The receipt must confirm only the reviewed merge.'
$kept = Invoke-BonitoJson -Arguments @('cat', '--json', $latePath)
Assert-Recipe -Condition (
    $kept.id -ceq $late.entry.id -and $kept.rev -eq $late.entry.rev
) -Message 'The later save changed.'
Assert-DriveText -Path $latePath -Expected $extra
Assert-DriveText -Path $path -Expected "order: 1187`nquantity: 400`npaper: matte`nfinish: foil`n"

# History is newest first. The undo adds a commit and keeps both edits.
$changes = @(Invoke-BonitoJson -Arguments @('history', '--json', $path))
Assert-Recipe -Condition (
    $changes.Count -eq 4 -and $changes[3].seq -eq $created.entry.rev -and
    $changes[2].seq -eq $quantity.entry.rev -and
    $changes[2].entry.actor.session -ceq 'undo-quantity' -and
    $changes[1].seq -eq $foil.entry.rev -and $changes[1].entry.actor.session -ceq 'undo-foil'
) -Message 'Missing order history.'
Assert-Recipe -Condition (
    $changes[0].undo -and $changes[0].entry.id -ceq $id -and
    $changes[0].seq -eq $applied.commits[0] -and $changes[0].prev_rev -eq $foil.entry.rev
) -Message 'Wrong undo history.'
