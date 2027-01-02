# Makes a copy of Windows the server of a test domain, hive.test. That name is
# reserved for tests, so there's no real one. build.py sends this to agent.ps1,
# and people.ps1 once Windows has started again. Much of this only works in
# Windows PowerShell.
$place = "$env:ProgramFiles\Honeycomb"

# The domain isn't there yet when Windows starts, and code can't sign in before.
# So this starts agent.ps1 instead, once it is.
Set-Content "$place\start.ps1" @'
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
function Say([string] $what) {
    # build.py listens to this. Nobody does in a run.
    try { $serial = New-Object IO.Ports.SerialPort 'COM1', 115200; $serial.Open(); $serial.Write("HONEYCOMB: $what`r`n"); $serial.Close() } catch { }
}
try {
    for ($i = 0; ; $i++) {
        try { $null = Get-ADDomain -Server localhost; break }
        catch { if ($i -gt 400) { throw }; Start-Sleep -Milliseconds 500 }
    }
    Say "the domain is there, $([int]((Get-Date) - (Get-CimInstance Win32_OperatingSystem).LastBootUpTime).TotalSeconds) seconds after the start"
    $file = "$env:ProgramFiles\Honeycomb\first"
    if (Test-Path $file) {
        # The account is the domain's now. Its old password doesn't always come along, so it gets another from the domain itself.
        $task = Get-ScheduledTask Honeycomb
        for ($i = 0; ; $i++) {
            try {
                $password = [Guid]::NewGuid().ToString('N') + 'aA1!'
                Set-ADAccountPassword swarm -Reset -NewPassword (ConvertTo-SecureString $password -AsPlainText -Force) -Server localhost
                $null = Register-ScheduledTask Honeycomb -Force -User 'HIVE\swarm' -Password $password -RunLevel Highest -Action $task.Actions -Settings (New-ScheduledTaskSettingsSet -ExecutionTimeLimit ([TimeSpan]::Zero) -Priority 4 -AllowStartIfOnBatteries)
                break
            } catch {
                if ($i -gt 20) { throw }
                Say "not yet, $_"
                Start-Sleep 3
            }
        }
        Remove-Item $file
    }
    for ($i = 0; (Get-ScheduledTask Honeycomb).State -ne 'Running'; $i++) {
        if ($i -gt 200) { throw "it doesn't start, $((Get-ScheduledTaskInfo Honeycomb).LastTaskResult)" }
        Start-ScheduledTask Honeycomb
        Start-Sleep -Milliseconds 300
    }
    Say 'the agent is started'
} catch { Say "failed, $_ $($_.InvocationInfo.PositionMessage -replace '\s+', ' ')" }
'@

Set-Content "$place\domain.ps1" @'
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
function New-Secret { [Guid]::NewGuid().ToString('N') + 'aA1!' }
function Protect([string] $text) { ConvertTo-SecureString $text -AsPlainText -Force }
$null = Install-WindowsFeature AD-Domain-Services, DNS -IncludeManagementTools -WarningAction SilentlyContinue

# This account becomes the domain's own administrator, and has to have a password for that.
$first = Get-LocalUser | Where-Object { $_.SID.Value -like '*-500' }
$first | Set-LocalUser -Password (Protect (New-Secret))
$null = net.exe user $first.Name /passwordreq:yes

$null = New-Item "$env:ProgramFiles\Honeycomb\first" -Force  # start.ps1 has more to do the first time
$null = Disable-ScheduledTask Honeycomb
$null = Register-ScheduledTask 'Honeycomb domain' -User 'S-1-5-18' -RunLevel Highest `
    -Action (New-ScheduledTaskAction -Execute 'powershell.exe' -Argument "-NoLogo -NoProfile -NonInteractive -ExecutionPolicy Bypass -File `"$env:ProgramFiles\Honeycomb\start.ps1`"") `
    -Trigger (New-ScheduledTaskTrigger -AtStartup) `
    -Settings (New-ScheduledTaskSettingsSet -ExecutionTimeLimit ([TimeSpan]::Zero) -Priority 4 -AllowStartIfOnBatteries)

$made = Install-ADDSForest -DomainName hive.test -DomainNetbiosName HIVE -SafeModeAdministratorPassword (Protect (New-Secret)) `
    -InstallDns -NoRebootOnCompletion -Force -WarningAction SilentlyContinue
if ($made.Status -ne 'Success') { throw "$($made.Message)" }
'@

$said = powershell.exe -NoLogo -NoProfile -NonInteractive -ExecutionPolicy Bypass -File "$place\domain.ps1" 2>&1 | Out-String
if ($LASTEXITCODE) { throw $said }
Remove-Item "$place\domain.ps1"
Send-Frame ([Text.Encoding]::UTF8.GetBytes('{}'))
Start-Sleep 3
Stop-Computer -Force
