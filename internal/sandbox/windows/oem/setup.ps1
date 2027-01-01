# Makes a fresh Windows Server into what people's code runs in. This is Windows
# PowerShell 5.1, and the only one of these scripts that is.
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
$serial = New-Object IO.Ports.SerialPort 'COM1', 115200
$serial.Open()
# build.py looks for these lines.
function Say([string] $what) { $serial.Write("`r`nHONEYCOMB: $($what -replace '\s+', ' ')`r`n") }

try {
    Say 'setting up PowerShell'
    Expand-Archive C:\OEM\powershell.zip "$env:ProgramFiles\PowerShell\7"
    foreach ($module in Get-ChildItem C:\OEM\modules\*.zip) {
        $name, $version = $module.BaseName -split '_'
        Expand-Archive $module.FullName "$env:ProgramFiles\PowerShell\Modules\$name\$version"
    }
    $path = [Environment]::GetEnvironmentVariable('Path', 'Machine')
    [Environment]::SetEnvironmentVariable('Path', "$env:ProgramFiles\PowerShell\7;$path", 'Machine')
    foreach ($name in 'POWERSHELL_TELEMETRY_OPTOUT', 'DOTNET_CLI_TELEMETRY_OPTOUT', 'NO_COLOR') { [Environment]::SetEnvironmentVariable($name, '1', 'Machine') }
    [Environment]::SetEnvironmentVariable('POWERSHELL_UPDATECHECK', 'Off', 'Machine')

    Say 'adding the admin modules'
    foreach ($name in 'RSAT-AD-PowerShell', 'GPMC', 'RSAT-DNS-Server', 'RSAT-DHCP', 'RSAT-ADCS-Mgmt', 'RSAT-DFS-Mgmt-Con', 'RSAT-FSRM-Mgmt',
        'RSAT-Clustering-PowerShell', 'Hyper-V-PowerShell', 'RSAT-RemoteAccess-PowerShell', 'Web-Scripting-Tools', 'UpdateServices-API') {
        try { $null = Install-WindowsFeature $name -WarningAction SilentlyContinue }
        catch { Say "left out $name, $_" }
    }

    Say 'switching off what a throwaway Windows has no use for'
    try { $null = Uninstall-WindowsFeature Windows-Defender -WarningAction SilentlyContinue } catch { Say "kept Defender, $_" }
    foreach ($name in 'wuauserv', 'UsoSvc', 'DiagTrack', 'SysMain', 'Spooler', 'WSearch') { Set-Service $name -StartupType Disabled -ErrorAction SilentlyContinue }

    Say 'activating the evaluation'
    $answer = cscript.exe //NoLogo C:\Windows\System32\slmgr.vbs /ato
    Say "$answer"

    Say 'setting up what runs the code'
    # The port the code comes in through. Nothing is plugged into it yet.
    $null = pnputil.exe /add-driver C:\Windows\Drivers\vioserial\*.inf /install
    $null = pnputil.exe /add-driver C:\Windows\Drivers\vioserial\vioser.inf /install
    $home2 = "$env:ProgramFiles\Honeycomb"
    $null = New-Item -ItemType Directory -Force $home2
    Copy-Item C:\OEM\agent.ps1 $home2
    # The password never leaves this machine, and nothing can sign in from outside.
    $password = [Guid]::NewGuid().ToString('N') + 'aA1!'
    $null = New-LocalUser swarm -Password (ConvertTo-SecureString $password -AsPlainText -Force) -PasswordNeverExpires -AccountNeverExpires
    Add-LocalGroupMember -SID S-1-5-32-544 -Member swarm
    $null = Register-ScheduledTask Honeycomb -User swarm -Password $password -RunLevel Highest `
        -Action (New-ScheduledTaskAction -Execute "$env:ProgramFiles\PowerShell\7\pwsh.exe" -Argument "-NoLogo -NoProfile -NonInteractive -ExecutionPolicy Bypass -File `"$home2\agent.ps1`"") `
        -Trigger (New-ScheduledTaskTrigger -AtStartup) `
        -Settings (New-ScheduledTaskSettingsSet -ExecutionTimeLimit ([TimeSpan]::Zero) -Priority 4 -AllowStartIfOnBatteries)

    # dockur's own account signed in by itself until now.
    $logon = 'HKLM:\SOFTWARE\Microsoft\Windows NT\CurrentVersion\Winlogon'
    Set-ItemProperty $logon AutoAdminLogon '0'
    Remove-ItemProperty $logon DefaultPassword, AutoLogonCount -ErrorAction SilentlyContinue
    Disable-LocalUser Docker
    Set-ItemProperty 'HKLM:\SYSTEM\CurrentControlSet\Control\Terminal Server' fDenyTSConnections 1
    Say 'done'
} catch {
    Say "failed, $_ $($_.InvocationInfo.PositionMessage)"
}
$serial.Close()
shutdown.exe /s /f /t 5
