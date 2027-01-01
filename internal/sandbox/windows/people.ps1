# Fills the test domain with made-up people, groups, computers and a policy, so
# there's something to look up. Then it switches off. Sent like domain.ps1.
$file = "$env:ProgramFiles\Honeycomb\people.ps1"
Set-Content $file @'
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
$top = 'DC=hive,DC=test'
foreach ($name in 'Domain Admins', 'Enterprise Admins', 'Schema Admins', 'Group Policy Creator Owners') { Add-ADGroupMember $name swarm }

foreach ($name in 'Staff', 'Groups', 'Workstations', 'Service accounts') { New-ADOrganizationalUnit $name -Path $top }
foreach ($name in 'Finance', 'IT', 'Sales', 'People and Culture') {
    New-ADOrganizationalUnit $name -Path "OU=Staff,$top"
    New-ADGroup $name -GroupScope Global -Path "OU=Groups,$top"
}
New-ADGroup 'VPN users' -GroupScope Global -Path "OU=Groups,$top" -Description 'May connect from home'
New-ADGroup 'Old project' -GroupScope Global -Path "OU=Groups,$top" -Description 'Nobody is in it any more'

function New-Secret { ConvertTo-SecureString ([Guid]::NewGuid().ToString('N') + 'aA1!') -AsPlainText -Force }
$bosses = @{}
$n = 0
foreach ($one in 'Mia,Nguyen,Finance,Finance Manager
Jack,Wilson,Finance,Accountant
Priya,Sharma,Finance,Payroll Officer
Noah,Taylor,IT,IT Manager
Chloe,Martin,IT,Systems Engineer
Liam,Papadopoulos,IT,Service Desk Analyst
Ruby,Walker,Sales,Sales Manager
Ethan,Kelly,Sales,Account Manager
Aisha,Khan,Sales,Account Manager
Oliver,Rossi,Sales,Sales Assistant
Grace,Thompson,People and Culture,People Manager
Lucas,Silva,People and Culture,Recruiter' -split '\r?\n') {
    $first, $last, $team, $title = $one -split ','
    $name = "$first.$last".ToLower()
    $n++
    $more = @{}
    if ($bosses[$team]) { $more.Manager = $bosses[$team] } else { $bosses[$team] = $name }
    New-ADUser "$first $last" -SamAccountName $name -UserPrincipalName "$name@hive.test" -EmailAddress "$name@hive.test" -GivenName $first -Surname $last -DisplayName "$first $last" `
        -Department $team -Title $title -Company 'Hive Test' -City Brisbane -State QLD -Country AU -EmployeeID "$(1000 + $n)" `
        -Path "OU=$team,OU=Staff,$top" -AccountPassword (New-Secret) -Enabled ($name -ne 'oliver.rossi') @more
    Add-ADGroupMember $team $name
    New-ADComputer "PC-$(100 + $n)" -Path "OU=Workstations,$top" -OperatingSystem 'Windows 11 Enterprise' -ManagedBy $name
}
Add-ADGroupMember 'VPN users' noah.taylor, chloe.martin, ethan.kelly, oliver.rossi
New-ADUser svc-backup -SamAccountName svc-backup -Path "OU=Service accounts,$top" -Description 'Made-up backup job' -AccountPassword (New-Secret) -PasswordNeverExpires $true -Enabled $true

$null = New-GPO 'Lock the screen' -Comment 'After 15 minutes'
$null = Set-GPRegistryValue 'Lock the screen' -Key 'HKCU\Software\Policies\Microsoft\Windows\Control Panel\Desktop' -ValueName ScreenSaveTimeOut -Type String -Value 900
$null = New-GPLink 'Lock the screen' -Target "OU=Staff,$top"
'@

$said = powershell.exe -NoLogo -NoProfile -NonInteractive -ExecutionPolicy Bypass -File $file 2>&1 | Out-String
if ($LASTEXITCODE) { throw $said }
Remove-Item $file
Send-Frame ([Text.Encoding]::UTF8.GetBytes((@{ domain = (Get-ADDomain).DNSRoot; people = @(Get-ADUser -Filter 'EmployeeID -like "*"').Count } | ConvertTo-Json -Compress)))
Start-Sleep 20
Stop-Computer -Force
