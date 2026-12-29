# From the cookbook folder, run .\Run.ps1 -Bonito $exe -Recipe 06

# Append two JSON Lines records in one commit.
$path = 'events.jsonl'
$seed = '{"order":42,"event":"received"}' + "`n"
$created = Invoke-BonitoJson -Arguments @('put', '--json', '-', $path) -InputText $seed
$before = Invoke-BonitoJson -Arguments @('cat', '--json', $path)
Assert-Recipe -Condition (
    $before.id -ceq $created.entry.id -and $before.rev -eq $created.entry.rev -and
    $before.content -ceq $seed
) -Message 'The log must contain the initial record and its final LF.'

# Send only new rows. Include both a two-byte and a four-byte UTF-8 character.
$parcel = [char]::ConvertFromUtf32(0x1F4E6)
$rows = @(
    '{"order":42,"event":"packed","by":"Jos' + [char]0x00E9 + '"}'
    '{"order":42,"event":"shipped","icon":"' + $parcel + '"}'
)
$batch = ($rows -join "`n") + "`n"
$session = 'cookbook-shipping'
$message = 'Pack and ship order 42'
$saved = Invoke-BonitoJson -Session $session -InputText $batch -Arguments @(
    'append', '--json', '--file-id', $before.id, '-m', $message, $path
)
Assert-Recipe -Condition (
    $saved.outcome -ceq 'applied' -and $saved.entry.id -ceq $before.id -and
    $saved.entry.rev -gt $before.rev
) -Message 'The append must advance the same file.'

# A lost reply is no reason to resend. Search drive history even if the path changed.
$history = Invoke-BonitoJson -Arguments @('history', '--json', '-n', '100')
$changes = @($history | Where-Object {
    $_.entry.id -ceq $before.id -and $_.entry.rev -gt $before.rev -and
    $_.prev_rev -eq $before.rev -and $_.entry.actor.user -ceq $created.entry.actor.user -and
    $_.entry.actor.session -ceq $session -and $_.message -ceq $message
})
Assert-Recipe -Condition (
    $changes.Count -eq 1 -and $changes[0].entry.rev -eq $saved.entry.rev
) -Message 'History must identify exactly one commit for this batch.'

# Read that revision so later appends cannot affect the byte comparison.
$revision = [string]$changes[0].entry.rev
$prior = Invoke-Bonito -Arguments @('cat', '--raw', '--rev', [string]$before.rev, $path)
Assert-Bytes -Actual $prior.Bytes -Expected $Utf8.GetBytes($seed) -Message 'Earlier log bytes differ.'
$read = Invoke-Bonito -Arguments @('cat', '--raw', '--rev', $revision, $path)
Assert-Bytes -Actual $read.Bytes -Expected $Utf8.GetBytes($seed + $batch) -Message (
    'The original row and both new rows must match exactly, including the final LF.'
)
