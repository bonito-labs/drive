# From the cookbook folder, run .\Run.ps1 -Bonito $exe -Recipe 01

# The runner gives Bonito a fresh BONITO_HOME and starts
# bonito serve --listen 127.0.0.1:0. Windows picks a free port. Bonito
# creates local/Drive and records the actual URL in server\run.json.
# The runner stops its child process and removes the temporary home on exit.

Assert-Recipe -Condition (
    $RunInfo.pid -eq $Server.Id -and -not $Server.HasExited
) -Message 'run.json identifies the live child process'
Assert-Recipe -Condition (
    $RunInfo.url -cmatch '\Ahttp://127\.0\.0\.1:([1-9][0-9]{0,4})\z' -and
    [int]$Matches[1] -le 65535
) -Message 'The server uses an assigned port on IPv4 loopback'

# health takes host:port. The saved URL also includes the scheme.
$address = $RunInfo.url -creplace '^http://', ''
$health = Invoke-Bonito -Arguments @('health', $address)
Assert-Recipe -Condition ($health.Text -ceq "ok`n") -Message 'Bonito health returns ok'

# Leave --data unset to verify that this client finds the temporary server.
$status = Invoke-BonitoJson -Arguments @('status', '--json')
Assert-Recipe -Condition (
    $status.running -eq $true -and $status.data -eq $Data -and $status.url -ceq $RunInfo.url
) -Message 'Status reports the same running server and temporary data folder'
Assert-Recipe -Condition (
    $status.sharing.share -eq $false -and $status.sharing.url -ceq $RunInfo.url
) -Message 'Network sharing is off and the server advertises only its loopback URL'
Assert-Recipe -Condition (
    $status.at_login -eq $false -and $status.mounts.Count -eq 0
) -Message 'Startup at login is off and there are no mounts'

Assert-Recipe -Condition ($status.servers.Count -eq 1) -Message 'Exactly one server is configured'
$localServer = $status.servers[0]
Assert-Recipe -Condition (
    $localServer.name -ceq 'local' -and $localServer.default -eq $true -and
    $localServer.url -ceq $RunInfo.url
) -Message 'The default server is local at the assigned URL'
Assert-Recipe -Condition ($localServer.drives.Count -eq 1) -Message 'Status lists one drive'

# drive list returns a JSON array. ls emits one JSON object per entry.
$drives = Invoke-BonitoJson -Arguments @('drive', 'list', '--json')
Assert-Recipe -Condition (
    $null -ne $drives -and @($drives).Count -eq 1
) -Message 'The signed-in client sees exactly one drive'
$first = @($drives)[0]
Assert-Recipe -Condition (
    $first.name -ceq 'Drive' -and $first.write -eq $true -and $first.seq -eq 0
) -Message 'Drive is writable and has no commits'
Assert-Recipe -Condition (
    -not [string]::IsNullOrWhiteSpace($first.id) -and $first.id -ceq $localServer.drives[0].id
) -Message 'Status and drive list agree on the drive ID'

$listing = Invoke-Bonito -Arguments @('ls', '--json')
Assert-Recipe -Condition ($listing.Bytes.Length -eq 0) -Message 'The default drive root contains no entries'
