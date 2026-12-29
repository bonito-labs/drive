# From the cookbook folder, run .\Run.ps1 -Bonito $exe -Recipe 04

# Two orders use Windows line endings. Only order 1187 needs a correction.
$path = 'quantity.txt'
$original = "order: 1187`r`nquantity: 1400`r`norder: 1188`r`nquantity: 14000`r`n"
$expected = "order: 1187`r`nquantity: 400`r`norder: 1188`r`nquantity: 14000`r`n"
$null = Invoke-Bonito -Arguments @('put', '-', $path) -InputText $original
$before = Invoke-BonitoJson -Arguments @('cat', '--json', $path)
Assert-Recipe -Condition (
    $before.content -ceq $original
) -Message 'Check both order lines and CRLF before editing.'

# Match both line breaks. Bonito adapts LF in the edit to the CRLF file.
$edit = [ordered]@{
    path = $before.path
    file_id = $before.id
    old = "`nquantity: 1400`n"
    new = "`nquantity: 400`n"
}
# -InputObject keeps the JSON array even when it contains just one edit.
$batch = ConvertTo-Json -InputObject @($edit) -Compress
$editArgs = @('edit', '--json-edits', '-', '--json')
$saved = Invoke-BonitoJson -Arguments $editArgs -InputText $batch
$after = Invoke-BonitoJson -Arguments @('cat', '--json', $path)
Assert-Recipe -Condition (
    $saved.outcome -ceq 'applied' -and $saved.entry.id -ceq $before.id -and
    $after.id -ceq $before.id -and $after.rev -eq $saved.entry.rev -and $after.rev -gt $before.rev
) -Message 'The edit should advance the revision of the same file.'
Assert-DriveText -Path $path -Expected $expected

# Now only 14000 contains the digits 1400. The same request must fail cleanly.
$retry = Invoke-Bonito -Arguments $editArgs -InputText $batch -ExpectedExitCode 1
Assert-Recipe -Condition (
    $retry.Bytes.Length -eq 0 -and $retry.ErrorText.Contains('The old text was not found.')
) -Message 'The full line must not match quantity 14000.'
$unchanged = Invoke-BonitoJson -Arguments @('cat', '--json', $path)
Assert-Recipe -Condition (
    $unchanged.id -ceq $after.id -and $unchanged.rev -eq $after.rev
) -Message 'The rejected edit must leave the revision unchanged.'
Assert-DriveText -Path $path -Expected $expected
